package importer

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

// SparkSummary counts newly archived messages and failed rows.
type SparkSummary struct{ Saved, Failed int }

type sparkRow struct {
	ID        int64
	Date      time.Time
	IsComment bool `json:"is_comment"`
}

func (r sparkRow) key() string {
	return strconv.FormatInt(r.ID, 10) + "@" + r.Date.UTC().Format(time.RFC3339Nano)
}

type sparkMailbox struct {
	st       *store.Store
	sourceID int64
	dir      string
}

// ImportSpark archives one account exposed by the local Spark Desktop session.
func ImportSpark(ctx context.Context, st *store.Store, email, dir string) (summary SparkSummary, err error) {
	type sparkAccount struct {
		Email   string
		Aliases []mime.Address
	}
	var list struct{ Accounts []sparkAccount }
	if err = sparkJSON(ctx, &list, "accounts"); err != nil {
		return summary, fmt.Errorf("%w; restart the daemon from a desktop terminal with Spark running and spark on PATH", err)
	}
	index := slices.IndexFunc(list.Accounts, func(a sparkAccount) bool { return a.Email != "" && strings.EqualFold(a.Email, email) })
	if index < 0 {
		return summary, fmt.Errorf("Spark account %q not found", email)
	}
	account := list.Accounts[index]
	if err := sparkJSON(ctx, &struct{}{}, "search", "--in", account.Email, "--page-size", "1"); err != nil {
		return summary, err
	}
	src, err := st.GetOrCreateSourceContext(ctx, "spark", strings.ToLower(account.Email))
	if err != nil {
		return summary, err
	}
	run, err := st.StartSyncContext(ctx, src.ID, "full")
	if err != nil {
		return summary, err
	}
	box := sparkMailbox{st.ScopedToSync(src.ID, run), src.ID, dir}
	defer func() {
		// Refresh committed messages and finish the run even after interruption.
		cleanup := context.WithoutCancel(ctx)
		cp := summary.checkpoint()
		err = errors.Join(err, box.st.RecomputeConversationStatsContext(cleanup, src.ID))
		if err == nil {
			err = box.st.UpdateSyncCheckpointContext(cleanup, run, cp)
		}
		if err == nil {
			err = st.CompleteSyncContext(cleanup, run, "")
		}
		if err != nil {
			err = errors.Join(err, st.FailSyncWithCheckpointContext(cleanup, run, err.Error(), cp))
		}
	}()
	for _, addr := range append(account.Aliases, mime.Address{Email: account.Email}) {
		if addr.Email != "" {
			if err := st.AddAccountIdentityContext(ctx, src.ID, addr.Email, "spark"); err != nil {
				return summary, err
			}
		}
	}
	return box.read(ctx, account.Email, run)
}

func (s SparkSummary) checkpoint() *store.Checkpoint {
	return &store.Checkpoint{
		MessagesProcessed: int64(s.Saved + s.Failed),
		MessagesAdded:     int64(s.Saved),
		ErrorsCount:       int64(s.Failed),
	}
}

func (b sparkMailbox) read(ctx context.Context, email string, run int64) (summary SparkSummary, err error) {
	var firstFailure error
	for page := 1; ; page++ {
		var result struct {
			Emails []sparkRow
			Page   struct {
				HasMore *bool `json:"has_more"`
			}
		}
		if err := sparkJSON(ctx, &result, "search", "--in", email, "--order", "ascending", "--page", strconv.Itoa(page), "--page-size", "100"); err != nil {
			return summary, errors.Join(firstFailure, err)
		}
		if result.Page.HasMore == nil {
			return summary, errors.Join(firstFailure, errors.New("Spark search response missing page.has_more"))
		}
		keys := make([]string, 0, len(result.Emails))
		for _, row := range result.Emails {
			if !row.IsComment {
				keys = append(keys, row.key())
			}
		}
		saved, err := b.st.MessageExistsBatchContext(ctx, b.sourceID, keys)
		if err != nil {
			return summary, err
		}
		for _, row := range result.Emails {
			key := row.key()
			if _, ok := saved[key]; ok || row.IsComment {
				continue
			}
			added, err := b.importRow(ctx, row)
			if err != nil {
				if ctx.Err() != nil {
					return summary, ctx.Err()
				}
				summary.Failed++
				if firstFailure == nil {
					firstFailure = fmt.Errorf("Spark message %s: %w", key, err)
				}
				if recErr := b.st.RecordSyncRunItemContext(ctx, store.SyncRunItem{
					SyncRunID: run, SourceMessageID: key, Phase: "ingest",
					Status: store.SyncRunItemStatusError, ErrorKind: "ingest_error", ErrorMessage: err.Error(),
				}); recErr != nil {
					return summary, errors.Join(firstFailure, recErr)
				}
			} else if added {
				saved[key] = 0
				summary.Saved++
			}
		}
		if err := b.st.UpdateSyncCheckpointContext(ctx, run, summary.checkpoint()); err != nil {
			return summary, errors.Join(firstFailure, err)
		}
		if !*result.Page.HasMore {
			return summary, firstFailure
		}
	}
}

