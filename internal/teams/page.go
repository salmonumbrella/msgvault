package teams

import (
	"context"
	"fmt"
	"slices"

	"go.kenn.io/msgvault/internal/store"
)

type preparedMessage struct {
	gm        *ChatMessage
	key       string
	sender    int64
	mentions  []int64
	names     []string
	reactions []store.ReactionRef
	inline    *inlineImages
	id        int64
	err       error
}

type conversationBatch struct {
	key         func(string) string
	opts        ImportOptions
	to          []recipientRef
	complete    *bool
	afterCommit func(*ChatMessage, int64) error
}

// Graph list helpers concatenate pages. Bound writer ownership to the same
// 50-message size we request, even for a full channel history.
func (imp *Importer) persistMessages(ctx context.Context, convID, sourceID int64, messages []ChatMessage, scope conversationBatch, sum *ImportSummary) ([]int64, error) {
	var ids []int64
	for batch := range slices.Chunk(messages, 50) {
		page := make([]preparedMessage, len(batch))
		next := *sum
		for i := range batch {
			if err := ctx.Err(); err != nil {
				return nil, err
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
			return nil, err
		}
		*sum = next
		// Keep failure reports and meeting enrichment (which may call Graph)
		// outside the transaction. Surface a hard error after saving its peers.
		var first error
		for i := range page {
			p := &page[i]
			if p.err != nil {
				if p.gm.DeletedDateTime != nil {
					*scope.complete = false
					if err := imp.recordDeletionFailure(ctx, sum, p.key, p.err); err != nil {
						return nil, fmt.Errorf("save deletion of Teams post %s: %w; record failure: %w", p.key, p.err, err)
					}
				} else {
					if first == nil {
						first = p.err
					}
				}
				continue
			}
			if p.id != 0 {
				ids = append(ids, p.id)
			}
			if scope.afterCommit != nil {
				if err := scope.afterCommit(p.gm, p.id); err != nil {
					return nil, err
				}
			}
		}
		if first != nil {
			return nil, first
		}
	}
	return ids, nil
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
	if hostedRe.MatchString(gm.Body.Content) {
		id, err := imp.store.TeamsInlineMessageID(ctx, sourceID, convID, p.key, gm.ID)
		if err != nil {
			return err
		}
		messageID = id
	}
	p.inline = imp.prepareInlineImages(ctx, messageID, gm.Body.Content, opts, sum)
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
