package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/query"
)

const (
	chatListDefaultLimit = 50
	// The conversations route caps a page here without saying so.
	chatListMaxLimit = 500
)

type chatListPage struct {
	Data     []chatListRow `json:"data"`
	Returned int           `json:"returned"`
	Offset   int           `json:"offset"`
	HasMore  bool          `json:"has_more"`
}

type chatListRow struct {
	ConversationID int64     `json:"conversation_id"`
	Title          string    `json:"title"`
	SourceType     string    `json:"source_type"`
	MessageCount   int64     `json:"message_count"`
	LastMessageAt  time.Time `json:"last_message_at,omitzero"`
	LastPreview    string    `json:"last_preview"`
}

// newChatListCommand is the canonical "chat list"; ensureCommandGrammar adds it
// to the chat group.
func newChatListCommand() *cobra.Command {
	var limit, offset int
	var asJSON bool
	command := &cobra.Command{
		Use: cmdUseList, Short: "List chats by latest activity",
		Long: `List chats by latest activity, newest first, one page at a time.
A chat is a conversation from a messaging source, such as iMessage, WhatsApp or
Slack: the list the TUI's Texts mode shows. Email is not included.
Open a listed chat with 'msgvault thread show --conversation ID'.

The list comes from the analytics cache, so it can trail the live archive until
the cache is rebuilt. Chats set to cold are left out.
Listing needs the owner's credentials and a SQLite archive.

The default page holds 50 chats; --limit accepts 1–500. When more exist, stderr
names the next --offset. JSON has data, returned, offset and has_more. Each chat
has conversation_id, title, source_type, message_count, last_message_at (omitted
when undated) and last_preview.`,
		Example: `  msgvault chat list
  msgvault chat list --limit 20 --offset 20 --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > chatListMaxLimit {
				return usageErr(cmd, errors.New("--limit must be between 1 and 500"))
			}
			if offset < 0 {
				return usageErr(cmd, errors.New("--offset must be non-negative"))
			}
			client, _, err := OpenHTTPStore(cmd.Context())
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer func() { _ = client.Close() }()
			browser := daemonclient.NewPeopleBrowser(daemonclient.NewEngineAdapter(client))
			// The zero sort is latest message first, with conversation ID ties.
			page, err := browser.ListConversations(cmd.Context(), query.TextFilter{
				Pagination: query.Pagination{Limit: limit, Offset: offset},
			})
			if err != nil {
				return fmt.Errorf("list chats: %w", err)
			}
			if !page.Complete {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "More chats: use --offset %d\n", page.NextOffset); err != nil {
					return fmt.Errorf("write chat pagination hint: %w", err)
				}
			}
			out := cmd.OutOrStdout()
			if asJSON {
				data := make([]chatListRow, len(page.Rows))
				for i, row := range page.Rows {
					data[i] = chatListRow{
						ConversationID: row.ConversationID, Title: row.Title, SourceType: row.SourceType,
						MessageCount: row.MessageCount, LastMessageAt: row.LastMessageAt, LastPreview: row.LastPreview,
					}
				}
				return printJSONTo(out, chatListPage{Data: data, Returned: len(data), Offset: offset, HasMore: !page.Complete})
			}
			return writeChatList(out, page.Rows, searchTableTerminalWidth(out))
		},
	}
	command.Flags().IntVarP(&limit, "limit", "n", chatListDefaultLimit, "Maximum chats to list (1–500)")
	command.Flags().IntVar(&offset, "offset", 0, "Skip this many chats")
	command.Flags().BoolVar(&asJSON, flagJSON, false, "Output a chat page as JSON")
	return command
}

// writeChatList prints one line per chat. A zero width keeps text complete.
func writeChatList(out io.Writer, chats []query.ConversationRow, width int) error {
	if len(chats) == 0 {
		if _, err := fmt.Fprintln(out, "No chats found."); err != nil {
			return fmt.Errorf("write chat list: %w", err)
		}
		return nil
	}
	rows := make([][]searchTableCell, len(chats))
	for i, chat := range chats {
		date := ""
		if !chat.LastMessageAt.IsZero() {
			date = chat.LastMessageAt.Format(threadTimeLayout)
		}
		title := searchTableCell{text: cmp.Or(normalizeSearchTableText(chat.Title), "-")}
		if width > 0 {
			// Leave the preview room beside a long title.
			title = searchTableCell{text: title.display(width / 5)}
		}
		rows[i] = []searchTableCell{
			{text: strconv.FormatInt(chat.ConversationID, 10)},
			{text: cmp.Or(date, "-")},
			title,
			{text: normalizeSearchTableText(chat.LastPreview)},
			{text: normalizeSearchTableText(chat.SourceType)},
			{text: strconv.FormatInt(chat.MessageCount, 10)},
		}
	}
	// The table shortens its third and fourth columns to fit a terminal.
	return writeSearchTable(out, []string{"ID", "LAST MESSAGE", "CHAT", "PREVIEW", "SOURCE", "MESSAGES"}, rows, width)
}
