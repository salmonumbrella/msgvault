package matrix

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.kenn.io/msgvault/internal/attachmentpolicy"
	"go.kenn.io/msgvault/internal/store"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// recoveryCooldown spaces out retries of events whose keys were missing, since
// the backup changes whenever any client uploads a key.
const recoveryCooldown = time.Hour

const recoveryPageSize = 500

// megolmIndex identifies one Megolm message. Each index belongs to one event;
// another event with the same index is a replayed copy.
type megolmIndex struct {
	session id.SessionID
	index   uint
}

type decryptedEvent struct {
	megolmIndex
	store.MatrixEncryptedEvent

	replaceID id.EventID
	plain     *event.Event
}

type rollbackCiphertext struct {
	session    id.SessionID
	ciphertext string
}

func rollbackCiphertextKey(evt *event.Event) (rollbackCiphertext, bool) {
	if evt.Type != event.EventEncrypted || !parseContent(evt) {
		return rollbackCiphertext{}, false
	}
	content := evt.Content.AsEncrypted()
	raw, err := base64.RawStdEncoding.DecodeString(string(content.MegolmCiphertext))
	if err != nil {
		return rollbackCiphertext{}, false
	}
	return rollbackCiphertext{content.SessionID, string(raw)}, true
}

func (imp *Importer) earlierRollbackCopies(ctx context.Context, sourceID, convID int64, roomID id.RoomID, candidates map[rollbackCiphertext]*event.Event) (map[rollbackCiphertext]*event.Event, error) {
	owners := make(map[rollbackCiphertext]*event.Event)
	scanned := make(map[id.SessionID]bool)
	for key := range candidates {
		var after int64
		for !scanned[key.session] {
			page, err := imp.store.MatrixPendingEventsBySession(ctx, convID, key.session.String(), after, recoveryPageSize)
			if err != nil {
				return nil, err
			}
			scanned[key.session] = len(page) < recoveryPageSize
			for _, item := range page {
				after = item.MessageID
				if err := imp.earlierRollbackCopy(ctx, sourceID, convID, roomID, item, candidates, owners); err != nil {
					return nil, err
				}
			}
		}
	}
	return owners, nil
}

// earlierRollbackCopy records item in owners when it holds a candidate's
// ciphertext, was archived before it, and would be kept as that edit.
func (imp *Importer) earlierRollbackCopy(ctx context.Context, sourceID, convID int64, roomID id.RoomID, item store.MatrixEncryptedEvent, candidates, owners map[rollbackCiphertext]*event.Event) error {
	evt, err := decodeArchivedEvent(item.Ciphertext)
	if err != nil {
		return nil //nolint:nilerr // Malformed archived events are handled by normal recovery.
	}
	key, ok := rollbackCiphertextKey(evt)
	candidate := candidates[key]
	if !ok || candidate == nil || compareRelations(evt, candidate) >= 0 {
		return nil
	}
	evt.RoomID = roomID
	plain, _, err := imp.runtime.decryptWithIndex(ctx, evt)
	if err != nil {
		return err
	}
	if (plain.Type != event.EventMessage && plain.Type != event.EventSticker) || !parseContent(plain) {
		return nil
	}
	// A deleted target still establishes which edit owns the ciphertext.
	if content := plain.Content.AsMessage(); content.RelatesTo.GetReplaceID() != "" {
		messageID, original, err := imp.lookupEditTarget(ctx, sourceID, convID, content.RelatesTo.GetReplaceID(), true)
		if err != nil {
			return err
		}
		if messageID != 0 && !editAllowed(original, plain) {
			return nil
		}
	}
	if first := owners[key]; first == nil || compareRelations(plain, first) < 0 {
		owners[key] = &event.Event{ID: plain.ID, Timestamp: plain.Timestamp}
	}
	return nil
}

// Only legacy discovery reads every placeholder. Incremental syncs read
// unresolved edits, and overflow refills read edits of a single target.
func (imp *Importer) visitPendingEdits(ctx context.Context, convID int64, all bool, target id.EventID, visit func(*pendingEdit) error) error {
	var after int64
	for {
		page, err := imp.store.MatrixEncryptedEdits(ctx, convID, after, all, target.String(), recoveryPageSize)
		if err != nil {
			return err
		}
		for _, item := range page {
			after = item.MessageID
			edit, err := decodeArchivedEvent(item.Ciphertext)
			if err != nil || edit.Type != event.EventEncrypted || edit.ID == "" || edit.Sender == "" || !parseContent(edit) {
				continue
			}
			replace := edit.Content.AsEncrypted().RelatesTo.GetReplaceID()
			if replace == "" || target != "" && replace != target {
				continue
			}
			pending, err := imp.pendingReplacement(ctx, item.MessageID, edit)
			if err != nil {
				return err
			}
			if pending != nil {
				if err := visit(pending); err != nil {
					return err
				}
			}
		}
		if len(page) < recoveryPageSize {
			return nil
		}
	}
}