type sparkMessage struct {
	Type, Subject, Body string
	From, To, Cc, Bcc   []mime.Address
	Attachments         []sparkAttachment
}

func (b sparkMailbox) importRow(ctx context.Context, row sparkRow) (bool, error) {
	if row.ID == 0 || row.Date.IsZero() {
		return false, errors.New("missing message ID or date")
	}
	var thread struct{ Messages []jsontext.Value }
	if err := sparkJSON(ctx, &thread, "thread", strconv.FormatInt(row.ID, 10)); err != nil {
		return false, err
	}
	var raw jsontext.Value
	var keys []string
	for _, value := range thread.Messages {
		var member sparkRow
		if err := json.Unmarshal(value, &member, json.MatchCaseInsensitiveNames(true)); err != nil {
			return false, err
		}
		if member.key() == row.key() {
			raw = value
		}
		if member.ID != 0 && !member.Date.IsZero() {
			keys = append(keys, member.key())
		}
	}
	if raw == nil {
		return false, errors.New("listed message missing from thread")
	}
	var msg sparkMessage
	if err := json.Unmarshal(raw, &msg, json.MatchCaseInsensitiveNames(true)); err != nil {
		return false, err
	}
	switch msg.Type {
	case "email", "sharedEmail", "shared_email":
	case "draft", "sharedDraft", "shared_draft", "chat":
		return false, nil
	default:
		return false, fmt.Errorf("unknown Spark message type %q", msg.Type)
	}
	if err := raw.Compact(); err != nil {
		return false, err
	}
	var files []store.AttachmentWrite
	for _, attachment := range msg.Attachments {
		file, err := attachment.store(ctx, b.dir)
		if err != nil {
			return false, err
		}
		files = append(files, file)
	}
	msg.Subject = textutil.ReplaceNUL(msg.Subject)
	conv, err := b.conversation(ctx, keys, msg.Subject)
	if err != nil {
		return false, err
	}
	err = b.persist(ctx, row, conv, msg, raw, files)
	return err == nil, err
}

func (b sparkMailbox) conversation(ctx context.Context, keys []string, subject string) (int64, error) {
	existing, err := b.st.MessageExistsBatchContext(ctx, b.sourceID, keys)
	if err != nil {
		return 0, err
	}
	for _, key := range keys {
		if id, ok := existing[key]; ok {
			ref, err := b.st.MessageConversation(ctx, id)
			return ref.ConversationID, err
		}
	}
	return b.st.EnsureConversation(ctx, b.sourceID, keys[0], subject)
}

func (b sparkMailbox) persist(ctx context.Context, row sparkRow, conv int64, msg sparkMessage, raw []byte, files []store.AttachmentWrite) error {
	parsed := &mime.Message{From: msg.From, To: msg.To, Cc: msg.Cc, Bcc: msg.Bcc}
	for _, group := range [][]mime.Address{parsed.From, parsed.To, parsed.Cc, parsed.Bcc} {
		for i := range group {
			group[i].Email = strings.ToLower(group[i].Email)
			group[i].Name = textutil.ReplaceNUL(group[i].Name)
			group[i].Domain = mime.ExtractDomain(group[i].Email)
		}
	}
	addresses := slices.Concat(parsed.From, parsed.To, parsed.Cc, parsed.Bcc)
	participants, err := b.st.EnsureParticipantsBatch(ctx, addresses)
	if err != nil {
		return err
	}
	var sender sql.NullInt64
	if len(parsed.From) > 0 {
		sender.Int64, sender.Valid = participants[parsed.From[0].Email]
	}
	date := sql.NullTime{Time: row.Date.UTC(), Valid: true}
	body := textutil.ReplaceNUL(msg.Body)
	snippet := textutil.SnippetFromBody(body)
	_, err = b.st.PersistMessageContext(ctx, &store.MessagePersistData{
		Message: &store.Message{
			SourceID:        b.sourceID,
			SourceMessageID: row.key(),
			ConversationID:  conv,
			MessageType:     store.MessageTypeEmail,
			SenderID:        sender,
			SentAt:          date,
			InternalDate:    date,
			Subject:         sql.NullString{String: msg.Subject, Valid: msg.Subject != ""},
			Snippet:         sql.NullString{String: snippet, Valid: snippet != ""},
			SizeEstimate:    int64(len(raw)),
			HasAttachments:  len(files) > 0,
			AttachmentCount: len(files),
		},
		RawMIME:        raw,
		RawFormat:      "spark_json",
		BodyText:       sql.NullString{String: body, Valid: body != ""},
		IndexStoredFTS: true,
		Attachments:    files,
		Recipients:     buildRecipientSets(parsed, participants),
	})
	return err
}
