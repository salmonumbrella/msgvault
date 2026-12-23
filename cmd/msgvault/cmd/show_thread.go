package cmd

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
	"golang.org/x/sync/errgroup"
)

const (
	flagConversation = "conversation"
	threadTimeLayout = "2006-01-02 15:04:05Z07:00"
)

func newShowThreadCmd() *cobra.Command {
	var limit, offset int
	var conversation int64
	var asJSON, stripQuoted bool
	cmd := &cobra.Command{
		Use: "show-thread {<id> | --conversation <id>}", Short: "Show a message's thread in chronological order",
		Long: `Show the thread containing an internal message ID or provider message ID,
or the chat named by --conversation.
--conversation takes a chat's conversation ID from 'msgvault chat list' instead
of a message ID. It opens chats only, not email, as they are in the archive now,
and needs the owner's credentials and a SQLite archive.
Messages appear oldest first, with undated messages last.
SQLite compares instants to the millisecond, with ties in message-ID order.
Quoted lines, complete single-line dated reply headers above them, and "-- "
signatures are removed.
Inline replies, uncertain wrapped headers, and complete URLs are preserved.
Only ">" quoting and English "On ... wrote:" headers are recognized; Outlook
"Original Message" blocks and other languages stay as written.
Text and JSON use the same --strip-quoted policy.
Use --strip-quoted=false to keep quoted text and signatures.
Text output shows [attachment] at inline iMessage attachment markers; JSON keeps the markers.
The default page contains at most 100 messages; --limit accepts 1–500.
Use --offset to read another page. JSON includes conversation_id, total, offset,
has_more, and messages. An exhausted offset returns an empty page.
For the last page, pass --offset as total minus --limit (at least 0), using the
total the first page reports; undated messages sort last.
Provider IDs that match several accounts require an internal message ID.

Examples:
  msgvault show-thread 123
  msgvault show-thread 123 --json --limit 50 --offset 50
  msgvault show-thread --conversation 41`,
		Args: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed(flagConversation) {
				if len(args) != 1 {
					return usageErr(cmd, errors.New("give one message ID or --conversation"))
				}
				return nil
			}
			if len(args) > 0 {
				return usageErr(cmd, errors.New("give a message ID or --conversation, not both"))
			}
			if conversation <= 0 {
				return usageErr(cmd, errors.New("--conversation must be positive"))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) (result error) {
			if limit < 1 || limit > query.ThreadMaxLimit {
				return usageErr(cmd, errors.New("--limit must be between 1 and 500"))
			}
			if offset < 0 {
				return usageErr(cmd, errors.New("--offset must be non-negative"))
			}
			var id string
			if len(args) > 0 {
				var err error
				if id, err = resolveMessageIDArg(args[0]); err != nil {
					return err
				}
			}
			client, _, err := OpenHTTPStore(cmd.Context())
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer func() { _ = client.Close() }()
			engine := daemonclient.NewEngineAdapter(client)
			request := query.ThreadQuery{Limit: limit, Offset: offset}
			if id == "" {
				// Any one message of the chat names its thread; --offset
				// applies to the thread, not to this lookup.
				first, err := engine.ListConversationMessages(cmd.Context(), conversation,
					query.TextFilter{Pagination: query.Pagination{Limit: 1}})
				if err != nil {
					return fmt.Errorf("get chat: %w", err)
				}
				if len(first) == 0 {
					return notFoundChatErr(conversation)
				}
				request.ID = first[0].ID
				request.ChatOnly = true
			} else if numeric, parseErr := strconv.ParseInt(id, 10, 64); parseErr == nil && numeric > 0 {
				request.ID = numeric
			} else {
				request.SourceMessageID = id
			}
			page, err := engine.ListThread(cmd.Context(), request)
			if id != "" && request.ID != 0 && errors.Is(err, store.ErrMessageNotFound) {
				request.ID = 0
				request.SourceMessageID = id
				page, err = engine.ListThread(cmd.Context(), request)
			}
			if errors.Is(err, query.ErrAmbiguousReference) {
				return errors.New("provider message ID is ambiguous; use an internal message ID")
			}
			if err != nil {
				return fmt.Errorf("get thread: %w", err)
			}
			if id == "" && page.ConversationID != conversation {
				return fmt.Errorf("thread message %d changed conversation during retrieval", request.ID)
			}
			messages, err := loadThreadMessages(cmd.Context(), client, page)
			if err != nil {
				return err
			}
			if len(messages) > 0 {
				defer reportSuccessfulCLIAction(cmd, client, "message_opened", "", "", &result)
			}
			if page.HasMore {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "More messages: use --offset %d\n", page.Offset+len(page.Messages))
			}
			if asJSON {
				values := make([]map[string]any, len(messages))
				for i, msg := range messages {
					if stripQuoted {
						msg = readableMessageDetail(msg)
					}
					values[i] = messageJSONValue(msg)
				}
				enc := jsontext.NewEncoder(cmd.OutOrStdout(), jsontext.WithIndent("  "))
				return json.MarshalEncode(enc, map[string]any{"conversation_id": page.ConversationID, "total": page.Total, "offset": page.Offset, "has_more": page.HasMore, "messages": values}, json.Deterministic(true))
			}
			for _, msg := range messages {
				if msg.HiddenTextPresent {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Warning: this message's HTML may hide text.")
					break
				}
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Thread %d (%d messages, offset %d)\n", page.ConversationID, page.Total, page.Offset); err != nil {
				return fmt.Errorf("write thread: %w", err)
			}
			for _, msg := range messages {
				date := "undated"
				if !msg.SentAt.IsZero() {
					date = msg.SentAt.Format(threadTimeLayout)
				}
				body, _ := messageTextBody(msg, stripQuoted)
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "\nMessage %d · %s · %s\n%s\n%s\n", msg.ID, date, textutil.SanitizeTerminal(formatAddresses(msg.From)), textutil.SanitizeTerminal(msg.Subject), textutil.SanitizeTerminalMultiline(body)); err != nil {
					return fmt.Errorf("write thread: %w", err)
				}
			}
			return nil
		},
	}
	cmd.Flags().Int64Var(&conversation, flagConversation, 0, "Open a chat by its conversation ID from 'msgvault chat list'")
	cmd.Flags().IntVar(&limit, "limit", query.ThreadDefaultLimit, "Maximum messages to show (1–500)")
	cmd.Flags().IntVar(&offset, "offset", 0, "Skip this many chronological messages")
	cmd.Flags().BoolVar(&asJSON, flagJSON, false, "Output a thread page as JSON")
	cmd.Flags().BoolVar(&stripQuoted, "strip-quoted", true, "Remove quoted history and conventional signatures")
	return cmd
}

func init() { rootCmd.AddCommand(newShowThreadCmd()) }

func loadThreadMessages(ctx context.Context, client *daemonclient.Client, page *query.ThreadPage) ([]*query.MessageDetail, error) {
	messages := make([]*query.MessageDetail, len(page.Messages))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, listed := range page.Messages {
		group.Go(func() error {
			detail, err := client.GetCLIMessage(ctx, strconv.FormatInt(listed.ID, 10))
			if err != nil {
				return fmt.Errorf("get thread message %d: %w", listed.ID, err)
			}
			if detail.ID != listed.ID {
				return fmt.Errorf("thread message %d changed during retrieval", listed.ID)
			}
			if detail.ConversationID != page.ConversationID {
				return fmt.Errorf("thread message %d changed conversation during retrieval", listed.ID)
			}
			messages[i] = detail
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, fmt.Errorf("read thread page: %w", err)
	}
	return messages, nil
}