func (imp *Importer) discoverEncryptedEdit(ctx context.Context, sourceID, convID int64, pending *pendingEdit) error {
	edit := pending.event
	target := edit.Content.AsEncrypted().RelatesTo.GetReplaceID()
	messageID, original, err := imp.editTarget(ctx, sourceID, convID, target)
	if err != nil {
		return err
	}
	if original != nil && validReplacementTarget(original, edit) {
		state, err := imp.editState(ctx, messageID)
		if err != nil {
			return err
		}
		if state.Conflict == "" && state.remember(edit) {
			if err := imp.saveEditState(ctx, messageID, state); err != nil {
				return err
			}
		}
	}
	// Leave an empty target until the original arrives. Resolve the marker
	// after saving the warning so an interrupted write retries idempotently.
	if messageID == 0 {
		target = ""
	}
	if pending.state.Target != nil && *pending.state.Target == target.String() {
		return nil
	}
	metadata, err := mergeMetadata(pending.state.stored, map[string]any{"matrix_edit_target": target.String()})
	if err != nil {
		return err
	}
	return imp.store.SetMessageMetadataContext(ctx, pending.messageID, sql.NullString{String: string(metadata), Valid: true})
}

// recoverPlaceholders decrypts archived placeholders with keys from the
// account's key backup, then counts the placeholders that remain.
func (imp *Importer) recoverPlaceholders(ctx context.Context, sourceID int64, state *SyncState, opts ImportOptions, sum *ImportSummary) error {
	err := imp.recoverRooms(ctx, sourceID, state, opts, sum)
	pending, countErr := imp.store.CountMatrixPending(ctx, sourceID, opts.Rooms, opts.ExcludeRooms)
	sum.PendingEncrypted = pending
	return errors.Join(err, countErr)
}

func (imp *Importer) recoverRooms(ctx context.Context, sourceID int64, state *SyncState, opts ImportOptions, sum *ImportSummary) error {
	rooms, err := imp.store.MatrixPendingRooms(ctx, sourceID, opts.Rooms, opts.ExcludeRooms, opts.MediaPolicy)
	if err != nil {
		return err
	}
	for _, room := range rooms {
		err := imp.visitPendingEdits(ctx, room.ConversationID, !state.EditsDiscovered, "", func(edit *pendingEdit) error {
			return imp.discoverEncryptedEdit(ctx, sourceID, room.ConversationID, edit)
		})
		if err != nil {
			return err
		}
	}
	state.EditsDiscovered = true
	if len(rooms) == 0 || opts.SkipKeyBackup {
		return nil
	}
	if imp.runtime.key == nil {
		sum.BackupFailure = imp.runtime.backupKeyError
		return nil
	}
	if err := imp.runtime.prepareBackup(ctx); err != nil {
		sum.BackupFailure = err
		return ctx.Err()
	}
	due := store.MatrixRecoveryDue{All: opts.Full, Stamp: imp.runtime.stamp, RetryBefore: time.Now().Add(-recoveryCooldown).Unix()}
	var failures error
	for _, room := range rooms {
		err := imp.recoverRoom(ctx, sourceID, room, due, opts, sum)
		imp.runtime.releaseRoom(id.RoomID(room.RoomID))
		if imp.runtime.failure != nil {
			sum.BackupFailure = imp.runtime.failure
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return errors.Join(failures, err)
			}
			failures = errors.Join(failures, fmt.Errorf("recover Matrix room %s: %w", room.RoomID, err))
		}
	}
	return errors.Join(failures, ctx.Err())
}

