package telegramsync

import (
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/tgmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/search"
)

func userEdit(user int64, id, date int, text string) *tg.UpdateEditMessage {
	return &tg.UpdateEditMessage{Message: &tg.Message{
		PeerID: &tg.PeerUser{UserID: user}, ID: id, EditDate: date, Message: text,
	}}
}

func TestSyncAppliesEditToArchivedMessage(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(3, nil), topID: 3}
	original := srv.messages[1].(*tg.Message)
	original.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: 1}
	original.Media = &tg.MessageMediaPhoto{Photo: &tg.PhotoEmpty{ID: 100}}
	api := tg.NewClient(srv.invoker(t))
	_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)

	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		if req.Pts == 10 {
			assert.Equal(t, 2, req.Qts)
			assert.Equal(t, 100, req.Date)
			return &tg.UpdatesDifferenceSlice{
				OtherUpdates: []tg.UpdateClass{
					userEdit(11, 2, 101, "first"),
					userEdit(11, 2, 102, "revised"),
					userEdit(11, 999, 103, "absent"),
					userEdit(12, 2, 104, "excluded"),
				},
				IntermediateState: tg.UpdatesState{Pts: 14, Qts: 3, Date: 104},
			}, nil
		}
		require.Equal(t, 14, req.Pts)
		assert.Equal(t, 3, req.Qts)
		assert.Equal(t, 104, req.Date)
		return &tg.UpdatesDifference{State: tg.UpdatesState{Pts: 15, Qts: 4, Date: 105}}, nil
	}
	summary, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	assert.Zero(t, summary.MessagesAdded)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 15, state.Pts)
	assert.Equal(t, 4, state.Qts)
	assert.Equal(t, 105, state.Date)
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:2", "user11:999", "user12:2"})
	require.NoError(t, err)
	require.Len(t, ids, 1)
	id := ids["user11:2"]
	body, raw, err := st.GetMessageBodyAndRawContext(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "revised", body)
	var decoded tg.Message
	require.NoError(t, decoded.Decode(&bin.Buffer{Buf: raw}))
	assert.Equal(t, "revised", decoded.Message)
	var snippet string
	var edited bool
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT snippet, is_edited FROM messages WHERE id = ?"), id).Scan(&snippet, &edited))
	assert.Equal(t, "revised", snippet)
	assert.True(t, edited)
	meta, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.Contains(t, meta.String, "user11:1")
	slots, err := st.MessageMIMEAttachmentsContext(ctx, id)
	require.NoError(t, err)
	require.Len(t, slots, 1)
	assert.Equal(t, "photo", slots[0].SourcePartKey)
	hits, _, err := st.SearchMessageIDsFTSContext(ctx, search.Parse("revised"), 10)
	require.NoError(t, err)
	assert.Equal(t, []int64{id}, hits)

	// Excluding an already archived peer must also exclude its edits.
	srv.diff = func(*tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		return &tg.UpdatesDifference{
			OtherUpdates: []tg.UpdateClass{userEdit(11, 2, 106, "excluded")},
			State:        tg.UpdatesState{Pts: 16, Qts: 4, Date: 106},
		}, nil
	}
	_, err = Sync(ctx, api, st, sourceID, SyncOptions{ExcludeChats: []string{"user11"}})
	require.NoError(t, err)
	body, err = st.GetMessageBodyText(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "revised", body)
}

func TestSyncRetriesFailedEditsAfterHistoryAdvances(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(2, nil), topID: 2}
	api := tg.NewClient(srv.invoker(t))
	_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)

	// Fail the last write of the page, after the first edit's raw and text.
	drop := "DROP TRIGGER fail_edit"
	if st.IsPostgreSQL() {
		_, err = st.DB().ExecContext(ctx, `CREATE FUNCTION fail_edit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'forced failure'; END $$`)
		require.NoError(t, err)
		_, err = st.DB().ExecContext(ctx, `CREATE TRIGGER fail_edit BEFORE UPDATE ON messages
			FOR EACH ROW WHEN (NEW.snippet = 'second') EXECUTE FUNCTION fail_edit()`)
		drop += " ON messages"
	} else {
		_, err = st.DB().ExecContext(ctx, `CREATE TRIGGER fail_edit BEFORE UPDATE ON messages
			WHEN NEW.snippet = 'second' BEGIN SELECT RAISE(ABORT, 'forced failure'); END`)
	}
	require.NoError(t, err)
	srv.messages, srv.topID = makeFakeMessages(3, nil), 3
	newest := srv.messages[0].(*tg.Message)
	newest.EditDate, newest.Message = 110, "newer history"
	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		if req.Pts == 13 {
			return nil, tgerr.New(420, "FLOOD_WAIT_600")
		}
		require.Equal(t, 10, req.Pts)
		return &tg.UpdatesDifferenceSlice{
			OtherUpdates: []tg.UpdateClass{
				userEdit(11, 1, 101, "first"), userEdit(11, 2, 102, "second"), userEdit(11, 3, 103, "older edit"),
			},
			IntermediateState: tg.UpdatesState{Pts: 13, Date: 103},
		}, nil
	}
	summary, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.ErrorContains(t, err, "forced failure")
	assert.Equal(t, int64(1), summary.MessagesAdded)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 10, state.Pts)
	assert.Equal(t, 3, state.Peers["user11"])
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:1", "user11:2", "user11:3"})
	require.NoError(t, err)
	check := func(key, want string) {
		t.Helper()
		body, raw, err := st.GetMessageBodyAndRawContext(ctx, ids[key])
		require.NoError(t, err)
		assert.Equal(t, want, body)
		var decoded tg.Message
		require.NoError(t, decoded.Decode(&bin.Buffer{Buf: raw}))
		assert.Equal(t, want, decoded.Message)
	}
	check("user11:1", "msg")
	_, err = st.DB().ExecContext(ctx, drop)
	require.NoError(t, err)
	summary, err = Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	require.NotNil(t, summary.Paused)
	state, err = previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 13, state.Pts)
	assert.Equal(t, 103, state.Date)
	check("user11:1", "first")
	check("user11:2", "second")
	check("user11:3", "newer history")
}

