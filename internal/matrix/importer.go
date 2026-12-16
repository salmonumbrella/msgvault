package matrix

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/attachmentpolicy"
	msgmime "go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	SourceType           = "matrix"
	rawFormat            = "matrix_json"
	encryptedPlaceholder = store.MatrixEncryptedPlaceholder
	pageSize             = 100
)

var errRelationTargetMissing = errors.New("matrix relation target is not archived yet")
var errRoomRefused = errors.New("matrix room refused")

// isRoomRefusal reports whether a room request failed with M_FORBIDDEN, or
// with M_UNKNOWN on HTTP 403, which some homeservers send for refused rooms.
// A bare 403 or another errcode, such as M_USER_ACCOUNT_SUSPENDED, is not one.
func isRoomRefusal(err error) bool {
	var httpErr mautrix.HTTPError
	return errors.Is(err, mautrix.MForbidden) ||
		errors.As(err, &httpErr) &&
			httpErr.IsStatus(http.StatusForbidden) &&
			httpErr.RespError != nil &&
			httpErr.RespError.ErrCode == mautrix.MUnknown.ErrCode
}

func roomRequestError(err error) error {
	if isRoomRefusal(err) {
		return fmt.Errorf("%w: %w", errRoomRefused, err)
	}
	return err
}

type RoomState struct {
	PendingTitle *string `json:"pending_title,omitzero"`
	Backfilled   bool    `json:"backfilled,omitzero"`
	PrevBatch    string  `json:"prev_batch,omitempty"`
	// SyncedTo is the /sync next_batch through which this room's timeline is
	// archived; it stops the next gap walk.
	SyncedTo string `json:"synced_to,omitempty"`
	// GapFrom and GapTo hold an interrupted gap walk: the next page to read
	// and the next_batch of the run that stopped, archived from the gap onward.
	GapFrom           string   `json:"gap_from,omitempty"`
	GapTo             string   `json:"gap_to,omitempty"`
	DeferredRelations []string `json:"deferred_relations,omitempty"`
}

const mediaDiscoveryVersion = 1

type SyncState struct {
	EditsDiscovered          bool                  `json:"edits_discovered,omitzero"`
	MediaDiscoveryVersion    int                   `json:"media_discovery_version,omitzero"`
	MediaDiscoveryScope      string                `json:"media_discovery_scope,omitempty"`
	MediaDiscoveryAfter      int64                 `json:"media_discovery_after,omitzero"`
	MediaDiscoveryIncomplete bool                  `json:"media_discovery_incomplete,omitzero"`
	NextBatch                string                `json:"next_batch,omitempty"`
	Rooms                    map[string]*RoomState `json:"rooms"`
	Selection                *roomSelection        `json:"selection,omitzero"`
}

type roomSelection struct {
	Rooms        []string `json:"rooms,omitempty"`
	ExcludeRooms []string `json:"exclude_rooms,omitempty"`
}

// newlyIncluded returns the Matrix filter for rooms outside the previous selection.
func newlyIncluded(old, current roomSelection) (roomSelection, bool) {
	if len(current.Rooms) > 0 {
		var rooms []string
		for _, room := range current.Rooms {
			if roomIncluded(room, current.Rooms, current.ExcludeRooms) && !roomIncluded(room, old.Rooms, old.ExcludeRooms) {
				rooms = append(rooms, room)
			}
		}
		return roomSelection{Rooms: rooms}, len(rooms) > 0
	}
	if len(old.Rooms) == 0 {
		var rooms []string
		for _, room := range old.ExcludeRooms {
			if roomIncluded(room, current.Rooms, current.ExcludeRooms) {
				rooms = append(rooms, room)
			}
		}
		return roomSelection{Rooms: rooms}, len(rooms) > 0
	}
	excluded := slices.Clone(current.ExcludeRooms)
	for _, room := range old.Rooms {
		if roomIncluded(room, old.Rooms, old.ExcludeRooms) {
			excluded = append(excluded, room)
		}
	}
	return roomSelection{ExcludeRooms: excluded}, true
}

func newSyncState() *SyncState {
	return &SyncState{Rooms: map[string]*RoomState{}}
}

func loadSyncState(blob string) (*SyncState, error) {
	state := newSyncState()
	if blob != "" {
		if err := json.Unmarshal([]byte(blob), state); err != nil {
			return nil, fmt.Errorf("decode Matrix sync state: %w", err)
		}
		if state.MediaDiscoveryVersion > mediaDiscoveryVersion {
			return nil, fmt.Errorf("unsupported Matrix media discovery version %d", state.MediaDiscoveryVersion)
		}
	}
	if state.Rooms == nil {
		state.Rooms = map[string]*RoomState{}
	}
	return state, nil
}

func (s *SyncState) marshal() (string, error) {
	b, err := json.Marshal(s, json.Deterministic(true))
	return string(b), err
}

func (s *SyncState) adoptMediaScope(scope string) {
	if s.MediaDiscoveryScope != scope {
		s.MediaDiscoveryVersion = 0
		s.MediaDiscoveryScope = scope
		s.MediaDiscoveryAfter, s.MediaDiscoveryIncomplete = 0, false
	}
}

type ImportOptions struct {
	NoMedia        bool
	AttachmentsDir string
	MediaPolicy    attachmentpolicy.Policy
	MediaMutation  func(context.Context, func() error) error
	UserID         string
	Full           bool
	SkipKeyBackup  bool
	Rooms          []string
	ExcludeRooms   []string
	Progress       func(string)
}

type ImportSummary struct {
	AttachmentsDownloaded int64
	AttachmentsPending    int64
	AttachmentsFailed     int64
	Recovered             int64 // Message rows replaced, excluding edits and reactions.
	BackupFailure         error
	RefusedRooms          []string
	PendingEncrypted      int64
	RoomsProcessed        int64
	MessagesProcessed     int64
	MessagesAdded         int64
	MessagesUpdated       int64
	ErrorsCount           int64
	EventsSkipped         int64
	RelationsUnresolved   int64
}

type Importer struct {
	store   *store.Store
	runtime *Runtime
	users   map[id.UserID]int64
	// added holds placeholders this run archived, so recovering one does not count it twice.
	added                  map[int64]bool
	mediaAttempted         map[string]bool
	mediaUnavailable       *bool
	mediaTransientFailures *int
}

func NewImporter(s *store.Store, runtime *Runtime) *Importer {
	return &Importer{store: s, runtime: runtime, users: map[id.UserID]int64{}, added: map[int64]bool{}, mediaAttempted: map[string]bool{}, mediaUnavailable: new(bool), mediaTransientFailures: new(int)}
}

