package imazingcsv

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"go.kenn.io/msgvault/internal/store"
)

type reaction struct {
	name, kind, value string
	at                time.Time
}

var reactionLine = regexp.MustCompile(`^(.+?) reacted with (a sticker|\S+) on (.+)$`)

func parseReactions(cell string, loc *time.Location) ([]reaction, int) {
	var reactions []reaction
	skipped := 0
	for line := range strings.Lines(cell) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := reactionLine.FindStringSubmatch(line)
		if parts == nil {
			skipped++
			continue
		}
		wall, err := time.Parse("1/2/2006 3:04:05 PM", parts[3])
		if err != nil {
			skipped++
			continue
		}
		at, err := ParseWallTime(wall.Format(time.DateTime), loc)
		if err != nil {
			skipped++
			continue
		}
		r := reaction{name: parts[1], kind: "emoji", value: parts[2], at: at}
		if r.value == "a sticker" {
			r.kind, r.value = "sticker", "sticker"
		}
		reactions = append(reactions, r)
	}
	return reactions, skipped
}

func importReactions(
	ctx context.Context, st *store.Store, owner participantIdentity, plans []*plannedMessage,
) (int, int, error) {
	var ids []int64
	read, skipped := 0, 0
	for _, plan := range plans {
		skipped += plan.row.ReactionsSkipped
		if len(plan.row.Reactions) > 0 {
			ids = append(ids, plan.messageID)
			read += len(plan.row.Reactions)
		}
	}
	archived, err := st.MessageReactionsBatchContext(ctx, ids)
	if err != nil {
		return 0, 0, err
	}
	for _, plan := range plans {
		for _, r := range plan.row.Reactions {
			if err := saveReaction(ctx, st, owner, plan, r, archived[plan.messageID]); err != nil {
				return 0, 0, err
			}
		}
	}
	return read, skipped, nil
}

func saveReaction(
	ctx context.Context, st *store.Store, owner participantIdentity, plan *plannedMessage,
	r reaction, archived []store.ReactionRef,
) error {
	// Resolve addresses before the skip, so a retry still records their observations.
	id, err := addressReactorID(ctx, st, plan.chat, r.name)
	if err != nil {
		return fmt.Errorf("resolve reactor address: %w", err)
	}
	if r.alreadyArchived(plan.row.Reactions, archived) {
		return nil
	}
	if id == 0 {
		if id, err = reactorID(ctx, st, owner, plan.chat, r.name); err != nil {
			return fmt.Errorf("resolve reactor: %w", err)
		}
	}
	if err := st.UpsertReaction(ctx, plan.messageID, id, r.kind, r.value, r.at); err != nil {
		return fmt.Errorf("save reaction: %w", err)
	}
	return nil
}

// A shorter export can lose the sender row linking a name to a phone.
// Count matches because several people can send the same emoji in one second.
func (r reaction) alreadyArchived(cell []reaction, archived []store.ReactionRef) bool {
	saved := 0
	for _, old := range archived {
		if old.Value == r.value && old.CreatedAt.Equal(r.at) {
			saved++
		}
	}
	if saved == 0 {
		return false
	}
	listed := 0
	for _, line := range cell {
		if line.value == r.value && line.at.Equal(r.at) {
			listed++
		}
	}
	return saved >= listed
}

// addressReactorID returns 0 when name is not an email address or phone number.
func addressReactorID(ctx context.Context, st *store.Store, chat *chatPlan, name string) (int64, error) {
	if strings.Contains(name, "@") || strings.IndexFunc(name, unicode.IsLetter) == -1 {
		if identity, err := normalizeIdentity(name, ""); err == nil && identity.Kind != identityOpaque {
			id, err := ensureIdentity(ctx, st, identity)
			if err != nil {
				return 0, err
			}
			// Recipients are already saved. Keep the address for source observations.
			addChatParticipant(chat, identity)
			chat.participantIDs[identity.key()] = id
			return id, nil
		}
	}
	return 0, nil
}

func reactorID(ctx context.Context, st *store.Store, owner participantIdentity, chat *chatPlan, name string) (int64, error) {
	if name == "You" {
		return chat.participantIDs[owner.key()], nil
	}
	want := normalizeChat(name)
	var match int64
	for key, participant := range chat.participants {
		if normalizeChat(participant.DisplayName) == want {
			if match != 0 {
				match = 0
				break
			}
			match = chat.participantIDs[key]
		}
	}
	if match != 0 {
		return match, nil
	}
	return ensureIdentity(ctx, st, syntheticIdentity(owner.Value, chat.key, "member", name))
}
