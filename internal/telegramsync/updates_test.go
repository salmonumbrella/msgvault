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
	"go.kenn.io/msgvault/internal/store"
)

func userEdit(id, date int, text string) *tg.UpdateEditMessage {
	return &tg.UpdateEditMessage{Message: &tg.Message{
		PeerID: &tg.PeerUser{UserID: 11}, ID: id, Date: 123, Out: false, EditDate: date, Message: text,
	}}
}

func TestSyncAppliesEditToArchivedMessage(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(3, nil), topID: 3}
	original, ok := srv.messages[1].(*tg.Message)
	require.True(t, ok)
	original.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: 1}
	original.Media = &tg.MessageMediaPhoto{Photo: &tg.PhotoEmpty{ID: 100}}
	api := tg.NewClient(srv.invoker(t))
	_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)

	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:2"})
	require.NoError(t, err)
	id := ids["user11:2"]
	readPreserved := func() []any {
		t.Helper()
		values := make([]any, 8)
		args := make([]any, len(values))
		for i := range values {
			args[i] = &values[i]
		}
		require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`SELECT conversation_id, sender_id, is_from_me, sent_at,
			internal_date, reply_to_message_id, has_attachments, attachment_count FROM messages WHERE id = ?`), id).Scan(args...))
		return values
	}
	before := readPreserved()

	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		if req.Pts == 10 {
			assert.Equal(t, 2, req.Qts)
			assert.Equal(t, 100, req.Date)
			return &tg.UpdatesDifferenceSlice{
				OtherUpdates: []tg.UpdateClass{
					userEdit(2, 101, "first"),
					userEdit(2, 102, "revised"),
					userEdit(999, 103, "absent"),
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
	ids, err = st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:2", "user11:999"})
	require.NoError(t, err)
	require.Len(t, ids, 1)
	assert.Equal(t, before, readPreserved())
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
			OtherUpdates: []tg.UpdateClass{userEdit(2, 106, "excluded")},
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
	newest, ok := srv.messages[0].(*tg.Message)
	require.True(t, ok)
	newest.EditDate, newest.Message = 110, "newer history"
	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		if req.Pts == 13 {
			return nil, tgerr.New(420, "FLOOD_WAIT_600")
		}
		require.Equal(t, 10, req.Pts)
		return &tg.UpdatesDifferenceSlice{
			OtherUpdates: []tg.UpdateClass{
				userEdit(1, 101, "first"), userEdit(2, 102, "second"), userEdit(3, 103, "older edit"),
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

func channelDialogs(t *testing.T, pts int, firstTop ...int) *tgmock.Mock {
	t.Helper()
	mock := tgmock.New(t)
	mock.Expect().ThenResult(&tg.UserClassVector{Elems: []tg.UserClass{&tg.User{ID: 42, Self: true, FirstName: "Me"}}})
	dialogs := &tg.MessagesDialogs{}
	for _, id := range []int64{44, 55} {
		peer := &tg.PeerChannel{ChannelID: id}
		top := 1
		if id == 44 && len(firstTop) > 0 {
			top = firstTop[0]
		}
		dialogs.Dialogs = append(dialogs.Dialogs, &tg.Dialog{Peer: peer, TopMessage: top, Pts: pts})
		dialogs.Messages = append(dialogs.Messages, &tg.Message{PeerID: peer, ID: top})
		dialogs.Chats = append(dialogs.Chats, &tg.Channel{
			ID: id, AccessHash: id + 1, Broadcast: id == 44, Megagroup: id == 55, Photo: &tg.ChatPhotoEmpty{},
		})
	}
	mock.Expect().ThenResult(dialogs)
	return mock
}

func seedChannelEdits(t *testing.T, st *store.Store, sourceID int64, opts SyncOptions) *SyncSummary {
	t.Helper()
	mock := channelDialogs(t, 20)
	mock.Expect().ThenResult(&tg.UpdatesState{Pts: 10, Date: 100})
	expectHistory(t, mock, 0, usernamePage(&tg.PeerChannel{ChannelID: 44}, nil))
	summary, err := Sync(t.Context(), tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)
	return summary
}

func TestSyncChannelEdits(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	opts := SyncOptions{Channels: true, Limit: 1}
	summary := seedChannelEdits(t, st, sourceID, opts)
	require.True(t, summary.LimitReached)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"channel44": 20, "channel55": 20}, state.Channels)

	// Neither channel changed. Only the supergroup still needs history.
	mock := channelDialogs(t, 20)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceEmpty{Date: 101})
	expectHistory(t, mock, 0, usernamePage(&tg.PeerChannel{ChannelID: 55}, nil))
	_, err = Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)

	mock = channelDialogs(t, 22, 2)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceEmpty{Date: 102})
	for _, id := range []int64{44, 55} {
		mock.ExpectFunc(func(b bin.Encoder) {
			req, ok := b.(*tg.UpdatesGetChannelDifferenceRequest)
			require.True(t, ok)
			assert.Equal(t, &tg.InputChannel{ChannelID: id, AccessHash: id + 1}, req.Channel)
			assert.IsType(t, &tg.ChannelMessagesFilterEmpty{}, req.Filter)
			assert.Equal(t, 100, req.Limit)
			assert.Equal(t, 20, req.Pts)
		}).ThenResult(&tg.UpdatesChannelDifference{Pts: 21, OtherUpdates: []tg.UpdateClass{
			&tg.UpdateEditChannelMessage{Message: &tg.Message{PeerID: &tg.PeerChannel{ChannelID: id}, ID: 1, Message: "updated", EditDate: 102}},
		}})
		mock.ExpectFunc(func(b bin.Encoder) {
			req, ok := b.(*tg.UpdatesGetChannelDifferenceRequest)
			require.True(t, ok)
			assert.Equal(t, 21, req.Pts)
			saved, err := previousState(ctx, st, sourceID)
			require.NoError(t, err)
			assert.Equal(t, 21, saved.Channels[peerKey(&tg.PeerChannel{ChannelID: id})])
		}).ThenResult(&tg.UpdatesChannelDifferenceEmpty{Pts: 22, Final: true})
	}
	page := usernamePage(&tg.PeerChannel{ChannelID: 44}, nil)
	message, ok := page.Messages[0].(*tg.Message)
	require.True(t, ok)
	message.ID = 2
	expectHistory(t, mock, 1, page)
	summary, err = Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)
	require.True(t, summary.LimitReached)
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

