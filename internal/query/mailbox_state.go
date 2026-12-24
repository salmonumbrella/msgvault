package query

import (
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

type conversationProjection struct {
	join, inbox, read string
}

var liveConversationState = conversationProjection{
	join:  " LEFT JOIN provider_conversation_observations obs ON obs.conversation_id=c.id",
	inbox: store.ConversationInboxStateSQL,
	read:  store.ConversationReadStateSQL,
}

func (f TextFilter) conversationConditions(inbox, read string, args []any) (string, []any) {
	var sql string
	if f.InboxState != "" {
		sql += " AND " + inbox + "=?"
		args = append(args, f.InboxState)
	}
	if f.ReadState != "" {
		sql += " AND " + read + "=?"
		args = append(args, f.ReadState)
	}
	return sql, args
}

// mailboxStateConditions filters either projected Explore columns or facts
// identified by a message ID expression. Expressions come from query code;
// every filter value remains a bound argument.
func mailboxStateConditions(context Context, messageID string) ([]string, []any) {
	var conditions []string
	var args []any
	for _, filter := range []struct {
		values []string
		column string
	}{
		{context.InboxStates, "inbox_state"}, {context.ReadStates, "read_state"},
	} {
		if len(filter.values) == 0 {
			continue
		}
		expression := filter.column
		if messageID != "" {
			expression = "COALESCE((SELECT mailbox." + filter.column + " FROM mailbox_state mailbox WHERE mailbox.message_id=" + messageID + "),(SELECT c." + filter.column + " FROM messages m JOIN conversations c ON c.id=m.conversation_id WHERE m.id=" + messageID + "),'unknown')"
		}
		placeholders := make([]string, len(filter.values))
		for i, value := range filter.values {
			placeholders[i] = "?"
			args = append(args, value)
		}
		conditions = append(conditions, expression+" IN ("+strings.Join(placeholders, ",")+")")
	}
	return conditions, args
}
