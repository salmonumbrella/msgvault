package cmd

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

type beeperAncestor struct {
	ID        int64  `json:"id"`
	MessageID string `json:"message_id"`
}

type beeperPlacement struct {
	Requested string           `json:"requested"`
	ParentID  int64            `json:"parent_id"`
	Ancestors []beeperAncestor `json:"ancestors"`
	Gap       string           `json:"gap,omitempty"`
	Reply     *int             `json:"reply"`
	Thread    *int             `json:"thread"`
	Link      string           `json:"link,omitempty"`
}

// Resolve each archived hop with the caller's sender scope before reading
// its unscoped raw data. An inaccessible ancestor leaves no identifier.
func (a *storeAPIAdapter) archivedBeeperReply(ctx context.Context, id int64, thread bool, output *messageSendOutput) (*store.APIMessage, error) {
	p := &beeperPlacement{Requested: "reply", ParentID: id}
	if thread {
		p.Requested = "thread"
	}
	seen := map[int64]bool{}
	var parent *store.APIMessage
	for {
		if seen[id] {
			p.Gap = "cycle"
			break
		}
		seen[id] = true
		m, err := a.store.GetMessageContext(ctx, id)
		if err != nil && !errors.Is(err, store.ErrMessageNotFound) {
			return nil, draftReplyError("provider_unavailable", err)
		}
		if err != nil || m.SourceID != output.SourceID || m.SourceConversationID != output.ChatID || m.SourceMessageID == "" {
			p.Gap = "missing"
			break
		}
		data, err := a.store.GetMessageRawContext(ctx, id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, draftReplyError("draft_read_failed", err)
		}
		var raw struct {
			Type            string `json:"type"`
			LinkedMessageID string `json:"linkedMessageID"`
		}
		if len(data) > 0 && json.Unmarshal(data, &raw) != nil || raw.Type == "REACTION" {
			p.Gap = "missing"
			break
		}
		if parent == nil {
			parent = m
			output.ReplyToMessageID = m.SourceMessageID
		} else {
			p.Ancestors = append(p.Ancestors, beeperAncestor{ID: id, MessageID: m.SourceMessageID})
		}
		next, err := a.store.GetMessageReplyToMessageIDContext(ctx, id)
		if err != nil {
			return nil, draftReplyError("draft_read_failed", err)
		}
		if next.Valid {
			id = next.Int64
			continue
		}
		if raw.LinkedMessageID == "" {
			break
		}
		ids, err := a.store.MessageExistsBatchContext(ctx, output.SourceID, []string{raw.LinkedMessageID})
		if err != nil {
			return nil, draftReplyError("draft_read_failed", err)
		}
		if id = ids[raw.LinkedMessageID]; id == 0 {
			p.Gap = "missing"
			break
		}
	}
	if parent == nil {
		return nil, draftReplyError("invalid_reply_target", errors.New("--reply-to must name an archived message in this chat"))
	}
	output.Placement = p
	return parent, nil
}

func (p *beeperPlacement) refusal() string {
	switch {
	case p.Reply == nil || *p.Reply != 2:
		return "reply_not_fully_supported"
	case p.Requested == "reply":
		return ""
	case p.Thread == nil || *p.Thread != 2:
		return "thread_not_fully_supported"
	default:
		// replyToMessageID identifies a parent but cannot require a thread.
		return "thread_selector_unavailable"
	}
}

func (p *beeperPlacement) writeText(b *strings.Builder, parent string) {
	fmt.Fprintf(b, "requested: %s\nparent: %d (%s)\n", p.Requested, p.ParentID, textutil.SanitizeTerminal(parent))
	for _, item := range p.Ancestors {
		fmt.Fprintf(b, "ancestor: %d (%s)\n", item.ID, textutil.SanitizeTerminal(item.MessageID))
	}
	if p.Gap != "" {
		fmt.Fprintf(b, "ancestor gap: %s\n", p.Gap)
	}
	level := func(v *int) string {
		if v == nil {
			return "unknown"
		}
		return strconv.Itoa(*v)
	}
	fmt.Fprintf(b, "reply level: %s\nthread level: %s\n", level(p.Reply), level(p.Thread))
	if p.Link != "" {
		fmt.Fprintf(b, "parent link: %s\n", p.Link)
	}
}