// recoverRoom decrypts a room's due placeholders one page at a time. Each write
// is safe to repeat, so an interrupted page finishes on the next sync.
// Recovered media stays pending; the media retry pass downloads it.
func (imp *Importer) recoverRoom(ctx context.Context, sourceID int64, room store.MatrixPendingRoom, due store.MatrixRecoveryDue, opts ImportOptions, sum *ImportSummary) error {
	pending := pendingMediaOptions(opts)
	pending.MediaMutation = opts.MediaMutation
	conversation := attachmentpolicy.Conversation{Type: room.ConversationType, ParticipantCount: room.ParticipantCount}
	var after int64
	for {
		page, err := imp.store.MatrixDueEncryptedEvents(ctx, room.ConversationID, after, due, recoveryPageSize)
		if err != nil || len(page) == 0 {
			return err
		}
		after = page[len(page)-1].MessageID
		now := time.Now().Unix()
		var decrypted []decryptedEvent
		var failed []store.MatrixEncryptedEvent
		for _, item := range page {
			if err := ctx.Err(); err != nil {
				return err
			}
			evt, err := decodeArchivedEvent(item.Ciphertext)
			if err != nil {
				failed = append(failed, item)
				continue
			}
			evt.RoomID = id.RoomID(room.RoomID)
			plain, index, err := imp.runtime.decryptWithIndex(ctx, evt)
			switch {
			case imp.runtime.failure != nil:
				return err
			case errors.Is(err, errRoomBackupFetch):
				// Leave the page untried so the next sync reads the room again.
				return err
			case err != nil:
				failed = append(failed, item)
			default:
				content := evt.Content.AsEncrypted()
				decrypted = append(decrypted, decryptedEvent{megolmIndex{content.SessionID, index}, item, content.RelatesTo.GetReplaceID(), plain})
			}
		}
		var relations []decryptedEvent
		for _, item := range decrypted {
			settled, relation, err := imp.applyDecrypted(ctx, sourceID, room.ConversationID, item, due.Stamp, conversation, pending, sum)
			if err != nil {
				return err
			}
			if relation {
				relations = append(relations, item)
			} else if !settled {
				failed = append(failed, item.MatrixEncryptedEvent)
			}
		}
		// Apply edits and reactions after their targets, oldest first.
		slices.SortFunc(relations, func(a, b decryptedEvent) int { return compareRelations(a.plain, b.plain) })
		for _, rel := range relations {
			if err := imp.persistEvent(ctx, sourceID, room.ConversationID, rel.plain, conversation, pending, sum); err != nil {
				if !errors.Is(err, errRelationTargetMissing) {
					return err
				}
				sum.RelationsUnresolved++
			}
			if err := imp.store.DeleteMatrixPlaceholder(ctx, sourceID, rel.MessageID); err != nil {
				return err
			}
		}
		if err := imp.store.MarkMatrixEncryptedEventsTried(ctx, failed, due.Stamp, now); err != nil {
			return err
		}
	}
}

// applyDecrypted writes one decrypted placeholder, or reports a relation the
// caller applies after its page's messages. An unsettled placeholder stays pending until the backup changes.
func (imp *Importer) applyDecrypted(ctx context.Context, sourceID, convID int64, item decryptedEvent, stamp string, conversation attachmentpolicy.Conversation, opts ImportOptions, sum *ImportSummary) (settled, relation bool, err error) {
	plain := item.plain
	// The row may have been deleted or reused while the backup was read.
	pending, deleted, err := imp.store.MatrixEncryptedEventPending(ctx, item.MessageID, plain.ID.String())
	if err != nil || !pending {
		return !pending, false, err
	}
	// Copies share plaintext, so only a message's index can move to an earlier
	// copy. Edits and reactions keep their first claim, so none applies twice.
	supported := plain.Type == event.EventMessage || plain.Type == event.EventSticker || plain.Type == event.EventReaction
	parsed := supported && parseContent(plain)
	message := parsed && plain.Type != event.EventReaction && plain.Content.AsMessage().RelatesTo.GetReplaceID() == ""
	if message {
		if err := imp.preferEarlierMessage(ctx, sourceID, convID, item, stamp, conversation, opts); err != nil {
			return false, false, err
		}
	}
	holder, err := imp.claim(ctx, convID, item.megolmIndex, plain.ID)
	if err != nil {
		return false, false, err
	}
	allowed := holder == plain.ID.String()
	if !allowed && item.replaceID != "" {
		// A rejected edit stays encrypted. Remember the winner so a later
		// sync without keys cannot mistake the replay for a pending edit.
		if err := imp.recordReplayConflict(ctx, item.MessageID, holder); err != nil {
			return false, false, err
		}
	}
	// persistEdit handles parsed replacements, including queued edits.
	if item.replaceID != "" && (!allowed || deleted || !parsed || plain.Type == event.EventReaction || plain.Content.AsMessage().NewContent == nil) {
		if err := imp.removeEncryptedEdit(ctx, sourceID, convID, item.replaceID, plain); err != nil {
			return false, false, err
		}
	}
	if !allowed {
		return false, false, nil
	}
	if !supported || (plain.Type == event.EventReaction && deleted) {
		sum.EventsSkipped++
		return true, false, imp.store.DeleteMatrixPlaceholder(ctx, sourceID, item.MessageID)
	}
	if !parsed {
		sum.EventsSkipped++
		return false, false, nil
	}
	if message {
		current, err := imp.archivedEvent(ctx, item.MessageID)
		if err != nil {
			return false, false, err
		}
		// An interrupted recovery may already have written the content and some
		// edits; writing the content again would hide those edits.
		if current.Type == event.EventEncrypted {
			plain.Unsigned.RedactedBecause = nil
			err := imp.persistEvent(ctx, sourceID, convID, plain, conversation, opts, sum)
			switch {
			case errors.Is(err, store.ErrMatrixPlaceholderGone):
				return true, false, nil
			case errors.Is(err, errRelationTargetMissing):
				sum.RelationsUnresolved++
			case err != nil:
				return false, false, err
			}
		} else {
			// Finish the reply link the interrupted run may have missed, without rewriting the body.
			resumed := *plain
			resumed.Mautrix.WasEncrypted = false
			if err := imp.persistEvent(ctx, sourceID, convID, &resumed, conversation, opts, &ImportSummary{}); err != nil {
				return false, false, err
			}
		}
		if err := imp.replayPendingEdits(ctx, sourceID, convID, item.MessageID, conversation, opts, sum); err != nil {
			return false, false, err
		}
		return true, false, imp.store.SetMatrixEncryptedEventRecovered(ctx, item.MessageID, true, "", 0)
	}
	if deleted {
		// A redacted edit or reaction has no effect left to apply.
		return true, false, imp.store.DeleteMatrixPlaceholder(ctx, sourceID, item.MessageID)
	}
	return true, true, nil
}

