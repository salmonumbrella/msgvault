package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/msgvault/internal/store"
)

func TestParseNoteMentions(t *testing.T) {
	body := "Lunch with @[Rowan Vale](person:12) and @[Alex Example](person:7), again @[R](person:12). Not @Rowan or @[x](person:0)."
	assert.Equal(t, []int64{7, 12}, store.ParseNoteMentions(body))
	assert.Equal(t, "Lunch with @Rowan Vale and @Alex Example, again @R. Not @Rowan or @[x](person:0).", store.PlainNoteText(body))
	malformed := "@[x\ny](person:3) @[x](person:9223372036854775808)"
	assert.Empty(t, store.ParseNoteMentions(malformed))
	assert.Equal(t, malformed, store.PlainNoteText(malformed))
}