func (imp *Importer) Import(ctx context.Context, opts ImportOptions) (sum *ImportSummary, err error) {
	if opts.UserID == "" {
		return nil, errors.New("matrix user ID required")
	}
	source, err := imp.store.GetSourceByTypeAndIdentifier(ctx, SourceType, opts.UserID)
	if err != nil {
		return nil, err
	}
	imp.runtime.backupState = backupState{key: imp.runtime.key, skipBackup: opts.SkipKeyBackup}
	state := newSyncState()
	if !opts.Full {
		var encoded string
		checkpoint, checkpointErr := imp.store.GetLatestCheckpointedSyncByType(ctx, source.ID, SourceType)
		if checkpointErr == nil && checkpoint.CursorBefore.Valid {
			encoded = checkpoint.CursorBefore.String
		} else if checkpointErr != nil && !errors.Is(checkpointErr, store.ErrSyncRunNotFound) {
			return nil, checkpointErr
		} else {
			prev, prevErr := imp.store.GetLastSuccessfulSyncByType(ctx, source.ID, SourceType)
			if prevErr == nil && prev.CursorAfter.Valid {
				encoded = prev.CursorAfter.String
			} else if prevErr != nil && !errors.Is(prevErr, store.ErrSyncRunNotFound) {
				return nil, prevErr
			}
		}
		if encoded != "" {
			state, err = loadSyncState(encoded)
			if err != nil {
				return nil, err
			}
		}
	}
	syncID, err := imp.store.StartSync(source.ID, SourceType)
	if err != nil {
		return nil, err
	}
	scoped := imp.store.ScopedToSync(source.ID, syncID)
	imp = NewImporter(scoped, imp.runtime)
	sum = &ImportSummary{}
	completed := false
	defer func() {
		if err != nil && !completed {
			_ = scoped.FailSync(syncID, err.Error())
		}
	}()

	selection := roomSelection{Rooms: opts.Rooms, ExcludeRooms: opts.ExcludeRooms}
	var snapshot *mautrix.RespSync
	if state.NextBatch != "" && state.MediaDiscoveryScope != mediaDiscoveryScope(opts) {
		filter, needed := selection, true
		if state.Selection != nil {
			filter, needed = newlyIncluded(*state.Selection, selection)
		}
		if needed {
			snapshot, err = imp.syncRooms(ctx, "", filter)
			if err != nil {
				return sum, err
			}
		}
	}
	resp, err := imp.syncRooms(ctx, state.NextBatch, roomSelection{})
	if err != nil {
		return sum, err
	}
	directRooms, err := imp.directRooms(ctx)
	if err != nil {
		return sum, err
	}
	if err = imp.reclassifyArchivedRooms(ctx, source.ID, directRooms); err != nil {
		return sum, err
	}
	if err = imp.importSyncedRooms(ctx, source.ID, syncID, snapshot, resp, directRooms, state, opts, sum); err != nil {
		return sum, err
	}
	scope := mediaDiscoveryScope(opts)
	if state.MediaDiscoveryScope != scope {
		state.EditsDiscovered = false
	}
	recoveryErr := imp.recoverPlaceholders(ctx, source.ID, state, opts, sum)
	if recoveryErr != nil || sum.BackupFailure != nil {
		sum.ErrorsCount++
	}
	if recoveryErr == nil {
		state.NextBatch = resp.NextBatch
		state.adoptMediaScope(scope)
		state.Selection = &selection
	}
	if err = imp.checkpoint(syncID, state, sum); err != nil {
		return sum, err
	}
	if ctx.Err() != nil {
		return sum, errors.Join(recoveryErr, ctx.Err())
	}
	state.NextBatch = resp.NextBatch
	state.adoptMediaScope(scope)
	state.Selection = &selection
	if state.MediaDiscoveryVersion < mediaDiscoveryVersion {
		complete, discoveryErr := imp.discoverLegacyMedia(ctx, source.ID, state, opts)
		if discoveryErr != nil {
			return sum, discoveryErr
		}
		if complete {
			state.MediaDiscoveryVersion = mediaDiscoveryVersion
			state.MediaDiscoveryScope = scope
		}
		if err = imp.checkpoint(syncID, state, sum); err != nil {
			return sum, err
		}
	}
	if err = imp.retryArchivedMedia(ctx, source.ID, opts, sum); err != nil {
		return sum, err
	}
	sum.AttachmentsPending, sum.AttachmentsFailed, err = scoped.MatrixOutstandingMedia(ctx, source.ID, opts.Rooms, opts.ExcludeRooms)
	if err != nil {
		return sum, fmt.Errorf("count outstanding Matrix media: %w", err)
	}
	if err = scoped.RecomputeConversationStatsContext(ctx, source.ID); err != nil {
		return sum, fmt.Errorf("recompute Matrix conversation stats: %w", err)
	}
	finalState, err := state.marshal()
	if err != nil {
		return sum, err
	}
	if err = scoped.CompleteSyncAndUpdateSourceCursor(syncID, source.ID, finalState); err != nil {
		return sum, err
	}
	completed = true
	return sum, recoveryErr
}

