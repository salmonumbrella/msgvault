package teams

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

type preparedMessage struct {
	gm          *ChatMessage
	key         string
	sender      int64
	mentions    []int64
	names       []string
	reactions   []store.ReactionRef
	inline      *inlineImages
	hostedCount int
	id          int64
	err         error
}

type conversationBatch struct {
	key         func(string) string
	opts        ImportOptions
	to          []recipientRef
	complete    *bool
	channel     bool
	afterCommit func(*ChatMessage, int64) error
}

// Graph list helpers concatenate pages. Bound writer ownership to the same
// 50-message size we request, even for a full channel history.
func (imp *Importer) persistMessages(ctx context.Context, convID, sourceID int64, messages []ChatMessage, scope conversationBatch, sum *ImportSummary) error {
	var ids []int64
	var replies []*ChatMessage
	var first error
	for batch := range slices.Chunk(messages, 50) {
		page := make([]preparedMessage, len(batch))
		next := *sum
		for i := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			p := &page[i]
			p.gm = &batch[i]
			p.key = scope.key(p.gm.ID)
			p.err = imp.prepareMessage(ctx, convID, sourceID, p, scope.opts, &next)
		}
		err := imp.store.WithSourceWriteTxContext(ctx, sourceID, func(ctx context.Context) error {
			for i := range page {
				p := &page[i]
				if p.err != nil {
					continue
				}
				item := next
				var added bool
				var txErr error
				p.err, txErr = imp.store.WithSourceWriteSavepoint(ctx, func() error {
					var err error
					p.id, added, err = imp.writeMessage(ctx, convID, sourceID, p, &item, scope.to)
					return err
				})
				if txErr != nil {
					return txErr
				}
				if errors.Is(p.err, errPageWrite) || errors.Is(p.err, context.Canceled) || errors.Is(p.err, context.DeadlineExceeded) {
					return p.err
				}
				if p.err == nil {
					next = item
					if added {
						next.MessagesAdded++
					}
					next.MessagesProcessed++
				}
			}
			return ctx.Err()
		})
		if err != nil {
			return err
		}
		*sum = next
		// Keep failure reports and meeting enrichment (which may call Graph)
		// outside the transaction. Surface a hard error after saving its peers.
		for i := range page {
			p := &page[i]
			if p.err == nil && p.id != 0 {
				ids = append(ids, p.id)
				if p.gm.ReplyToID != "" {
					replies = append(replies, p.gm)
				}
			}
			err := imp.finishMessage(ctx, p, scope, sum)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if first == nil {
				first = err
			}
		}
		if first != nil {
			break
		}
	}
	// Graph may return children before their parents. Finish the committed
	// messages even when one item failed and the cursor must stay put.
	for _, gm := range replies {
		if err := imp.store.SetReplyToContext(ctx, sourceID, scope.key(gm.ID), scope.key(gm.ReplyToID)); err != nil {
			if !scope.channel {
				return errors.Join(first, err)
			}
			sum.Errors++
		}
	}
	if _, err := imp.store.RefreshConversationPolicyIfNeeded(ctx, []int64{convID}, time.Now()); err != nil {
		return errors.Join(first, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	imp.enqueueEmbeddings(ctx, scope.opts, sum, ids)
	return errors.Join(first, ctx.Err())
}

func (imp *Importer) finishMessage(ctx context.Context, p *preparedMessage, scope conversationBatch, sum *ImportSummary) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var reportErr error
	if p.err != nil {
		if p.gm.DeletedDateTime == nil {
			return p.err
		}
		*scope.complete = false
		if err := imp.recordDeletionFailure(ctx, sum, p.key, p.err); err != nil {
			reportErr = fmt.Errorf("save deletion of Teams post %s: %w; record failure: %w", p.key, p.err, err)
		}
		// The meeting note has its own deletion marker. Try it even if
		// saving or reporting the chat tombstone failed.
	}
	if scope.afterCommit != nil {
		return errors.Join(reportErr, scope.afterCommit(p.gm, p.id))
	}
	return reportErr
}

func (imp *Importer) prepareMessage(ctx context.Context, convID, sourceID int64, p *preparedMessage, opts ImportOptions, sum *ImportSummary) error {
	gm := p.gm
	if gm.DeletedDateTime != nil {
		return nil
	}
	if gm.From != nil {
		pid, err := imp.res.resolve(ctx, identityOf(gm.From), convID)
		if err != nil {
			return err
		}
		p.sender = pid
	}
	var messageID int64
	raws := hostedRe.FindAllString(gm.Body.Content, -1)
	p.hostedCount = len(raws)
	if len(raws) > 0 {
		id, err := imp.store.TeamsInlineMessageID(ctx, sourceID, convID, p.key, gm.ID)
		if err != nil {
			return err
		}
		messageID = id
	}
	p.inline = imp.prepareInlineImages(ctx, messageID, raws, opts, sum)
	for i := range gm.Mentions {
		m := &gm.Mentions[i]
		if m.Mentioned == nil {
			continue
		}
		id := identityOf(m.Mentioned)
		if id == nil {
			continue
		}
		pid, rerr := imp.res.resolve(ctx, id, convID)
		if rerr != nil || pid == 0 {
			continue
		}
		p.mentions = append(p.mentions, pid)
		p.names = append(p.names, id.DisplayName)
	}
	reactions := make([]store.ReactionRef, 0, len(gm.Reactions))
	for _, rc := range gm.Reactions {
		pid, _ := imp.res.resolve(ctx, identityOf(rc.User), convID)
		if pid != 0 {
			reactions = append(reactions, store.ReactionRef{
				ParticipantID: pid,
				Type:          rc.ReactionType,
				Value:         rc.ReactionType,
				CreatedAt:     rc.CreatedDateTime,
			})
		}
	}
	p.reactions = reactions
	return ctx.Err()
}

// An auxiliary savepoint failure must escape the enclosing message savepoint.
var errPageWrite = errors.New("Teams page savepoint failed")

// Preserve the importer's best-effort writes without leaving a failed SQL
// statement in the surrounding transaction (notably on PostgreSQL).
func (imp *Importer) auxiliaryWrite(ctx context.Context, sum *ImportSummary, write func() error) (bool, error) {
	itemErr, txErr := imp.store.WithSourceWriteSavepoint(ctx, write)
	if txErr != nil {
		return false, errors.Join(errPageWrite, txErr)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if errors.Is(itemErr, context.Canceled) || errors.Is(itemErr, context.DeadlineExceeded) {
		return false, itemErr
	}
	if itemErr != nil {
		sum.Errors++
		return false, nil
	}
	return true, nil
}