func (imp *Importer) claim(ctx context.Context, convID int64, key megolmIndex, eventID id.EventID) (string, error) {
	return imp.store.ClaimMatrixMegolmIndex(ctx, convID, key.session.String(), key.index, eventID.String())
}

// preferEarlierMessage returns a later message that holds item's Megolm index
// to its placeholder, so an older event's text is not credited to its copy.
func (imp *Importer) preferEarlierMessage(ctx context.Context, sourceID, convID int64, item decryptedEvent, stamp string, conversation attachmentpolicy.Conversation, opts ImportOptions) error {
	holder, err := imp.store.MatrixMegolmClaim(ctx, convID, item.session.String(), item.index)
	if err != nil || holder == "" || holder == item.plain.ID.String() {
		return err
	}
	found, err := imp.store.MessageExistsBatchContext(ctx, sourceID, []string{holder})
	if err != nil || found[holder] == 0 {
		return err
	}
	holderID := found[holder]
	ciphertext, err := imp.store.MatrixEncryptedEventCiphertext(ctx, holderID)
	if err != nil || ciphertext == nil {
		return err
	}
	encrypted, err := decodeArchivedEvent(ciphertext)
	if err != nil {
		return err
	}
	// An edit keeps its claim, even against a copy stripped of its outer
	// relation. Copies of a reaction decrypt as reactions and never reach here.
	if !parseContent(encrypted) {
		return nil
	}
	if rel := encrypted.Content.AsEncrypted().RelatesTo; rel != nil && rel.Type == event.RelReplace {
		return nil
	}
	// The ciphertext keeps the holder's ID and timestamp even after an interrupted revert.
	if compareRelations(encrypted, item.plain) <= 0 {
		return nil
	}
	// Reopen the copy first. Each later step can then repeat after an interruption.
	if err := imp.store.SetMatrixEncryptedEventRecovered(ctx, holderID, false, stamp, time.Now().Unix()); err != nil {
		return err
	}
	current, err := imp.archivedEvent(ctx, holderID)
	if err != nil {
		return err
	}
	if current.Type != event.EventEncrypted {
		// Rewrite the row through the same body, raw and index updates.
		encrypted.Mautrix.WasEncrypted = true
		if err := imp.persistEvent(ctx, sourceID, convID, encrypted, conversation, opts, &ImportSummary{}); err != nil {
			return err
		}
	}
	// The copy's media came from the earlier event's content.
	if err := mediaMutation(ctx, opts, func() error {
		return imp.store.ReplaceMessageMatrixAttachments(ctx, holderID, nil)
	}); err != nil {
		return err
	}
	if err := imp.store.ClearMessageRepliesContext(ctx, sourceID, []int64{holderID}); err != nil {
		return err
	}
	if err := imp.recordReplayConflict(ctx, holderID, item.plain.ID.String()); err != nil {
		return err
	}
	return imp.store.ReassignMatrixMegolmClaim(ctx, convID, item.session.String(), item.index, item.plain.ID.String())
}

func (imp *Importer) recordReplayConflict(ctx context.Context, messageID int64, winner string) error {
	state, err := imp.editState(ctx, messageID)
	if err != nil || state.Conflict == winner {
		return err
	}
	values := (&editState{}).pendingMetadata()
	values[editEventKey], values[editTSKey], values["referenced_message_id"] = nil, nil, nil
	values["matrix_media_content"], values["matrix_media_content_version"] = nil, nil
	values["matrix_replay_conflict"], values["matrix_edit_target"] = winner, nil
	metadata, err := mergeMetadata(state.stored, values)
	if err != nil {
		return err
	}
	return imp.store.SetMessageEditMetadataContext(ctx, messageID, sql.NullString{String: string(metadata), Valid: true}, false)
}