func TestSyncReportsEditGaps(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	opts := SyncOptions{Chats: []string{"channel44"}, Limit: 1}
	seedChannelEdits(t, st, sourceID, opts)

	mock := channelDialogs(t, 30)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceTooLong{Pts: 15})
	mock.ExpectFunc(func(b bin.Encoder) {
		req, ok := b.(*tg.UpdatesGetDifferenceRequest)
		require.True(t, ok)
		assert.Equal(t, 15, req.Pts)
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

func TestSyncEditFlagMatchesHistory(t *testing.T) {
	for _, tc := range []struct {
		name       string
		date       int
		hide, want bool
	}{
		{name: "no edit date"},
		{name: "hidden edit", date: 101, hide: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, sourceID := newSyncStore(t)
			srv := &fakeHistoryServer{messages: makeFakeMessages(1, nil), topID: 1}
			api := tg.NewClient(srv.invoker(t))
			_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
			require.NoError(t, err)
			ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:1"})
			require.NoError(t, err)
			id := ids["user11:1"]
			edit := userEdit(1, tc.date, "updated")
			msg, ok := edit.Message.(*tg.Message)
			require.True(t, ok)
			msg.EditHide = tc.hide
			srv.diff = func(*tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
				return &tg.UpdatesDifference{OtherUpdates: []tg.UpdateClass{edit}, State: tg.UpdatesState{Pts: 11, Date: 102}}, nil
			}
			_, err = Sync(ctx, api, st, sourceID, SyncOptions{})
			require.NoError(t, err)
			var edited bool
			require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT is_edited FROM messages WHERE id = ?"), id).Scan(&edited))
			assert.Equal(t, tc.want, edited)
		})
	}
}

func TestSyncChannelEditErrors(t *testing.T) {
	for _, tc := range []struct {
		name, rpc, wantErr, wantFailure, history string
		code                                     int
		wantPaused                               bool
		wantNoAccess                             []string
		wantChats                                int
	}{
		{name: "pause", rpc: "FLOOD_WAIT_600", code: 420, wantPaused: true},
		{name: "revoked", rpc: "SESSION_REVOKED", code: 401, wantErr: "SESSION_REVOKED"},
		{name: "no access", rpc: "CHANNEL_PRIVATE", code: 400, wantNoAccess: []string{"channel44"}, wantChats: 1, history: "channel55"},
		{name: "failure", rpc: "INTERNAL", code: 500, wantErr: "channel44 edits", wantFailure: "channel44 edits", wantChats: 1, history: "channel44"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, sourceID := newSyncStore(t)
			opts := SyncOptions{Channels: true, Limit: 1}
			seedChannelEdits(t, st, sourceID, opts)
			mock := channelDialogs(t, 21, 2)
			mock.Expect().ThenResult(&tg.UpdatesDifferenceEmpty{Date: 101})
			mock.Expect().ThenRPCErr(tgerr.New(tc.code, tc.rpc))
			if tc.history != "" {
				mock.Expect().ThenResult(&tg.UpdatesChannelDifferenceEmpty{Pts: 21, Final: true})
				id, offset := int64(55), 0
				if tc.history == "channel44" {
					id, offset = 44, 1
				}
				page := usernamePage(&tg.PeerChannel{ChannelID: id}, nil)
				if offset == 1 {
					message, ok := page.Messages[0].(*tg.Message)
					require.True(t, ok)
					message.ID = 2
				}
				expectHistory(t, mock, offset, page)
			}
			summary, err := Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			assert.Equal(t, tc.wantPaused, summary.Paused != nil)
			assert.Equal(t, tc.wantNoAccess, summary.NoAccess)
			if tc.wantFailure == "" {
				assert.Empty(t, summary.Failures)
			} else {
				require.Len(t, summary.Failures, 1)
				assert.Contains(t, summary.Failures[0], tc.wantFailure)
			}
			assert.Equal(t, tc.wantChats, summary.Chats)
			assert.True(t, mock.AllWereMet())
		})
	}
}