// importSyncedRooms imports the catch-up snapshot, then the ordinary response.
// A room in both is imported once, from the snapshot with the later events
// appended. A limited later response supplies the history boundary, so the walk
// covers the whole gap back to the room's saved cursor.
func (imp *Importer) importSyncedRooms(ctx context.Context, sourceID, syncID int64, snapshot, resp *mautrix.RespSync, directRooms map[id.RoomID]bool, state *SyncState, opts ImportOptions, sum *ImportSummary) error {
	if resp.Rooms.Join == nil {
		resp.Rooms.Join = make(map[id.RoomID]*mautrix.SyncJoinedRoom)
	}
	for roomID, rs := range state.Rooms {
		rid := id.RoomID(roomID)
		if rs != nil && (rs.GapFrom != "" || !rs.Backfilled) && resp.Rooms.Join[rid] == nil {
			resp.Rooms.Join[rid] = &mautrix.SyncJoinedRoom{}
		}
	}
	for _, response := range []*mautrix.RespSync{snapshot, resp} {
		if response == nil {
			continue
		}
		roomIDs := make([]id.RoomID, 0, len(response.Rooms.Join))
		for roomID := range response.Rooms.Join {
			if roomIncluded(roomID.String(), opts.Rooms, opts.ExcludeRooms) {
				roomIDs = append(roomIDs, roomID)
			}
		}
		slices.Sort(roomIDs)
		for _, roomID := range roomIDs {
			room, nextBatch := response.Rooms.Join[roomID], response.NextBatch
			if later := resp.Rooms.Join[roomID]; response == snapshot && later != nil {
				room.State.Events = append(room.State.Events, later.State.Events...)
				room.Timeline.Events = append(room.Timeline.Events, later.Timeline.Events...)
				if later.Timeline.Limited {
					// The incremental sync starts at the old account cursor, so its
					// gap reaches back past the snapshot's boundary.
					room.Timeline.Limited, room.Timeline.PrevBatch = true, later.Timeline.PrevBatch
				}
				nextBatch = resp.NextBatch
				delete(resp.Rooms.Join, roomID)
			}
			if err := imp.importRoom(ctx, sourceID, syncID, roomID, room, nextBatch, directRooms[roomID], state, opts, sum); err != nil {
				if !errors.Is(err, errRoomRefused) {
					return err
				}
				rs := state.Rooms[roomID.String()]
				if rs.GapFrom == "" {
					rs.GapFrom, rs.GapTo = nextBatch, nextBatch
				}
				// A fresh room may have stopped before its timeline was archived.
				if rs.SyncedTo == nextBatch {
					rs.SyncedTo = ""
				}
				if recordErr := imp.store.RecordSyncRunItemContext(ctx, store.SyncRunItem{SyncRunID: syncID, SourceMessageID: roomID.String(), Phase: "fetch", Status: store.SyncRunItemStatusError, ErrorKind: "matrix_room_refused", ErrorMessage: textutil.SanitizeTerminal(err.Error())}); recordErr != nil {
					return recordErr
				}
				sum.ErrorsCount++
				sum.RefusedRooms = append(sum.RefusedRooms, textutil.SanitizeTerminal(err.Error()))
				if err := imp.checkpoint(syncID, state, sum); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (imp *Importer) syncRooms(ctx context.Context, since string, selection roomSelection) (*mautrix.RespSync, error) {
	filter := ""
	if len(selection.Rooms) > 0 || len(selection.ExcludeRooms) > 0 {
		roomFilter := &mautrix.RoomFilter{}
		for _, room := range selection.Rooms {
			roomFilter.Rooms = append(roomFilter.Rooms, id.RoomID(room))
		}
		for _, room := range selection.ExcludeRooms {
			roomFilter.NotRooms = append(roomFilter.NotRooms, id.RoomID(room))
		}
		encoded, err := json.Marshal(mautrix.Filter{Room: roomFilter})
		if err != nil {
			return nil, fmt.Errorf("encode Matrix room filter: %w", err)
		}
		filter = string(encoded)
	}
	// Offline leaves presence set by other clients untouched. Omitting this
	// parameter marks the client online, while unavailable marks it idle.
	resp, err := imp.runtime.Client.SyncRequest(ctx, 0, since, filter, since == "", event.Presence("offline"))
	if err != nil {
		return nil, fmt.Errorf("matrix sync: %w", err)
	}
	return resp, nil
}

func (imp *Importer) reclassifyArchivedRooms(ctx context.Context, sourceID int64, directRooms map[id.RoomID]bool) error {
	rooms, err := imp.store.ListMatrixRoomIDsContext(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("list archived Matrix rooms: %w", err)
	}
	for _, roomID := range rooms {
		roomType := "group_chat"
		if directRooms[id.RoomID(roomID)] {
			roomType = "direct_chat"
		}
		if _, err := imp.store.EnsureConversationWithTypeContext(ctx, sourceID, roomID, roomType, ""); err != nil {
			return fmt.Errorf("reclassify Matrix room %s: %w", roomID, err)
		}
	}
	return nil
}

func roomIncluded(roomID string, include, exclude []string) bool {
	if slices.Contains(exclude, roomID) {
		return false
	}
	return len(include) == 0 || slices.Contains(include, roomID)
}

func (imp *Importer) directRooms(ctx context.Context) (map[id.RoomID]bool, error) {
	var direct event.DirectChatsEventContent
	if err := imp.runtime.Client.GetAccountData(ctx, event.AccountDataDirectChats.Type, &direct); err != nil {
		if errors.Is(err, mautrix.MNotFound) {
			return map[id.RoomID]bool{}, nil
		}
		return nil, fmt.Errorf("load Matrix direct-chat map: %w", err)
	}
	out := map[id.RoomID]bool{}
	for _, rooms := range direct {
		for _, roomID := range rooms {
			out[roomID] = true
		}
	}
	return out, nil
}

func (imp *Importer) importRoom(ctx context.Context, sourceID, syncID int64, roomID id.RoomID, room *mautrix.SyncJoinedRoom, nextBatch string, direct bool, state *SyncState, opts ImportOptions, sum *ImportSummary) error {
	defer imp.runtime.releaseRoom(roomID)
	rs := state.Rooms[roomID.String()]
	hadRoomState := rs != nil && rs.SyncedTo != ""
	gapTo := ""
	newRoom := rs == nil || opts.Full
	if newRoom {
		rs = &RoomState{}
		state.Rooms[roomID.String()] = rs
	} else {
		gapTo = rs.SyncedTo
	}
	roomType := "group_chat"
	if direct {
		roomType = "direct_chat"
	}
	title, titlePresent := roomTitle(room.State.Events)
	if timelineTitle, timelineTitlePresent := roomTitle(room.Timeline.Events); timelineTitlePresent {
		title = timelineTitle
		titlePresent = true
	}
	if titlePresent {
		rs.PendingTitle = &title
	} else if rs.PendingTitle != nil {
		title, titlePresent = *rs.PendingTitle, true
	}
	members, memberNames, err := imp.members(ctx, roomID)
	if err != nil {
		return err
	}
	if newRoom {
		// Save the first boundary before checkpointing any archived events.
		rs.PrevBatch, rs.SyncedTo = room.Timeline.PrevBatch, nextBatch
	}
	// Current membership makes a useful initial fallback title, but an
	// incremental /sync usually omits room state. Do not replace a previously
	// archived room name with the member list on every incremental run.
	if title == "" && !titlePresent && (!hadRoomState || opts.Full) {
		title = textutil.SanitizeTerminal(strings.Join(memberNames, ", "))
	}
	convID, err := imp.store.EnsureConversationWithTypeContext(ctx, sourceID, roomID.String(), roomType, title)
	if err != nil {
		return fmt.Errorf("ensure Matrix room %s: %w", roomID, err)
	}
	if titlePresent && title == "" {
		if err := imp.store.SetConversationTitle(ctx, sourceID, convID, ""); err != nil {
			return fmt.Errorf("clear Matrix room %s title: %w", roomID, err)
		}
	}
	rs.PendingTitle = nil
	if err := imp.store.ReplaceConversationParticipantsContext(ctx, convID, members); err != nil {
		return fmt.Errorf("replace Matrix room members: %w", err)
	}
	if err := imp.store.SetConversationMemberCountContext(ctx, convID, len(members)); err != nil {
		return err
	}
	conversation := attachmentpolicy.Conversation{Type: roomType, ParticipantCount: len(members)}
	deferred, err := decodeDeferredRelations(rs.DeferredRelations)
	if err != nil {
		return fmt.Errorf("decode deferred Matrix relations for room %s: %w", roomID, err)
	}
	deferredIDs := make(map[id.EventID]struct{}, len(deferred))
	for _, evt := range deferred {
		deferredIDs[evt.ID] = struct{}{}
	}
	rememberDeferred := func(evt *event.Event) error {
		if evt == nil || evt.ID == "" {
			return nil
		}
		evt.RoomID = roomID
		if _, exists := deferredIDs[evt.ID]; exists {
			return nil
		}
		raw, marshalErr := json.Marshal(evt, json.Deterministic(true))
		if marshalErr != nil {
			return fmt.Errorf("encode deferred Matrix relation %s: %w", evt.ID, marshalErr)
		}
		deferred = append(deferred, evt)
		deferredIDs[evt.ID] = struct{}{}
		rs.DeferredRelations = append(rs.DeferredRelations, string(raw))
		return nil
	}
	forgetDeferred := func(eventID id.EventID) error {
		if _, exists := deferredIDs[eventID]; !exists {
			return nil
		}
		delete(deferredIDs, eventID)
		kept := deferred[:0]
		for _, candidate := range deferred {
			if candidate.ID != eventID {
				kept = append(kept, candidate)
			}
		}
		deferred = kept
		rs.DeferredRelations = rs.DeferredRelations[:0]
		for _, candidate := range deferred {
			raw, err := json.Marshal(candidate, json.Deterministic(true))
			if err != nil {
				return fmt.Errorf("encode retained Matrix relation %s: %w", candidate.ID, err)
			}
			rs.DeferredRelations = append(rs.DeferredRelations, string(raw))
		}
		return nil
	}
	persist := func(evt *event.Event) error {
		if evt != nil {
			evt.RoomID = roomID
		}
		err := imp.persistEvent(ctx, sourceID, convID, evt, conversation, opts, sum)
		if errors.Is(err, errRelationTargetMissing) {
			return rememberDeferred(evt)
		}
		return err
	}
	ingest := func(evt *event.Event) error {
		if evt != nil && evt.Unsigned.RedactedBecause != nil {
			if err := forgetDeferred(evt.ID); err != nil {
				return err
			}
		}
		if shouldDeferRelation(evt) {
			return rememberDeferred(evt)
		}
		return persist(evt)
	}
	for _, evt := range room.Timeline.Events {
		if err := ingest(evt); err != nil {
			return err
		}
	}
	// Save relations before the first history request. A failed page fetch
	// must not advance past work that needs an older target.
	if err := imp.checkpoint(syncID, state, sum); err != nil {
		return err
	}
	saveProgress := func(string) error { return imp.checkpoint(syncID, state, sum) }
	saveGap := func(end string) error {
		if end != "" {
			rs.GapFrom = end
		}
		return saveProgress(end)
	}
	hadGap := rs.GapFrom != ""
	if hadGap {
		// An earlier run stopped inside this gap. Finish it from the saved page;
		// that run had archived everything after the gap, through GapTo.
		if err := imp.paginate(ctx, roomID, rs.GapFrom, gapTo, ingest, saveGap); err != nil {
			return err
		}
		gapTo, rs.SyncedTo, rs.GapFrom, rs.GapTo = rs.GapTo, rs.GapTo, "", ""
	}
	if gapTo != "" && (hadGap || room.Timeline.Limited) {
		// The previous sync token stops the walk where this room's archive ends.
		start := room.Timeline.PrevBatch
		if start == "" {
			start = nextBatch
		}
		rs.GapFrom, rs.GapTo = start, nextBatch
		if err := saveProgress(""); err != nil {
			return err
		}
		if err := imp.paginate(ctx, roomID, start, gapTo, ingest, saveGap); err != nil {
			return err
		}
	}
	rs.SyncedTo, rs.GapFrom, rs.GapTo = nextBatch, "", ""
	if err := imp.checkpoint(syncID, state, sum); err != nil {
		return err
	}
	if !rs.Backfilled {
		if err := imp.paginate(ctx, roomID, rs.PrevBatch, "", ingest, func(end string) error {
			rs.PrevBatch = end
			return saveProgress(end)
		}); err != nil {
			return err
		}
	}
	// /messages walks from new to old, so a relation may arrive before its
	// target. Replay all relations after the history is present, oldest first,
	// so neither an original body nor an older edit can overwrite the latest.
	slices.SortFunc(deferred, compareRelations)
	for _, evt := range deferred {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := imp.persistEvent(ctx, sourceID, convID, evt, conversation, opts, sum); err != nil {
			if errors.Is(err, errRelationTargetMissing) {
				sum.RelationsUnresolved++
				continue
			}
			return err
		}
	}
	if err := imp.resolvePendingReplies(ctx, sourceID, convID, sum); err != nil {
		return err
	}
	rs.Backfilled = true
	rs.DeferredRelations = nil
	sum.RoomsProcessed++
	if opts.Progress != nil {
		opts.Progress(fmt.Sprintf("%s: %d members", roomID, len(members)))
	}
	return imp.checkpoint(syncID, state, sum)
}

func compareRelations(a, b *event.Event) int {
	if priority := cmp.Compare(relationReplayPriority(a), relationReplayPriority(b)); priority != 0 {
		return priority
	}
	if a.Timestamp != b.Timestamp {
		return cmp.Compare(a.Timestamp, b.Timestamp)
	}
	return strings.Compare(a.ID.String(), b.ID.String())
}

func relationReplayPriority(evt *event.Event) int {
	if evt != nil && evt.Type == event.EventRedaction {
		return 1
	}
	return 0
}

func (imp *Importer) resolvePendingReplies(ctx context.Context, sourceID, convID int64, sum *ImportSummary) error {
	var afterID int64
	for {
		replies, err := imp.store.ListUnresolvedMessageRepliesAfterContext(ctx, sourceID, SourceType, afterID, pageSize, convID)
		if err != nil || len(replies) == 0 {
			return err
		}
		for _, reply := range replies {
			afterID = reply.MessageID
			var metadata struct {
				Target id.EventID `json:"referenced_message_id"`
			}
			if err := json.Unmarshal([]byte(reply.Metadata), &metadata); err != nil {
				return err
			}
			if metadata.Target == "" {
				continue
			}
			err = imp.resolveDeferredReply(ctx, sourceID, convID, &event.Event{ID: id.EventID(reply.SourceMessageID)}, metadata.Target)
			if errors.Is(err, errRelationTargetMissing) {
				sum.RelationsUnresolved++
			} else if err != nil {
				return err
			}
		}
	}
}

func (imp *Importer) resolveDeferredReply(ctx context.Context, sourceID, convID int64, evt *event.Event, target id.EventID) error {
	found, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{evt.ID.String(), target.String()})
	if err != nil {
		return err
	}
	messageID, targetID := found[evt.ID.String()], found[target.String()]
	if messageID == 0 || targetID == 0 {
		return errRelationTargetMissing
	}
	targetMessage, err := imp.store.GetMessageRelationTarget(ctx, targetID)
	if err != nil {
		return err
	}
	if targetMessage.ConversationID != convID {
		return nil
	}
	return imp.store.SetMessageReplyContext(ctx, messageID, targetID)
}

// paginate walks room history backward from `from`, stopping at `to` when set.
func (imp *Importer) paginate(ctx context.Context, roomID id.RoomID, from, to string, ingest func(*event.Event) error, saved func(end string) error) error {
	for from != "" {
		page, err := imp.runtime.Client.Messages(ctx, roomID, from, to, mautrix.DirectionBackward, nil, pageSize)
		if err != nil {
			return fmt.Errorf("read Matrix room %s history: %w", roomID, roomRequestError(err))
		}
		for _, evt := range slices.Backward(page.Chunk) {
			if err := ingest(evt); err != nil {
				return err
			}
		}
		// An empty page with an end token can still precede older history.
		if page.End == "" || page.End == from {
			return saved("")
		}
		from = page.End
		if err := saved(from); err != nil {
			return err
		}
	}
	return nil
}

// parseContent parses evt's content once and reports whether it is usable.
// Unsupported or malformed payloads are skipped so one bad event cannot stop
// every later sync.
func parseContent(evt *event.Event) bool {
	if evt.Content.Parsed != nil {
		return true
	}
	if evt.Content.ParseRaw(evt.Type) != nil {
		// ParseRaw leaves a partial value behind on failure.
		evt.Content.Parsed = nil
		return false
	}
	return true
}

func shouldDeferRelation(evt *event.Event) bool {
	if evt == nil {
		return false
	}
	switch evt.Type {
	case event.EventReaction, event.EventRedaction:
		return true
	case event.EventMessage, event.EventSticker:
		if !parseContent(evt) {
			return false
		}
		return evt.Content.AsMessage().RelatesTo.GetReplaceID() != ""
	default:
		return false
	}
}

func decodeDeferredRelations(rawEvents []string) ([]*event.Event, error) {
	events := make([]*event.Event, 0, len(rawEvents))
	for _, raw := range rawEvents {
		evt, err := decodeArchivedEvent([]byte(raw))
		if err != nil {
			return nil, err
		}
		events = append(events, evt)
	}
	return events, nil
}

func (imp *Importer) checkpoint(syncID int64, state *SyncState, sum *ImportSummary) error {
	blob, err := state.marshal()
	if err != nil {
		return err
	}
	return imp.store.UpdateSyncCheckpoint(syncID, &store.Checkpoint{
		PageToken: blob, MessagesProcessed: sum.MessagesProcessed, MessagesAdded: sum.MessagesAdded,
		MessagesUpdated: sum.MessagesUpdated, ErrorsCount: sum.ErrorsCount,
	})
}

func roomTitle(events []*event.Event) (string, bool) {
	for _, evt := range slices.Backward(events) {
		if evt.Type == event.StateRoomName {
			if evt.Content.Parsed == nil {
				_ = evt.Content.ParseRaw(evt.Type)
			}
			// Room names are set by any member with permission and are shown in
			// single-line TUI rows, so strip terminal control sequences here.
			return strings.TrimSpace(textutil.SanitizeTerminal(evt.Content.AsRoomName().Name)), true
		}
	}
	return "", false
}

func (imp *Importer) members(ctx context.Context, roomID id.RoomID) ([]store.ConversationParticipantRef, []string, error) {
	resp, err := imp.runtime.Client.JoinedMembers(ctx, roomID)
	if err != nil {
		return nil, nil, fmt.Errorf("list Matrix room %s members: %w", roomID, roomRequestError(err))
	}
	refs := make([]store.ConversationParticipantRef, 0, len(resp.Joined))
	names := make([]string, 0, len(resp.Joined))
	for userID, member := range resp.Joined {
		pid, err := imp.participant(ctx, userID, member.DisplayName)
		if err != nil {
			return nil, nil, err
		}
		refs = append(refs, store.ConversationParticipantRef{ParticipantID: pid, Role: "member"})
		if userID != imp.runtime.Client.UserID {
			name := strings.TrimSpace(member.DisplayName)
			if name == "" {
				name = userID.String()
			}
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return refs, names, nil
}

func (imp *Importer) participant(ctx context.Context, userID id.UserID, displayName string) (int64, error) {
	if pid := imp.users[userID]; pid != 0 {
		return pid, nil
	}
	pid, err := imp.store.EnsureParticipantByIdentifierContext(ctx, SourceType, userID.String(), displayName)
	if err != nil {
		return 0, fmt.Errorf("ensure Matrix participant %s: %w", userID, err)
	}
	imp.users[userID] = pid
	return pid, nil
}

func (imp *Importer) persistEvent(ctx context.Context, sourceID, convID int64, evt *event.Event, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	if evt == nil || evt.ID == "" {
		return nil
	}
	if evt.Unsigned.RedactedBecause != nil {
		target := evt.ID
		if evt.Type == event.EventRedaction {
			// Redacting a redaction does not undo it; apply the original target.
			redaction := *evt
			redaction.Unsigned.RedactedBecause = nil
			if redaction.Content.Parsed == nil {
				_ = redaction.Content.ParseRaw(redaction.Type)
			}
			target = redaction.Redacts
			if target == "" {
				target = redaction.Content.AsRedaction().Redacts
			}
			if target == "" {
				return nil
			}
		}
		_, err := imp.redact(ctx, sourceID, convID, evt.RoomID, target, conversation, opts, sum)
		return err
	}
	if !parseContent(evt) {
		sum.EventsSkipped++
		return nil
	}
	raw, err := json.Marshal(evt, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encode Matrix event %s: %w", evt.ID, err)
	}
	if evt.Type == event.EventEncrypted {
		return imp.persistMessage(ctx, sourceID, convID, evt, raw, encryptedPlaceholder, nil, conversation, opts, sum)
	}
	return imp.persistPlainEvent(ctx, sourceID, convID, evt, raw, conversation, opts, sum)
}

func (imp *Importer) persistPlainEvent(ctx context.Context, sourceID, convID int64, evt *event.Event, raw []byte, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	switch evt.Type {
	case event.EventMessage, event.EventSticker:
		content := mediaContent(evt)
		if target := content.RelatesTo.GetReplaceID(); target != "" {
			if content.NewContent == nil {
				return nil
			}
			return imp.persistEdit(ctx, sourceID, convID, evt, target, content.NewContent, conversation, opts, sum)
		}
		return imp.persistMessage(ctx, sourceID, convID, evt, raw, messageBody(evt.Content.AsMessage()), content, conversation, opts, sum)
	case event.EventRedaction:
		target := evt.Redacts
		if target == "" {
			target = evt.Content.AsRedaction().Redacts
		}
		if target == "" {
			return nil
		}
		handled, err := imp.redact(ctx, sourceID, convID, evt.RoomID, target, conversation, opts, sum)
		if err == nil && !handled {
			return errRelationTargetMissing
		}
		return err
	case event.EventReaction:
		return imp.persistReaction(ctx, sourceID, convID, evt)
	}
	return nil
}

// redact applies a Matrix redaction to whatever archived item the event ID
// names in this room, and reports whether it found one.
func (imp *Importer) redact(ctx context.Context, sourceID, convID int64, roomID id.RoomID, target id.EventID, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) (bool, error) {
	deleted, err := imp.store.DeleteReactionBySourceID(ctx, sourceID, convID, target.String())
	if err != nil {
		return deleted, err
	}
	if !deleted {
		if deleted, err = imp.store.DeleteMatrixPendingEdit(ctx, convID, target.String()); err != nil {
			return false, err
		}
	}
	found, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{target.String()})
	if err != nil {
		return false, err
	}
	if messageID := found[target.String()]; messageID != 0 {
		message, err := imp.store.GetMessageRelationTarget(ctx, messageID)
		if err != nil || message.ConversationID != convID {
			return true, err
		}
		state, err := imp.editState(ctx, messageID)
		if err != nil {
			return true, err
		}
		if len(state.Pending) > 0 {
			state.Pending = nil
			if err := imp.saveEditState(ctx, messageID, state); err != nil {
				return true, err
			}
		}
		if err := imp.store.MarkMessageDeletedContext(ctx, sourceID, target.String()); err != nil {
			return true, err
		}
		pending, _, err := imp.store.MatrixEncryptedEventPending(ctx, messageID, target.String())
		if err != nil {
			return true, err
		}
		if pending {
			edit, err := imp.archivedEvent(ctx, messageID)
			if err != nil {
				return true, err
			}
			if err := imp.removeEncryptedEdit(ctx, sourceID, convID, edit.Content.AsEncrypted().RelatesTo.GetReplaceID(), edit); err != nil {
				return true, err
			}
		}
		deleted = true
	}
	messageID, err := imp.store.MessageIDByMetadataValue(ctx, convID, editEventKey, target.String())
	if err != nil || messageID == 0 {
		return deleted, err
	}
	return true, imp.restoreAfterEditRedaction(ctx, sourceID, roomID, messageID, target, conversation, opts, sum)
}

func messageBody(content *event.MessageEventContent) string {
	if content == nil {
		return ""
	}
	if content.RelatesTo.GetReplyTo() != "" {
		// A reply's quoted fallback belongs to the message it quotes.
		withoutFallback := *content
		withoutFallback.RemoveReplyFallback()
		withoutFallback.Body = event.TrimReplyFallbackText(withoutFallback.Body)
		content = &withoutFallback
	}
	if content.MsgType.IsText() {
		if content.Format == event.FormatHTML && content.FormattedBody != "" {
			return textutil.SanitizeTerminalMultiline(msgmime.StripHTML(content.FormattedBody))
		}
		return textutil.SanitizeTerminalMultiline(content.Body)
	}
	var label string
	switch content.MsgType {
	case event.MsgImage:
		label = "[image]"
	case event.MsgVideo:
		label = "[video]"
	case event.MsgAudio:
		label = "[audio]"
	case event.MsgFile:
		label = "[file: " + content.GetFileName() + "]"
	default:
		return textutil.SanitizeTerminalMultiline(content.Body)
	}
	if caption := content.GetCaption(); caption != "" {
		label += " " + caption
	}
	return textutil.SanitizeTerminalMultiline(label)
}

func (imp *Importer) persistMessage(ctx context.Context, sourceID, convID int64, evt *event.Event, raw []byte, body string, content *event.MessageEventContent, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	var replyToMessageID int64
	replyTargetMissing := false
	if content != nil && content.RelatesTo != nil {
		if reply := content.RelatesTo.GetReplyTo(); reply != "" {
			found, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{reply.String()})
			if err != nil {
				return err
			}
			replyToMessageID = found[reply.String()]
			if replyToMessageID == 0 {
				replyTargetMissing = true
			} else {
				target, err := imp.store.GetMessageRelationTarget(ctx, replyToMessageID)
				if err != nil {
					return err
				}
				if target.ConversationID != convID {
					replyToMessageID = 0
				}
			}
		}
	}
	existing, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{evt.ID.String()})
	if err != nil {
		return err
	}
	if existingID := existing[evt.ID.String()]; existingID != 0 && !evt.Mautrix.WasEncrypted {
		// Matrix events never change, so only a reply link or the media an
		// interrupted run did not record may still be missing.
		if content != nil && content.MsgType.IsMedia() {
			if err := imp.recordMissingMedia(ctx, existingID, conversation, opts, sum); err != nil {
				return err
			}
		}
		if replyToMessageID != 0 {
			return imp.store.SetMessageReplyContext(ctx, existingID, replyToMessageID)
		}
		if replyTargetMissing {
			return imp.rememberPendingReply(ctx, existingID, content.RelatesTo.GetReplyTo())
		}
		return nil
	}
	senderID, err := imp.participant(ctx, evt.Sender, "")
	if err != nil {
		return err
	}
	when := time.UnixMilli(evt.Timestamp).UTC()
	msg := &store.Message{
		ConversationID: convID, SourceID: sourceID, SourceMessageID: evt.ID.String(), MessageType: SourceType,
		SentAt: sql.NullTime{Time: when, Valid: evt.Timestamp > 0}, ReceivedAt: sql.NullTime{Time: when, Valid: evt.Timestamp > 0},
		SenderID: sql.NullInt64{Int64: senderID, Valid: senderID != 0}, IsFromMe: evt.Sender == imp.runtime.Client.UserID,
		Snippet: sql.NullString{String: snippet(body), Valid: body != ""}, SizeEstimate: int64(len(body)),
	}
	existingID := existing[evt.ID.String()]
	messageID, err := imp.writeMessage(ctx, &store.MessagePersistData{
		Message: msg, BodyText: sql.NullString{String: body, Valid: body != ""}, RawMIME: raw, RawFormat: rawFormat,
		FTS: &store.FTSDoc{Body: body}, PreserveLabels: true,
	}, evt, existingID)
	if err != nil {
		return fmt.Errorf("persist Matrix event %s: %w", evt.ID, err)
	}
	if evt.Type == event.EventEncrypted && existingID == 0 {
		imp.added[messageID] = true
	}
	// The message is written first; an interrupted run records its media when the event is read again.
	if content != nil && content.MsgType.IsMedia() {
		if err := imp.persistMedia(ctx, messageID, content, evt.Type, conversation, opts, sum); err != nil {
			return fmt.Errorf("persist Matrix media %s: %w", evt.ID, err)
		}
	}
	if replyToMessageID != 0 {
		if err := imp.store.SetMessageReplyContext(ctx, messageID, replyToMessageID); err != nil {
			return err
		}
	} else if replyTargetMissing {
		if err := imp.rememberPendingReply(ctx, messageID, content.RelatesTo.GetReplyTo()); err != nil {
			return err
		}
	}
	if !evt.Mautrix.WasEncrypted || !imp.added[existingID] {
		sum.MessagesProcessed++
	}
	if evt.Mautrix.WasEncrypted {
		sum.Recovered++
		if existingID != 0 {
			sum.MessagesUpdated++
		}
	} else {
		sum.MessagesAdded++
	}
	return nil
}

func (imp *Importer) writeMessage(ctx context.Context, data *store.MessagePersistData, evt *event.Event, existingID int64) (int64, error) {
	var matrix store.MatrixPersist
	if evt.Mautrix.WasEncrypted {
		// Decrypted content only ever replaces its own placeholder.
		if existingID == 0 {
			return 0, store.ErrMatrixPlaceholderGone
		}
		matrix.Placeholder = existingID
	} else if evt.Type == event.EventEncrypted {
		content := evt.Content.AsEncrypted()
		matrix.SessionID = content.SessionID.String()
		if content.RelatesTo.GetReplaceID() != "" {
			// Persist the retry with the placeholder, even if the room's next
			// checkpoint fails or SQLite reuses an old message ID.
			data.Metadata = &sql.NullString{String: `{"matrix_edit_target":""}`, Valid: true}
		}
	}
	return imp.store.PersistMatrixMessageContext(ctx, data, matrix)
}

func (imp *Importer) rememberPendingReply(ctx context.Context, messageID int64, target id.EventID) error {
	metadata, err := imp.mergedMetadata(ctx, messageID, map[string]any{"referenced_message_id": target.String()})
	if err != nil {
		return err
	}
	return imp.store.SetMessageMetadataContext(ctx, messageID, sql.NullString{String: string(metadata), Valid: true})
}

// editEventKey names the message metadata field holding the applied edit, so
// a later redaction of that edit can find its message.
const editEventKey = "matrix_edit_event_id"

const editTSKey = "matrix_edit_ts"

// Bound both the queue of decoded edits and the references to encrypted edits.
const maxPendingEdits = 32

type appliedEdit struct {
	EventID string `json:"matrix_edit_event_id"`
	TS      int64  `json:"matrix_edit_ts"`
}

func (e appliedEdit) olderThan(evt *event.Event) bool {
	return e.before(evt.ID.String(), evt.Timestamp)
}

func (e appliedEdit) before(eventID string, ts int64) bool {
	return e.EventID == "" || e.TS < ts || (e.TS == ts && e.EventID < eventID)
}

// Only the applied edit selects text and media. Keep the encrypted event IDs
// separately so redacting one doesn't hide another outstanding edit.
type editState struct {
	appliedEdit

	Pending  map[string]int64 `json:"matrix_pending_edits"`
	Overflow bool             `json:"matrix_pending_edits_truncated"`
	Conflict string           `json:"matrix_replay_conflict"`
	Target   *string          `json:"matrix_edit_target"`
	stored   sql.NullString
}

func (s *editState) oldestPending() appliedEdit {
	var oldest appliedEdit
	for key, ts := range s.Pending {
		candidate := appliedEdit{EventID: key, TS: ts}
		if oldest.EventID == "" || candidate.before(oldest.EventID, oldest.TS) {
			oldest = candidate
		}
	}
	return oldest
}

// Keep every tracked edit newer than every omitted one, even after
// redactions free slots. Then pruning by timestamp cannot hide a survivor.
func (s *editState) remember(evt *event.Event) bool {
	key := evt.ID.String()
	if _, exists := s.Pending[key]; exists || s.EventID == key || !s.olderThan(evt) {
		return false
	}
	if s.Pending == nil {
		s.Pending = make(map[string]int64)
	}
	if len(s.Pending) == maxPendingEdits || s.Overflow {
		oldest := s.oldestPending()
		changed := !s.Overflow
		s.Overflow = true
		if !oldest.olderThan(evt) {
			return changed
		}
		if len(s.Pending) == maxPendingEdits {
			delete(s.Pending, oldest.EventID)
		}
	}
	s.Pending[key] = evt.Timestamp
	return true
}

func (s *editState) pendingMetadata() map[string]any {
	values := map[string]any{"matrix_pending_edits": nil, "matrix_pending_edit_note": nil, "matrix_pending_edits_truncated": nil}
	if len(s.Pending) > 0 {
		values["matrix_pending_edits"] = s.Pending
		values["matrix_pending_edit_note"] = "An encrypted edit is pending. Any archived text may predate it."
		if s.Overflow {
			values["matrix_pending_edits_truncated"] = true
		}
	}
	return values
}

type pendingEdit struct {
	messageID int64
	event     *event.Event
	state     editState
}

// On replay trust only the stored placeholder, including its room and sender.
func (imp *Importer) archivedReplacement(ctx context.Context, sourceID, convID int64, eventID id.EventID) (*pendingEdit, error) {
	placeholder, edit, err := imp.editTarget(ctx, sourceID, convID, eventID)
	if err != nil || edit == nil || edit.Type != event.EventEncrypted || edit.Sender == "" {
		return nil, err
	}
	return imp.pendingReplacement(ctx, placeholder, edit)
}

func (imp *Importer) pendingReplacement(ctx context.Context, placeholder int64, edit *event.Event) (*pendingEdit, error) {
	pending, deleted, err := imp.store.MatrixEncryptedEventPending(ctx, placeholder, edit.ID.String())
	if err != nil || !pending || deleted {
		return nil, err
	}
	state, err := imp.editState(ctx, placeholder)
	if err != nil || state.Conflict != "" {
		return nil, err
	}
	return &pendingEdit{placeholder, edit, state}, nil
}

func (imp *Importer) removeEncryptedEdit(ctx context.Context, sourceID, convID int64, target id.EventID, edit *event.Event) error {
	if target == "" {
		return nil
	}
	messageID, original, err := imp.editTarget(ctx, sourceID, convID, target)
	if err != nil || original == nil {
		return err
	}
	return imp.forgetEncryptedEdit(ctx, convID, messageID, original, edit)
}

func (imp *Importer) forgetEncryptedEdit(ctx context.Context, convID, messageID int64, original, edit *event.Event) error {
	state, err := imp.editState(ctx, messageID)
	if _, exists := state.Pending[edit.ID.String()]; err != nil || !exists {
		return err
	}
	delete(state.Pending, edit.ID.String())
	if len(state.Pending) == 0 && state.Overflow {
		state.Overflow = false
		err := imp.visitPendingEdits(ctx, convID, false, original.ID, func(candidate *pendingEdit) error {
			if candidate.event.ID != edit.ID && validReplacementTarget(original, candidate.event) {
				state.remember(candidate.event)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return imp.saveEditState(ctx, messageID, state)
}

func (imp *Importer) saveEditState(ctx context.Context, messageID int64, state editState) error {
	metadata, err := mergeMetadata(state.stored, state.pendingMetadata())
	if err != nil {
		return err
	}
	edited := state.EventID != "" || len(state.Pending) > 0
	return imp.store.SetMessageEditMetadataContext(ctx, messageID, sql.NullString{String: string(metadata), Valid: true}, edited)
}

func (imp *Importer) persistEdit(ctx context.Context, sourceID, convID int64, evt *event.Event, target id.EventID, content *event.MessageEventContent, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	messageID, original, err := imp.editTarget(ctx, sourceID, convID, target)
	if err != nil {
		return err
	}
	if messageID == 0 {
		return errRelationTargetMissing
	}
	if original == nil {
		return nil
	}
	allowed := editAllowed(original, evt)
	if evt.Mautrix.WasEncrypted && (!allowed || original.Type == event.EventEncrypted) {
		// Queued and rejected edits are no longer encrypted. An applied
		// edit instead clears its warning atomically with the new text.
		if err := imp.forgetEncryptedEdit(ctx, convID, messageID, original, evt); err != nil {
			return err
		}
	}
	if !allowed {
		return nil
	}
	if original.Type == event.EventEncrypted {
		return imp.queueEdit(ctx, messageID, evt)
	}
	current, err := imp.editState(ctx, messageID)
	if err != nil || !current.olderThan(evt) {
		return err
	}
	current.appliedEdit = appliedEdit{EventID: evt.ID.String(), TS: evt.Timestamp}
	return imp.applyEdit(ctx, messageID, editedBody(original, evt.Content.AsMessage().NewContent), content, original.Type, current, conversation, opts, sum)
}

func (imp *Importer) queueEdit(ctx context.Context, messageID int64, evt *event.Event) error {
	raw, err := json.Marshal(evt, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encode Matrix edit %s: %w", evt.ID, err)
	}
	if err := imp.store.QueueMatrixPendingEdit(ctx, messageID, evt.ID.String(), evt.Timestamp, raw, maxPendingEdits); err != nil {
		return err
	}
	return errRelationTargetMissing
}

func (imp *Importer) editTarget(ctx context.Context, sourceID, convID int64, target id.EventID) (int64, *event.Event, error) {
	return imp.lookupEditTarget(ctx, sourceID, convID, target, false)
}

func (imp *Importer) lookupEditTarget(ctx context.Context, sourceID, convID int64, target id.EventID, includeDeleted bool) (int64, *event.Event, error) {
	found, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{target.String()})
	if err != nil {
		return 0, nil, err
	}
	messageID := found[target.String()]
	if messageID == 0 {
		return 0, nil, nil
	}
	targetMessage, err := imp.store.GetMessageRelationTarget(ctx, messageID)
	if err != nil {
		return 0, nil, err
	}
	if targetMessage.ConversationID != convID || targetMessage.Deleted && !includeDeleted {
		return messageID, nil, nil
	}
	original, err := imp.archivedEvent(ctx, messageID)
	if err != nil {
		return 0, nil, err
	}
	return messageID, original, nil
}

// editAllowed reports whether persistEdit would apply or queue edit. An
// encrypted target can only be checked for sender until it is recovered.
func editAllowed(original, edit *event.Event) bool {
	if original == nil || original.Type == event.EventEncrypted {
		return original != nil && original.Sender == edit.Sender
	}
	return validReplacement(original, edit)
}

// validReplacement applies Matrix's replacement rules: same sender and event
// type, no state events, no edit of an edit.
func validReplacement(original, edit *event.Event) bool {
	return original.Type == edit.Type && validReplacementTarget(original, edit)
}

// Before decryption we can check the outer sender and relation, but the
// replacement's message type and new content are still unknown.
func validReplacementTarget(original, edit *event.Event) bool {
	if original.Sender != edit.Sender || original.StateKey != nil || edit.StateKey != nil {
		return false
	}
	if original.Type == event.EventEncrypted {
		return original.Content.AsEncrypted().RelatesTo.GetReplaceID() == ""
	}
	return (original.Type == event.EventMessage || original.Type == event.EventSticker) && original.Content.AsMessage().RelatesTo.GetReplaceID() == ""
}

// editedBody renders an edit's new content with the original's relation,
// which Matrix keeps for replacements, so a reply's quoted fallback stays out.
func editedBody(original *event.Event, content *event.MessageEventContent) string {
	withRelation := *content
	withRelation.RelatesTo = original.Content.AsMessage().RelatesTo
	return messageBody(&withRelation)
}

func decodeArchivedEvent(raw []byte) (*event.Event, error) {
	var evt event.Event
	if err := json.Unmarshal(raw, &evt); err != nil {
		return nil, err
	}
	return &evt, nil
}

var errReadArchivedEvent = errors.New("read archived Matrix event")

func (imp *Importer) archivedEvent(ctx context.Context, messageID int64) (*event.Event, error) {
	raw, err := imp.store.GetMessageRawContext(ctx, messageID)
	if err != nil {
		return nil, fmt.Errorf("%w %d: %w", errReadArchivedEvent, messageID, err)
	}
	original, err := decodeArchivedEvent(raw)
	if err != nil {
		return nil, fmt.Errorf("decode archived Matrix event %d: %w", messageID, err)
	}
	if original.Content.Parsed == nil {
		if err := original.Content.ParseRaw(original.Type); err != nil && !errors.Is(err, event.ErrUnsupportedContentType) {
			return nil, fmt.Errorf("parse archived Matrix event %s: %w", original.ID, err)
		}
	}
	return original, nil
}

func (imp *Importer) editState(ctx context.Context, messageID int64) (editState, error) {
	var edit editState
	metadata, err := imp.store.GetMessageMetadataContext(ctx, messageID)
	if err != nil || !metadata.Valid {
		return edit, err
	}
	edit.stored = metadata
	if err := json.Unmarshal([]byte(metadata.String), &edit); err != nil {
		return edit, fmt.Errorf("decode Matrix edit metadata for message %d: %w", messageID, err)
	}
	return edit, nil
}

func (imp *Importer) applyEdit(ctx context.Context, messageID int64, body string, content *event.MessageEventContent, eventType event.Type, edit editState, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	var selected any = content
	if !content.MsgType.IsMedia() {
		selected = map[string]any{"msgtype": content.MsgType}
	}
	for key, ts := range edit.Pending {
		if !edit.before(key, ts) {
			delete(edit.Pending, key)
		}
	}
	values := edit.pendingMetadata()
	values[editEventKey], values[editTSKey] = edit.EventID, edit.TS
	values["matrix_media_content"], values["matrix_media_content_version"] = selected, 1
	metadata, err := mergeMetadata(edit.stored, values)
	if err != nil {
		return err
	}
	return imp.selectMediaVersion(ctx, messageID, body, content, eventType, metadata, true, conversation, opts, sum)
}

// replayPendingEdits applies the edits queued while a recovered message was encrypted.
func (imp *Importer) replayPendingEdits(ctx context.Context, sourceID, convID, messageID int64, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	edits, err := imp.store.MatrixPendingEdits(ctx, messageID)
	if err != nil {
		return err
	}
	for _, raw := range edits {
		evt, err := decodeArchivedEvent(raw)
		if err != nil {
			return fmt.Errorf("decode pending Matrix edit for message %d: %w", messageID, err)
		}
		if err := imp.persistEvent(ctx, sourceID, convID, evt, conversation, opts, sum); err != nil {
			return err
		}
	}
	return nil
}

// restoreAfterEditRedaction asks the homeserver for the original's surviving
// edits and shows the newest one, or the original text when none is left.
func (imp *Importer) restoreAfterEditRedaction(ctx context.Context, sourceID int64, roomID id.RoomID, messageID int64, redacted id.EventID, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) error {
	original, err := imp.archivedEvent(ctx, messageID)
	if err != nil {
		return err
	}
	state, err := imp.editState(ctx, messageID)
	if err != nil {
		return err
	}
	target, err := imp.store.GetMessageRelationTarget(ctx, messageID)
	if err != nil || target.Deleted {
		return err
	}
	// An unavailable edit older than the redacted one may now supersede
	// the best readable version. Compare it to the surviving edits below.
	state.appliedEdit = appliedEdit{}
	var newest *event.Event
	var newestContent *event.MessageEventContent
	from := ""
	for {
		page, err := imp.runtime.Client.GetRelations(ctx, roomID, original.ID, &mautrix.ReqGetRelations{RelationType: event.RelReplace, From: from})
		if err != nil {
			return fmt.Errorf("list Matrix room %s edits of %s: %w", roomID, original.ID, roomRequestError(err))
		}
		type candidate struct {
			event      *event.Event
			content    *event.MessageEventContent
			claim      *megolmIndex
			ciphertext rollbackCiphertext
		}
		var prepared []candidate
		candidates := make(map[rollbackCiphertext]*event.Event)
		for _, edit := range page.Chunk {
			var claim *megolmIndex
			var ciphertext rollbackCiphertext
			if edit == nil || edit.ID == "" || edit.ID == redacted {
				continue
			}
			if edit.Unsigned.RedactedBecause != nil {
				delete(state.Pending, edit.ID.String())
				continue
			}
			if edit.Type == event.EventEncrypted {
				edit.RoomID = roomID
				plain, index, decryptErr := imp.runtime.decryptWithIndex(ctx, edit)
				if decryptErr != nil {
					if err := imp.persistEvent(ctx, sourceID, target.ConversationID, edit, conversation, opts, &ImportSummary{}); err != nil {
						return err
					}
					pending, err := imp.archivedReplacement(ctx, sourceID, target.ConversationID, edit.ID)
					if err != nil {
						return err
					}
					if pending != nil && pending.event.Content.AsEncrypted().RelatesTo.GetReplaceID() == original.ID && validReplacementTarget(original, pending.event) {
						state.remember(pending.event)
					}
					continue
				}
				delete(state.Pending, edit.ID.String())
				claim = &megolmIndex{session: edit.Content.AsEncrypted().SessionID, index: index}
				ciphertext, _ = rollbackCiphertextKey(edit)
				edit = plain
			}
			if edit.Content.Parsed == nil && edit.Content.ParseRaw(edit.Type) != nil {
				continue
			}
			content := mediaContent(edit)
			if content.NewContent == nil || content.RelatesTo.GetReplaceID() != original.ID || !validReplacement(original, edit) {
				continue
			}
			if claim != nil {
				holder, err := imp.store.MatrixMegolmClaim(ctx, target.ConversationID, claim.session.String(), claim.index)
				if err != nil {
					return err
				}
				if holder == "" {
					if last := candidates[ciphertext]; last == nil || compareRelations(last, edit) < 0 {
						candidates[ciphertext] = edit
					}
				}
			}
			prepared = append(prepared, candidate{edit, content, claim, ciphertext})
		}
		owners, err := imp.earlierRollbackCopies(ctx, sourceID, target.ConversationID, roomID, candidates)
		if err != nil {
			return err
		}
		for _, item := range prepared {
			edit, content := item.event, item.content
			if item.claim != nil {
				if first := owners[item.ciphertext]; first != nil && compareRelations(first, edit) < 0 {
					continue
				}
				holder, err := imp.claim(ctx, target.ConversationID, *item.claim, edit.ID)
				if err != nil {
					return err
				}
				if holder != edit.ID.String() {
					continue
				}
			}
			if newest == nil || (appliedEdit{EventID: newest.ID.String(), TS: newest.Timestamp}).olderThan(edit) {
				newest, newestContent = edit, content.NewContent
			}
		}
		if page.NextBatch == "" || page.NextBatch == from {
			break
		}
		from = page.NextBatch
	}
	if newest != nil {
		state.appliedEdit = appliedEdit{EventID: newest.ID.String(), TS: newest.Timestamp}
		return imp.applyEdit(ctx, messageID, editedBody(original, newest.Content.AsMessage().NewContent), newestContent, original.Type, state, conversation, opts, sum)
	}
	values := state.pendingMetadata()
	values[editEventKey], values[editTSKey] = nil, nil
	values["matrix_media_content"], values["matrix_media_content_version"] = nil, nil
	metadata, err := mergeMetadata(state.stored, values)
	if err != nil {
		return err
	}
	return imp.selectMediaVersion(ctx, messageID, messageBody(original.Content.AsMessage()), mediaContent(original), original.Type, metadata, len(state.Pending) > 0, conversation, opts, sum)
}

func (imp *Importer) persistReaction(ctx context.Context, sourceID, convID int64, evt *event.Event) error {
	relation := evt.Content.AsReaction().RelatesTo
	found, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{relation.EventID.String()})
	if err != nil {
		return err
	}
	messageID := found[relation.EventID.String()]
	if messageID == 0 {
		return errRelationTargetMissing
	}
	target, err := imp.store.GetMessageRelationTarget(ctx, messageID)
	if err != nil {
		return err
	}
	if target.ConversationID != convID {
		return nil
	}
	participantID, err := imp.participant(ctx, evt.Sender, "")
	if err != nil {
		return err
	}
	return imp.store.UpsertReactionWithSourceID(
		ctx,
		messageID, participantID, "emoji", relation.Key, evt.ID.String(), time.UnixMilli(evt.Timestamp).UTC(),
	)
}

func snippet(body string) string {
	runes := []rune(body)
	if len(runes) > 100 {
		return string(runes[:100])
	}
	return body
}

func (imp *Importer) mergedMetadata(ctx context.Context, messageID int64, values map[string]any) ([]byte, error) {
	stored, err := imp.store.GetMessageMetadataContext(ctx, messageID)
	if err != nil {
		return nil, err
	}
	return mergeMetadata(stored, values)
}

func mergeMetadata(stored sql.NullString, values map[string]any) ([]byte, error) {
	metadata := map[string]any{}
	if stored.Valid {
		if err := checkMediaContentVersion([]byte(stored.String)); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(stored.String), &metadata); err != nil {
			return nil, err
		}
	}
	for key, value := range values {
		if value == nil {
			delete(metadata, key)
		} else {
			metadata[key] = value
		}
	}
	return json.Marshal(metadata, json.Deterministic(true))
}
