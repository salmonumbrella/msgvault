package beeper

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

type preparedMessage struct {
	m           *Message
	retiredID   int64
	refresh     bool
	sender      int64
	mentions    []int64
	reactions   []store.ReactionRef
	attachments []store.AttachmentRef
	mediaErrors int64
	mediaReady  bool
}

type pageMode struct {
	refresh     bool
	insertFloor time.Time
}

// processPage resolves participants and fetches reaction targets and media
// before taking the store's shared identity lock and source write fence.
func (imp *Importer) processPage(ctx context.Context, cc *chatScope, messages []*Message, mode pageMode, existing map[string]int64, sum *ImportSummary) error {
	var prepErr error
	before := *sum
	// A reaction may refresh a message already seen in this page. Its media
	// must reflect earlier events even though their rows are not committed yet.
	media := make(map[string][]store.AttachmentRef)
	page := make([]preparedMessage, 0, len(messages))
	for _, m := range messages {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := preparedMessage{m: m, refresh: m.Type == "REACTION"}
		if p.refresh {
			if !mode.refresh || m.LinkedMessageID == "" {
				continue
			}
			target, err := imp.reactionTarget(ctx, cc, m, existing, sum)
			if err != nil {
				prepErr = err
				break
			}
			if target == nil {
				continue
			}
			p.m = target
		} else if !m.IsDeleted && !persistsMessageRow(m) {
			continue
		}
		if !p.m.IsDeleted {
			id := existing[p.m.ID]
			if id == 0 && cc.opts.hasInvalidatedMessages {
				match, skip, err := imp.findInvalidatedMatch(ctx, cc, p.m, sum)
				if err != nil {
					prepErr = err
					break
				}
				if skip {
					continue
				}
				p.retiredID = match
				id = match
			}
			// Keep-history backfills and reaction refreshes may update retired
			// messages before the floor, but must not insert unknown history.
			floor := mode.insertFloor
			if p.refresh && !cc.opts.Full && !cc.cs.ReanchorBackfill && cc.cs.ReconcileAfter != "" {
				floor = parseReconcileAfter(cc.cs.ReconcileAfter)
			}
			if id == 0 && !floor.IsZero() && (p.refresh || !p.m.Timestamp.IsZero()) && p.m.Timestamp.Before(floor) {
				continue
			}
			if prepErr = imp.prepareMessage(ctx, cc, &p, id, sum, media[p.m.ID]); prepErr != nil {
				break
			}
			if p.attachments != nil {
				media[p.m.ID] = p.attachments
			}
		}
		page = append(page, p)
		if sum.Stopped {
			break
		}
	}
	// Preserve completed work on a retry or budget stop. The caller still
	// needs the preparation error to keep its cursor at the start of the page.
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(page) == 0 {
		return prepErr
	}
	imp.res.followPageMerges(page)
	if err := imp.writePage(ctx, cc, page, existing, sum, before); err != nil {
		return err
	}
	return prepErr
}

// A later resolution can merge an earlier sender, mention or reaction author
// before the store has rows to move. Follow the full chain before writing.
func (r *participantResolver) followPageMerges(page []preparedMessage) {
	if len(r.mergedInto) == 0 {
		return
	}
	owner := func(id int64) int64 {
		for r.mergedInto[id] != 0 {
			id = r.mergedInto[id]
		}
		return id
	}
	for i := range page {
		p := &page[i]
		p.sender = owner(p.sender)
		seen := make(map[int64]bool)
		mentions := p.mentions[:0]
		for _, id := range p.mentions {
			id = owner(id)
			if !seen[id] {
				seen[id] = true
				mentions = append(mentions, id)
			}
		}
		p.mentions = mentions
		for j, reaction := range p.reactions {
			p.reactions[j].ParticipantID = owner(reaction.ParticipantID)
		}
	}
}

func (imp *Importer) prepareMessage(ctx context.Context, cc *chatScope, p *preparedMessage, id int64, sum *ImportSummary, prior []store.AttachmentRef) error {
	m := p.m
	var err error
	p.sender, err = imp.res.resolveIDForPolicy(ctx, m.SenderID, m.SenderName, cc.convID)
	if err != nil {
		return err
	}
	p.mentions, err = imp.resolveMentions(ctx, cc.convID, m)
	if err != nil {
		return err
	}
	p.reactions, err = imp.resolveReactions(ctx, cc.convID, m)
	if err != nil {
		return err
	}
	before := sum.Errors
	requestCtx, cancel := cc.opts.requestContext(ctx)
	p.attachments, p.mediaReady = imp.prepareAttachments(requestCtx, cc.syncID, id, cc.chatID, m, cc.opts, sum, prior)
	cancel()
	p.mediaErrors = sum.Errors - before
	if cc.opts.budgetExpired() {
		sum.Stopped = true
	}
	return ctx.Err()
}