func assertSourceDeletion(t *testing.T, st *store.Store, sourceID int64, key string, want bool) {
	t.Helper()
	got, err := st.MessageDeletedFromSourceContext(t.Context(), sourceID, key)
	require.NoError(t, err)
	assert.Equal(t, want, got, key)
}

func TestSyncAccountDeletions(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(3, nil), topID: 3}
	msg, ok := srv.messages[1].(*tg.Message)
	require.True(t, ok)
	msg.Message = "retained"
	msg.Media = &tg.MessageMediaPhoto{Photo: &tg.PhotoEmpty{ID: 100}}
	_, err := Sync(ctx, tg.NewClient(srv.invoker(t)), st, sourceID, SyncOptions{})
	require.NoError(t, err)
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:1", "user11:2", "user11:3"})
	require.NoError(t, err)
	require.Len(t, ids, 3)
	id := ids["user11:2"]
	body, raw, err := st.GetMessageBodyAndRawContext(ctx, id)
	require.NoError(t, err)
	require.NotEmpty(t, body)
	require.NotEmpty(t, raw)

	// A basic group, a channel and another account can all have message 5.
	other, err := st.GetOrCreateSourceContext(ctx, SourceType, "user43")
	require.NoError(t, err)
	seed := func(source int64, peer, kind string) {
		t.Helper()
		conv, err := st.EnsureConversationWithTypeContext(ctx, source, peer, kind, "")
		require.NoError(t, err)
		_, err = st.UpsertMessageContext(ctx, &store.Message{
			SourceID: source, ConversationID: conv, SourceMessageID: peer + ":5", MessageType: "telegram",
		})
		require.NoError(t, err)
	}
	seed(sourceID, "chat7", "group_chat")
	seed(sourceID, "channel44", "group_chat")
	seed(sourceID, "chatX", "group_chat")
	seed(other.ID, "user11", "direct_chat")

	// Cross a batch boundary while resolving dialogs no longer listed by Telegram.
	numbers := make([]int, 300)
	for i := range numbers {
		numbers[i] = 1000 + i
	}
	numbers = append(numbers, 2, 999)

	// Telegram no longer lists the deleted dialogs.
	mock := tgmock.New(t)
	mock.Expect().ThenResult(&tg.UserClassVector{Elems: []tg.UserClass{&tg.User{ID: 42, Self: true}}})
	mock.Expect().ThenResult(&tg.MessagesDialogs{})
	mock.Expect().ThenResult(&tg.UpdatesDifference{
		OtherUpdates: []tg.UpdateClass{
			&tg.UpdateDeleteMessages{Messages: numbers},
			&tg.UpdateDeleteMessages{Messages: []int{5}},
		},
		State: tg.UpdatesState{Pts: 13, Date: 103},
	})
	_, err = Sync(ctx, tg.NewClient(mock), st, sourceID, SyncOptions{})
	require.NoError(t, err)
	assertSourceDeletion(t, st, sourceID, "user11:2", true)
	assertSourceDeletion(t, st, sourceID, "user11:1", false)
	assertSourceDeletion(t, st, sourceID, "user11:3", false)
	assertSourceDeletion(t, st, sourceID, "chat7:5", true)
	assertSourceDeletion(t, st, sourceID, "channel44:5", false)
	assertSourceDeletion(t, st, sourceID, "chatX:5", false)
	assertSourceDeletion(t, st, other.ID, "user11:5", false)
	after, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:1", "user11:2", "user11:3", "user11:999"})
	require.NoError(t, err)
	assert.Equal(t, ids, after)
	gotBody, gotRaw, err := st.GetMessageBodyAndRawContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, body, gotBody)
	assert.Equal(t, raw, gotRaw)
	query := search.Parse("retained")
	query.DeletionScope = search.DeletionScopeDeleted
	hits, _, err := st.SearchMessageIDsFTSContext(ctx, query, 10)
	require.NoError(t, err)
	assert.Equal(t, []int64{id}, hits)
	slots, err := st.MessageMIMEAttachmentsContext(ctx, id)
	require.NoError(t, err)
	require.Len(t, slots, 1)
	assert.Equal(t, "photo", slots[0].SourcePartKey)
}

