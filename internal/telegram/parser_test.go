package telegram

import (
	"bytes"
	"context"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestExportReaderCancelled(t *testing.T) {
	for _, root := range []string{"testdata/full", "testdata/single"} {
		t.Run(root, func(t *testing.T) {
			require := require.New(t)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := OpenExport(ctx, root)
			require.ErrorIs(err, context.Canceled)
			reader, err := OpenExport(t.Context(), root)
			require.NoError(err)
			defer func() { require.NoError(reader.Close()) }()
			visits := 0
			err = reader.Chats(ctx, func(*Chat) error { visits++; return nil })
			require.ErrorIs(err, context.Canceled)
			assert.Zero(t, visits)
		})
	}
}

func TestExportReaderFull(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	reader, err := OpenExport(t.Context(), "testdata/full")
	require.NoError(err)
	defer func() { require.NoError(reader.Close()) }()
	assert.EqualValues(7000000000000123456, reader.OwnerID())
	assert.Equal("Test Owner", reader.OwnerName())
	var chats []*Chat
	require.NoError(reader.Chats(t.Context(), func(chat *Chat) error { chats = append(chats, chat); return nil }))
	require.Len(chats, 4)
	assert.Equal("user7000000000000555555", chats[0].PeerKey())
	assert.Equal("channel9999999999", chats[1].PeerKey())
	assert.Equal("channel1111111111", chats[2].PeerKey())
	assert.Equal("user7000000000000444444", chats[3].PeerKey())
	assert.Equal("see https://example.org/docs and @alice", chats[0].Messages[1].Text)
	assert.Equal(time.Date(2021, 1, 17, 18, 57, 52, 0, time.UTC), chats[0].Messages[0].SentAt)
	root := t.TempDir()
	testutil.WriteFile(t, root, "result.json", []byte(`{"id":2,"type":"personal_chat","messages":[{"id":1,"type":"message","date_unixtime":"1","text_entities":[{"type":"plain","text":"see "},{"type":"text_link","text":"docs","href":"https://example.org/linkneedle"},{"type":"plain","text":" today"}]}]}`))
	linked, err := OpenExport(t.Context(), root)
	require.NoError(err)
	defer func() { require.NoError(linked.Close()) }()
	require.NoError(linked.Chats(t.Context(), func(chat *Chat) error {
		require.Len(chat.Messages, 1)
		assert.Equal("see docs (https://example.org/linkneedle) today", chat.Messages[0].Text)
		return nil
	}))
}

func TestExportReaderChatsBeforeLeftChats(t *testing.T) {
	root := t.TempDir()
	testutil.WriteFile(t, root, "result.json", []byte(`{"left_chats":{"list":[{"id":2,"type":"bot_chat"}]},"chats":{"about":"export","list":[{"id":1,"type":"saved_messages"}],"extra":true}}`))
	reader, err := OpenExport(t.Context(), root)
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	var peers []string
	require.NoError(t, reader.Chats(t.Context(), func(chat *Chat) error { peers = append(peers, chat.PeerKey()); return nil }))
	assert.Equal(t, []string{"user1", "user2"}, peers)
}

func TestExportReaderLegacyTextArrayAndRawPayload(t *testing.T) {
	root := t.TempDir()
	const raw = `{"id":1, "type":"message","date_unixtime":"1","text":["see ",{"type":"bold","text":"example"}," today"],"extra":true}`
	writeChatExport(t, root, raw)
	reader, err := OpenExport(t.Context(), root)
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	require.NoError(t, reader.Chats(t.Context(), func(chat *Chat) error {
		require.Len(t, chat.Messages, 1)
		assert.Equal(t, "see example today", chat.Messages[0].Text)
		if !bytes.Equal([]byte(raw), chat.Messages[0].RawPayload) {
			t.Errorf("RawPayload = %q, want %q", chat.Messages[0].RawPayload, raw)
		}
		assert.Equal(t, exportRawFormat, chat.Messages[0].RawFormat)
		return nil
	}))
}

func TestExportReaderMalformed(t *testing.T) {
	t.Run("skipped hour", func(t *testing.T) {
		loc, err := time.LoadLocation("Europe/Berlin")
		require.NoError(t, err)
		m := Message{Date: "2020-03-29T02:30:00"}
		require.ErrorContains(t, m.parseDates(loc), "check --timezone")
	})
	for _, tc := range []struct{ name, data, want string }{
		{"missing id", `{"type":"message","date_unixtime":"1","text":""}`, "id must be nonzero"},
		{"sender", `{"id":1,"type":"message","date_unixtime":"1","from_id":"123","text":""}`, "invalid peer id"},
		{"reply peer", `{"id":1,"type":"message","date_unixtime":"1","reply_to_peer_id":"userx","text":""}`, "invalid peer id"},
		{"array text", `{"id":1,"type":"message","date_unixtime":"1","text":["keep",{"text":123}]}`, "text must be a string"},
		{"null text", `{"id":1,"type":"message","date_unixtime":"1","text":null}`, "text must be a string"},
		{"bad time", `{"id":1,"type":"message","date_unixtime":"bad","text":""}`, "date_unixtime"},
		{"missing timezone", `{"id":1,"type":"message","date":"2020-01-01T00:00:00","text":""}`, "--timezone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			root := t.TempDir()
			testutil.WriteFile(t, root, "result.json", []byte(`{"id":5,"name":"Example chat","type":"personal_chat","messages":[`+tc.data+`]}`))
			reader, err := OpenExport(t.Context(), root)
			require.NoError(err)
			defer func() { require.NoError(reader.Close()) }()
			err = reader.Chats(t.Context(), func(*Chat) error { return nil })
			require.ErrorContains(err, tc.want)
			require.ErrorContains(err, "Example chat")
			require.ErrorContains(err, "message ")
		})
	}
	for _, tc := range []struct{ data, want string }{
		{`{} {}`, "trailing content"},
		{`{} trailing`, "trailing content"},
		{`[]`, "expected JSON object"},
		{`{"chats":{"list":[]}`, "unexpected EOF"},
	} {
		t.Run(tc.data, func(t *testing.T) {
			root := t.TempDir()
			testutil.WriteFile(t, root, "result.json", []byte(tc.data))
			_, err := OpenExport(t.Context(), root)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestExportReaderRichMessageEligibility(t *testing.T) {
	root := t.TempDir()
	writeChatExport(t, root,
		`{"id":1,"type":"message","date_unixtime":"1","text":"Ready"}`,
		`{"id":2,"type":"message","date_unixtime":"1","text":"Ready","rich_message":null}`,
		`{"id":3,"type":"message","date_unixtime":"1","text":"Ready","rich_message":{"blocks":[]}}`,
	)
	reader, err := OpenExport(t.Context(), root)
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	require.NoError(t, reader.Chats(t.Context(), func(chat *Chat) error {
		require.Len(t, chat.Messages, 3)
		for _, m := range chat.Messages[:2] {
			assert.True(t, m.supported(), "message %d", m.ID)
			assert.Equal(t, "Ready", m.Text, "message %d", m.ID)
		}
		assert.False(t, chat.Messages[2].supported())
		assert.Empty(t, chat.Messages[2].Text)
		return nil
	}))
}

func TestExportReaderOlderPeers(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	for _, tc := range []struct{ peer, chat string }{
		{"user3", `{"id":4294967299,"type":"personal_chat","messages":[{"id":1,"type":"service","actor_id":3,"action":"joined_telegram"}]}`},
		{"chat7", `{"id":8589934599,"type":"private_group","messages":[]}`},
		{"channel7", `{"id":8589934599,"type":"private_channel","messages":[{"id":1,"type":"service","date":"2020-01-01T12:00:00","action":"create_channel"}]}`},
	} {
		t.Run("service only "+tc.peer, func(t *testing.T) {
			root := t.TempDir()
			testutil.WriteFile(t, root, resultFile, []byte(tc.chat))
			reader, err := OpenExport(t.Context(), root)
			require.NoError(t, err)
			defer func() { require.NoError(t, reader.Close()) }()
			require.NoError(t, reader.Chats(t.Context(), func(c *Chat) error {
				assert.Equal(t, tc.peer, c.PeerKey())
				return nil
			}))
		})
	}
	for _, tc := range []struct {
		name, id, fields string
		want             []string
	}{
		{"numeric peers", "4294967299", `"date":"2020-01-01T12:00:00","from_id":3`, []string{"user3", "user4"}},
		{"string peers", "3", `"date":"2020-01-01T12:00:00","from_id":"user3"`, []string{"user3", "user4294967300"}},
		{"unix time", "3", `"date_unixtime":"1"`, []string{"user3", "user4294967300"}},
		{"no evidence", "3", `"date":"2020-01-01T12:00:00"`, []string{"user3", "user4294967300"}},
	} {
		t.Run("empty chat beside "+tc.name, func(t *testing.T) {
			root := t.TempDir()
			testutil.WriteFile(t, root, resultFile, []byte(`{"chats":{"list":[{"id":4294967300,"type":"personal_chat","messages":[]},`+
				`{"id":`+tc.id+`,"type":"personal_chat","messages":[{"id":1,"type":"message",`+tc.fields+`,"text":"hello"}]}]}}`))
			reader, err := OpenExport(t.Context(), root)
			require.NoError(t, err)
			defer func() { require.NoError(t, reader.Close()) }()
			reader.location = loc
			var peers []string
			require.NoError(t, reader.Chats(t.Context(), func(c *Chat) error {
				peers = append(peers, c.PeerKey())
				return nil
			}))
			assert.Equal(t, tc.want, peers)
		})
	}
	for _, tc := range []struct {
		name, chat, fields, peer, sender, reply string
	}{
		{"bare user", `"id":4294967299,"type":"personal_chat"`, `"from_id":3,`, "user3", "user3", ""},
		{"group", `"id":8589934599,"type":"private_group"`, `"from_id":4294967299,"reply_to_peer_id":8589934599,`, "chat7", "user3", "chat7"},
		{"supergroup", `"id":8589934599,"type":"private_supergroup"`, `"from_id":8589934599,"reply_to_peer_id":4294967299,`, "channel7", "channel7", "user3"},
		{"channel post", `"id":8589934599,"type":"public_channel"`, "", "channel7", "", ""},
		{"large bare user", `"id":4294967299,"type":"personal_chat"`, `"from_id":"user4294967299",`, "user4294967299", "user4294967299", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			raw := `{"id":1,"type":"message",` + tc.fields + `"date":"2020-01-01T12:00:00","edited":"1970-01-01T00:00:00","text":"hello"}`
			testutil.WriteFile(t, root, resultFile, []byte(`{`+tc.chat+`,"messages":[`+raw+`]}`))
			reader, err := OpenExport(t.Context(), root)
			require.NoError(t, err)
			defer func() { require.NoError(t, reader.Close()) }()
			reader.location = loc
			require.NoError(t, reader.Chats(t.Context(), func(c *Chat) error {
				assert.Equal(t, tc.peer, c.PeerKey())
				require.Len(t, c.Messages, 1)
				m := c.Messages[0]
				assert.Equal(t, tc.sender, m.FromID)
				assert.Equal(t, tc.reply, m.ReplyToPeerID)
				assert.Equal(t, time.Date(2020, 1, 1, 11, 0, 0, 0, time.UTC), m.SentAt)
				assert.False(t, m.edited())
				assert.Equal(t, raw, string(m.RawPayload))
				return nil
			}))
		})
	}
}
