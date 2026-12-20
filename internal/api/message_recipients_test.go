package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/msgvault/internal/query"
)

func TestMessageDetailFromQuerySkipsPeersWithoutEmail(t *testing.T) {
	peer := query.Address{ParticipantID: 17}
	msg := &query.MessageDetail{To: []query.Address{peer}}
	assert.Equal(t, []string{}, messageDetailFromQuery(msg).To)
	msg.To = append(msg.To, query.Address{Email: "rcpt@example.com"})
	assert.Equal(t, []string{"rcpt@example.com"}, messageDetailFromQuery(msg).To)
}