func TestSyncDeletionDifferenceSlices(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(2, nil), topID: 2}
	api := tg.NewClient(srv.invoker(t))
	_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		switch req.Pts {
		case 10:
			return &tg.UpdatesDifferenceSlice{OtherUpdates: []tg.UpdateClass{&tg.UpdateDeleteMessages{Messages: []int{1}}}, IntermediateState: tg.UpdatesState{Pts: 11, Qts: 2, Date: 101}}, nil
		case 11:
			return &tg.UpdatesDifferenceTooLong{Pts: 12}, nil
		default:
			require.Equal(t, 12, req.Pts)
			return &tg.UpdatesDifference{OtherUpdates: []tg.UpdateClass{&tg.UpdateDeleteMessages{Messages: []int{2}}}, State: tg.UpdatesState{Pts: 13, Qts: 2, Date: 102}}, nil
		}
	}
	summary, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"private chats and groups"}, summary.EditGaps)
	assertSourceDeletion(t, st, sourceID, "user11:1", true)
	assertSourceDeletion(t, st, sourceID, "user11:2", true)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 13, state.Pts)
}

func TestSyncFiltersAccountDeletions(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(1, nil), topID: 1}
	api := tg.NewClient(srv.invoker(t))
	_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		return &tg.UpdatesDifference{
			OtherUpdates: []tg.UpdateClass{&tg.UpdateDeleteMessages{Messages: []int{1}}},
			State:        tg.UpdatesState{Pts: req.Pts + 1, Date: req.Date + 1},
		}, nil
	}
	for i, opts := range []SyncOptions{
		{Chats: []string{"user11"}, ExcludeChats: []string{"user11"}},
		{Chats: []string{"chat7"}},
	} {
		_, err = Sync(ctx, api, st, sourceID, opts)
		require.NoError(t, err)
		assertSourceDeletion(t, st, sourceID, "user11:1", false)
		state, err := previousState(ctx, st, sourceID)
		require.NoError(t, err)
		assert.Equal(t, 11+i, state.Pts)
	}
}

func TestSyncChannelDeletions(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	opts := SyncOptions{Channels: true, Limit: 1}
	seedChannelEdits(t, st, sourceID, opts)
	mock := channelDialogs(t, 20)
	mock.Expect().ThenResult(&tg.UpdatesDifferenceEmpty{Date: 101})
	expectHistory(t, mock, 0, usernamePage(&tg.PeerChannel{ChannelID: 55}, nil))
	_, err := Sync(ctx, tg.NewClient(mock), st, sourceID, opts)
	require.NoError(t, err)
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"channel44:1", "channel55:1"})
	require.NoError(t, err)
	require.Len(t, ids, 2)
	conv, err := st.EnsureConversationWithTypeContext(ctx, sourceID, "user11", "direct_chat", "")
	require.NoError(t, err)
	_, err = st.UpsertMessageContext(ctx, &store.Message{SourceID: sourceID, ConversationID: conv, SourceMessageID: "user11:1", MessageType: "telegram"})
	require.NoError(t, err)

	mock = channelDialogs(t, 21)
	other := &tg.UpdateDeleteChannelMessages{ChannelID: 55, Messages: []int{1}}
	mock.Expect().ThenResult(&tg.UpdatesDifference{
		OtherUpdates: []tg.UpdateClass{other}, State: tg.UpdatesState{Pts: 11, Date: 101},
	})
	mock.Expect().ThenResult(&tg.UpdatesChannelDifference{
		Final: true, Pts: 21, OtherUpdates: []tg.UpdateClass{
			&tg.UpdateDeleteChannelMessages{ChannelID: 44, Messages: []int{1}},
			&tg.UpdateDeleteMessages{Messages: []int{1}},
			other,
		},
	})
	_, err = Sync(ctx, tg.NewClient(mock), st, sourceID, SyncOptions{Chats: []string{"channel44"}})
	require.NoError(t, err)
	assertSourceDeletion(t, st, sourceID, "channel44:1", true)
	assertSourceDeletion(t, st, sourceID, "channel55:1", false)
	assertSourceDeletion(t, st, sourceID, "user11:1", false)
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"channel44": 21, "channel55": 20}, state.Channels)
}