func channelDialogs(t *testing.T, pts int) *tgmock.Mock {
	t.Helper()
	mock := tgmock.New(t)
	mock.Expect().ThenResult(&tg.UserClassVector{Elems: []tg.UserClass{&tg.User{ID: 42, Self: true, FirstName: "Me"}}})
	dialogs := &tg.MessagesDialogs{}
	for _, id := range []int64{44, 55} {
		peer := &tg.PeerChannel{ChannelID: id}
		dialogs.Dialogs = append(dialogs.Dialogs, &tg.Dialog{Peer: peer, TopMessage: 1, Pts: pts})
		dialogs.Messages = append(dialogs.Messages, &tg.Message{PeerID: peer, ID: 1})
		dialogs.Chats = append(dialogs.Chats, &tg.Channel{
			ID: id, AccessHash: id + 1, Broadcast: id == 44, Megagroup: id == 55, Photo: &tg.ChatPhotoEmpty{},
		})
	}
	mock.Expect().ThenResult(dialogs)
	return mock
}

func TestSyncChannelEdits(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	opts := SyncOptions{Channels: true, Limit: 1}
	mock := channelDialogs(t, 20)
	mock.Expect().ThenResult(&tg.UpdatesState{Pts: 10, Date: 100})
	expectHistory(t, mock, 0, usernamePage(&tg.PeerChannel{ChannelID: 44}, nil))
	summary, err := Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)
	require.True(t, summary.LimitReached)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"channel44": 20, "channel55": 20}, state.Channels)

	// Neither channel changed. Only the supergroup still needs history.
	mock = channelDialogs(t, 20)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceEmpty{Date: 101})
	expectHistory(t, mock, 0, usernamePage(&tg.PeerChannel{ChannelID: 55}, nil))
	_, err = Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)

	mock = channelDialogs(t, 22)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceEmpty{Date: 102})
	for _, id := range []int64{44, 55} {
		mock.ExpectFunc(func(b bin.Encoder) {
			req := b.(*tg.UpdatesGetChannelDifferenceRequest)
			assert.Equal(t, &tg.InputChannel{ChannelID: id, AccessHash: id + 1}, req.Channel)
			assert.IsType(t, &tg.ChannelMessagesFilterEmpty{}, req.Filter)
			assert.Equal(t, 100, req.Limit)
			assert.Equal(t, 20, req.Pts)
		}).ThenResult(&tg.UpdatesChannelDifference{Pts: 21, OtherUpdates: []tg.UpdateClass{
			&tg.UpdateEditChannelMessage{Message: &tg.Message{PeerID: &tg.PeerChannel{ChannelID: id}, ID: 1, Message: "updated", EditDate: 102}},
		}})
		mock.ExpectFunc(func(b bin.Encoder) {
			assert.Equal(t, 21, b.(*tg.UpdatesGetChannelDifferenceRequest).Pts)
			saved, err := previousState(ctx, st, sourceID)
			require.NoError(t, err)
			assert.Equal(t, 21, saved.Channels[peerKey(&tg.PeerChannel{ChannelID: id})])
		}).ThenResult(&tg.UpdatesChannelDifferenceEmpty{Pts: 22, Final: true})
	}
	_, err = Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)
	assert.True(t, mock.AllWereMet())
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"channel44:1", "channel55:1"})
	require.NoError(t, err)
	require.Len(t, ids, 2)
	for _, id := range ids {
		body, err := st.GetMessageBodyText(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, "updated", body)
	}
}

func TestSyncReportsEditGapsAndContinues(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	opts := SyncOptions{Chats: []string{"channel44"}, Limit: 1}
	mock := channelDialogs(t, 20)
	mock.Expect().ThenResult(&tg.UpdatesState{Pts: 10, Date: 100})
	expectHistory(t, mock, 0, usernamePage(&tg.PeerChannel{ChannelID: 44}, nil))
	_, err := Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)

	mock = channelDialogs(t, 30)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceTooLong{Pts: 15})
	mock.ExpectFunc(func(b bin.Encoder) {
		assert.Equal(t, 15, b.(*tg.UpdatesGetDifferenceRequest).Pts)
	}).ThenResult(&tg.UpdatesDifferenceEmpty{Date: 110})
	mock.Expect().ThenResult(&tg.UpdatesChannelDifferenceTooLong{
		Final: true, Dialog: &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 44}, Pts: 31},
	})
	summary, err := Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)
	assert.Equal(t, []string{"private chats and groups", "channel44"}, summary.EditGaps)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 15, state.Pts)
	assert.Equal(t, 110, state.Date)
	assert.Equal(t, map[string]int{"channel44": 31}, state.Channels)
}
