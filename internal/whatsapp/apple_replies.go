package whatsapp

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"math"

	"go.kenn.io/msgvault/internal/store"
)

const appleMediaJoin = "LEFT JOIN ZWAMEDIAITEM mi ON mi.Z_PK = m.ZMEDIAITEM"

// appleProtoWalk visits every length-delimited field (non-nil payload) and
// varint (nil payload) in order. It validates the whole blob, so a truncated
// trailing field cannot create a link or edit; callers must ignore visits
// when it reports false.
func appleProtoWalk(metadata []byte, visit func(field uint64, payload []byte, number uint64)) bool {
	for len(metadata) > 0 {
		key, n := binary.Uvarint(metadata)
		field := key >> 3
		if n <= 0 || field == 0 || field > (1<<29)-1 {
			return false
		}
		metadata = metadata[n:]
		var size int
		switch key & 7 {
		case 0:
			var v uint64
			v, size = binary.Uvarint(metadata)
			visit(field, nil, v)
		case 1:
			size = 8
		case 2:
			length, width := binary.Uvarint(metadata)
			if width <= 0 || length > math.MaxInt {
				return false
			}
			payloadSize := int(length)
			if payloadSize > len(metadata)-width {
				return false
			}
			size = width + payloadSize
			visit(field, metadata[width:size], 0)
		case 5:
			size = 4
		default:
			return false
		}
		if size <= 0 || size > len(metadata) {
			return false
		}
		metadata = metadata[size:]
	}
	return true
}

// appleProtoField returns the last length-delimited payload and last varint
// for one field number, or nothing when the blob is malformed.
func appleProtoField(metadata []byte, want uint64) (payload []byte, number uint64) {
	ok := appleProtoWalk(metadata, func(field uint64, p []byte, v uint64) {
		switch {
		case field != want:
		case p != nil:
			payload = p
		default:
			number = v
		}
	})
	if !ok {
		return nil, 0
	}
	return payload, number
}

func appleQuotedStanza(metadata []byte) string {
	stanza, _ := appleProtoField(metadata, 5)
	for _, char := range stanza {
		if char < '!' || char > '~' {
			return ""
		}
	}
	return string(stanza)
}

type appleReply struct {
	messageID      int64
	conversationID int64
	chatRowID      int64
	targetID       int64
	stanzaID       string
}

// appendAppleReplies uses archived targets from the current batch first.
// Keep the rest until later pages and chats have been stored.
func appendAppleReplies(
	replies []appleReply, messages []appleMessage, stored map[string]store.StoredMessage,
	duplicateStanzas map[string]struct{},
) []appleReply {
	for _, message := range messages {
		quoted := message.QuotedStanzaID
		if _, duplicate := duplicateStanzas[quoted]; duplicate || quoted == message.StanzaID {
			continue
		}
		archived := stored[cmp.Or(message.reusedID, message.StanzaID)]
		if archived.ReplyToMessageID.Valid {
			continue
		}
		reply := appleReply{messageID: archived.ID, conversationID: archived.ConversationID, chatRowID: message.ChatRowID, stanzaID: quoted}
		if target := stored[quoted]; target.Raw != nil {
			reply.targetID = target.ID
		}
		replies = append(replies, reply)
	}
	return replies
}

// linkAppleReplies returns the chat rows that still have unresolved replies.
func (imp *Importer) linkAppleReplies(
	ctx context.Context, sourceID int64, replies []appleReply, shared sharedIDs,
) (map[int64]struct{}, error) {
	var pending []string
	for _, reply := range replies {
		if reply.targetID == 0 {
			pending = append(pending, reply.stanzaID)
		}
	}
	targets, err := imp.store.StoredMessagesContext(ctx, sourceID, appleRawFormat, pending)
	if err != nil {
		return nil, fmt.Errorf("load Apple reply targets: %w", err)
	}
	unresolvedChats := make(map[int64]struct{})
	for _, reply := range replies {
		targetID := reply.targetID
		if quoted, ok := shared.target(reply.stanzaID, reply.conversationID); ok {
			if quoted == 0 {
				continue
			}
			targetID = quoted
		}
		if targetID == 0 {
			target := targets[reply.stanzaID]
			// A same-source message imported from Android does not establish
			// that the quoted stanza was imported from ChatStorage.sqlite.
			if target.Raw == nil {
				unresolvedChats[reply.chatRowID] = struct{}{}
				continue
			}
			targetID = target.ID
		}
		if err := imp.store.SetMessageReplyContext(ctx, reply.messageID, targetID); err != nil {
			return nil, fmt.Errorf("link Apple reply: %w", err)
		}
	}
	return unresolvedChats, nil
}