func TestSyncRetriesFailedDeletionAfterEdit(t *testing.T) {
	ctx := t.Context()
	st, sourceID := newSyncStore(t)
	srv := &fakeHistoryServer{messages: makeFakeMessages(1, nil), topID: 1}
	api := tg.NewClient(srv.invoker(t))
	_, err := Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		return &tg.UpdatesDifference{
			OtherUpdates: []tg.UpdateClass{
				userEdit(1, 101, "revised"),
				&tg.UpdateDeleteMessages{Messages: []int{1}},
			},
			State: tg.UpdatesState{Pts: req.Pts + 2, Date: req.Date + 2},
		}, nil
	}

	fail := `CREATE TRIGGER fail_mark BEFORE UPDATE OF deleted_from_source_at ON messages
		BEGIN SELECT RAISE(ABORT, 'forced mark failure'); END`
	drop := "DROP TRIGGER fail_mark"
	if st.IsPostgreSQL() {
		_, err = st.DB().ExecContext(ctx, `CREATE FUNCTION fail_mark() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'forced mark failure'; END $$`)
		require.NoError(t, err)
		fail = `CREATE TRIGGER fail_mark BEFORE UPDATE OF deleted_from_source_at ON messages
			FOR EACH ROW EXECUTE FUNCTION fail_mark()`
		drop += " ON messages"
	}
	_, err = st.DB().ExecContext(ctx, fail)
	require.NoError(t, err)
	_, err = Sync(ctx, api, st, sourceID, SyncOptions{})
	require.ErrorContains(t, err, "forced mark failure")
	state, err := previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 10, state.Pts)
	assert.Equal(t, 100, state.Date)
	assert.Equal(t, 2, state.Qts)
	assertSourceDeletion(t, st, sourceID, "user11:1", false)
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{"user11:1"})
	require.NoError(t, err)
	body, err := st.GetMessageBodyText(ctx, ids["user11:1"])
	require.NoError(t, err)
	assert.Equal(t, "revised", body)

	_, err = st.DB().ExecContext(ctx, drop)
	require.NoError(t, err)
	_, err = Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	state, err = previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 12, state.Pts)
	assertSourceDeletion(t, st, sourceID, "user11:1", true)
	body, err = st.GetMessageBodyText(ctx, ids["user11:1"])
	require.NoError(t, err)
	assert.Equal(t, "revised", body)

	// A duplicate delivery must not rewrite the mark, even within the same second.
	_, err = st.DB().ExecContext(ctx, fail)
	require.NoError(t, err)
	_, err = Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	assertSourceDeletion(t, st, sourceID, "user11:1", true)
	state, err = previousState(ctx, st, sourceID)
	require.NoError(t, err)
	assert.Equal(t, 14, state.Pts)

	_, err = st.DB().ExecContext(ctx, drop)
	require.NoError(t, err)
	srv.diff = func(req *tg.UpdatesGetDifferenceRequest) (bin.Encoder, error) {
		return &tg.UpdatesDifference{OtherUpdates: []tg.UpdateClass{userEdit(1, 110, "edited after deletion")}, State: tg.UpdatesState{Pts: req.Pts + 1, Date: req.Date + 1}}, nil
	}
	_, err = Sync(ctx, api, st, sourceID, SyncOptions{})
	require.NoError(t, err)
	assertSourceDeletion(t, st, sourceID, "user11:1", true)
	body, err = st.GetMessageBodyText(ctx, ids["user11:1"])
	require.NoError(t, err)
	assert.Equal(t, "edited after deletion", body)
}
