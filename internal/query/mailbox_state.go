package query

import (
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

// The legacy conversations.unread_count defaults to zero even without a report.
const liveConversationsSQL = `(SELECT c.id,c.source_conversation_id,c.title,c.conversation_type,` + store.ConversationStateSQL + `
 FROM conversations c LEFT JOIN provider_conversation_observations obs ON obs.conversation_id=c.id)`

func (f TextFilter) conversationConditions(alias string, args []any) (string, []any) {
	var sql string
	if f.InboxState != "" {
		sql += " AND " + alias + ".inbox_state=?"
		args = append(args, f.InboxState)
	}
	if f.ReadState != "" {
		sql += " AND " + alias + ".read_state=?"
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
			expression = "COALESCE((SELECT entry." + filter.column + " FROM analytical_entries entry WHERE entry.message_id=" + messageID + "),'unknown')"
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