// A bad row rolls back to its savepoint. Commit successful neighbors, then
// report the error so the caller retries the page without moving its cursor.
func (imp *Importer) writePage(ctx context.Context, cc *chatScope, page []preparedMessage, existing map[string]int64, sum *ImportSummary, before ImportSummary) error {
	chat, last := *cc.cs, imp.lastCheckpoint
	cc.cs.Unfinished = maps.Clone(cc.cs.Unfinished)
	var failed error
	err := imp.store.WithSourceWriteTxContext(ctx, cc.sourceID, func(ctx context.Context) error {
		checkpoint := false
		for i := range page {
			p := &page[i]
			m := p.m
			var id int64
			var unfinished bool
			var auxTxErr error
			itemErr, txErr := imp.store.WithSourceWriteSavepoint(ctx, func() error {
				if m.IsDeleted {
					return imp.store.MarkMessageDeletedContext(ctx, cc.sourceID, m.ID)
				}
				if p.retiredID != 0 && existing[m.ID] == 0 {
					rekeyed, err := imp.store.RekeyInvalidatedBeeperMessage(ctx, cc.sourceID, p.retiredID, m.ID)
					if err != nil {
						return err
					}
					if !rekeyed {
						return fmt.Errorf("retired Beeper message %d no longer available", p.retiredID)
					}
				}
				var err error
				id, unfinished, err, auxTxErr = imp.persistMessage(ctx, cc, p, sum)
				return err
			})
			if txErr != nil || auxTxErr != nil {
				return errors.Join(txErr, auxTxErr)
			}
			if itemErr != nil {
				sum.Errors++
				failed = errors.Join(failed, fmt.Errorf("write Beeper message %q: %w", m.ID, itemErr))
				continue
			}
			if !p.refresh {
				sum.MessagesProcessed++
			}
			if m.IsDeleted {
				continue
			}
			if !unfinished {
				sum.mediaErrorsWithMarkers += p.mediaErrors
			}
			if p.refresh {
				sum.ReactionsRefreshed++
			}
			if existing[m.ID] != 0 || p.retiredID != 0 {
				sum.MessagesUpdated++
			} else {
				sum.MessagesAdded++
			}
			existing[m.ID] = id
			if unfinished {
				cc.cs.markUnfinished(m.ID, m.Timestamp)
				checkpoint = true
			} else {
				delete(cc.cs.Unfinished, m.ID)
			}
			if m.LinkedMessageID != "" {
				cc.cs.PendingReplies = append(cc.cs.PendingReplies, [2]string{m.ID, m.LinkedMessageID})
			}
		}
		// Commit retry markers together with the raw JSON that would otherwise
		// make reconcile skip these messages. The cursor still points at this page.
		if checkpoint {
			return imp.checkpointNowContext(ctx, cc.syncID, cc.state, sum)
		}
		return nil
	})
	if err != nil {
		*sum, *cc.cs, imp.lastCheckpoint = before, chat, last
		return err
	}
	return failed
}

// Auxiliary writes are retryable. Isolate each one so even a PostgreSQL
// statement error leaves the rest of the message writable.
func (imp *Importer) persistMessage(ctx context.Context, cc *chatScope, p *preparedMessage, sum *ImportSummary) (id int64, unfinished bool, itemErr, txErr error) {
	m := p.m
	msg, text := mapMessage(m, cc.convID, cc.sourceID)
	if p.sender != 0 {
		msg.SenderID = sql.NullInt64{Int64: p.sender, Valid: true}
	}
	id, err := imp.store.UpsertMessageContext(ctx, &msg)
	if err != nil {
		return 0, false, err, nil
	}
	html := MessageHTML(m)
	if err := imp.store.UpsertMessageBodyContext(ctx, id, sql.NullString{String: text, Valid: text != ""}, sql.NullString{String: html, Valid: html != ""}); err != nil {
		return 0, false, err, nil
	}
	unfinished = !p.mediaReady
	auxiliary := func(write func() error) {
		if txErr != nil {
			return
		}
		var itemErr error
		itemErr, txErr = imp.store.WithSourceWriteSavepoint(ctx, write)
		if itemErr != nil {
			sum.Errors++
			unfinished = true
		}
	}
	if p.sender != 0 && !cc.membershipComplete {
		auxiliary(func() error {
			return imp.store.EnsureConversationParticipantContext(ctx, cc.convID, p.sender, "member")
		})
	}
	auxiliary(func() error { return imp.store.UpsertFTSContext(ctx, id, "", text, m.SenderName, "", "") })
	if m.EditedTimestamp != nil && !m.EditedTimestamp.IsZero() {
		auxiliary(func() error { return imp.store.SetMessageEditedContext(ctx, id) })
	}
	if p.attachments != nil {
		auxiliary(func() error {
			if err := imp.store.ReplaceMessageBeeperAttachmentsContext(ctx, id, p.attachments); err != nil {
				return err
			}
			return imp.store.RecomputeMessageAttachmentStatsContext(ctx, id)
		})
	}
	auxiliary(func() error {
		return imp.store.ReplaceMessageRecipientsContext(ctx, id, "mention", p.mentions, make([]string, len(p.mentions)))
	})
	auxiliary(func() error { return imp.store.ReplaceReactionsContext(ctx, id, p.reactions) })
	if txErr != nil {
		return 0, false, nil, txErr
	}
	raw := []byte(m.Raw)
	if len(raw) == 0 {
		raw, err = json.Marshal(m, json.Deterministic(true))
		if err != nil {
			return 0, false, fmt.Errorf("marshal beeper message raw archive: %w", err), nil
		}
	}
	return id, unfinished, imp.store.UpsertMessageRawWithFormatContext(ctx, id, raw, rawArchiveFormat), nil
}
