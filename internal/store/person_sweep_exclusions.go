package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/store/sqltrace"
	"go.kenn.io/msgvault/internal/store/sweep/ledger"
)

func (s *Store) personSweepEligibleSQL(ctx context.Context) (string, []any) {
	excluded, args := s.personSweepExcludedSQL(ctx)
	return LiveMessagesWhere("m", true) + " AND " + FullMessageWhere("m") + " AND NOT (" + excluded + ")", args
}

// The caller joins messages m to sources src. Keep these exclusions separate
// from deletion and room policy, which have their own support lifecycles.
func (s *Store) personSweepExcludedSQL(ctx context.Context) (string, []any) {
	tiers := peoplesweep.SweepTiers(ctx)
	predicate := s.activityUnsentSQL() + `
		OR ((COALESCE(m.draft_authored,FALSE) OR ` + maildirDraftSQL + `) AND NOT ` + SentConfirmedSQL(s.dialect, "", "m", "src") + `)`
	if tiers.ExcludeListMessages {
		predicate += ` OR COALESCE(m.list_id,'') <> ''`
	}
	var args []any
	for _, marker := range mime.NoReplyMarkers {
		args = append(args, "%"+marker+"%@%")
	}
	for _, pattern := range tiers.ExcludeAddressPatterns {
		value := escapeLike(strings.TrimSuffix(pattern, "*"))
		if strings.HasSuffix(pattern, "*") {
			value += "%"
		}
		args = append(args, value+"@%")
	}
	matches := slices.Repeat([]string{`LOWER(COALESCE(NULLIF(fr.email_address,''),fp.email_address)) LIKE ? ESCAPE '\'`}, len(args))
	predicate += ` OR (` + emailMessagePredicate + ` AND EXISTS (
		SELECT 1 FROM message_recipients fr LEFT JOIN participants fp ON fp.id=fr.participant_id
		WHERE fr.message_id=m.id AND fr.recipient_type='from' AND (` + strings.Join(matches, " OR ") + `)))`
	return predicate, args
}

// RecheckPersonSweepEvidence covers pre-upgrade citations and changes to
// message flags that do not advance the sweep journal.
func (s *Store) RecheckPersonSweepEvidence(ctx context.Context, lease peoplesweep.Lease, g personfacts.GenerationInput) (peoplesweep.ApplyMutationMetadata, error) {
	var counts peoplesweep.ApplyMutationMetadata
	stored, err := s.personSweepStoredEvidence(ctx, lease.PersonID)
	if err != nil {
		return counts, err
	}
	type citation struct {
		*personfacts.Evidence

		coords citedMessage
	}
	byMessage := map[int64][]citation{}
	var ids []int64
	for i := range stored {
		e := &stored[i]
		if e.Input.SourceClass != personfacts.EvidenceArchive {
			continue
		}
		ref, err := peoplesweep.DecodePersonSweepEvidenceRef(e.Input.SourceRef)
		if err != nil {
			return counts, err
		}
		if _, ok := byMessage[ref.MessageID]; !ok {
			ids = append(ids, ref.MessageID)
		}
		byMessage[ref.MessageID] = append(byMessage[ref.MessageID], citation{
			e, citedMessage{sourceID: ref.SourceID, sourceMessageID: ref.SourceMessageID},
		})
	}
	excluded, args := s.personSweepExcludedSQL(ctx)
	blocked, hidden := map[int64]bool{}, map[int64]bool{}
	err = queryInChunksContext(ctx, s.db, ids, args, `SELECT m.id, (`+strings.ReplaceAll(excluded, "%", "%%")+`), COALESCE(m.hidden_text_present,FALSE) FROM messages m JOIN sources src ON src.id=m.source_id WHERE m.id IN (%s)`, func(rows *sqltrace.Rows) error {
		var id int64
		var skip, flagged bool
		if err := rows.Scan(&id, &skip, &flagged); err != nil {
			return err
		}
		blocked[id], hidden[id] = skip, flagged
		return nil
	})
	if err != nil {
		return counts, err
	}
	var withdrawn []int64
	// A new owner's first cursor can start after the deletion, so check
	// live source coordinates even when the journal has no tombstone.
	for chunk := range slices.Chunk(ids, personFactEvidenceEraseChunk) {
		live, err := s.citedMessages(ctx, s.DB(), chunk, " AND "+LiveMessagesWhere("m", true))
		if err != nil {
			return counts, err
		}
		for _, id := range chunk {
			for _, e := range byMessage[id] {
				skip, status := blocked[id], e.LatestStatus
				// Room policy can mask support without recording a withdrawal.
				recorded := status == nil || status.Supported
				matched, err := s.matchesCitation(ctx, s.DB(), id, live[id], e.coords)
				if err != nil {
					return counts, err
				}
				if !matched {
					if !recorded {
						continue
					}
					// Leave unread deletions to the sweep attempt and its range fence.
					var pending bool
					err := s.db.QueryRowContext(ctx, s.Rebind(`SELECT EXISTS (
						SELECT 1 FROM person_sweep_changes ch
						JOIN person_sweep_cursors c ON c.person_id = ch.person_id AND c.source_lane = ch.source_lane
						WHERE ch.person_id = ? AND ch.message_id = ? AND ch.source_id = ?
						  AND ch.evidence_effect = 'source-deleted' AND ch.sequence > c.optimistic_sequence
						  AND c.program_fingerprint = ? AND c.catalog_fingerprint = ?)`),
						lease.PersonID, id, e.coords.sourceID, g.ProgramFingerprint, g.CatalogFingerprint).Scan(&pending)
					if err != nil {
						return counts, err
					}
					if !pending {
						g.EvidenceStatusChanges = append(g.EvidenceStatusChanges, personfacts.EvidenceStatusChange{
							EvidenceKey: e.Key, SourceVersion: e.Input.SourceVersion, Reason: personfacts.EvidenceStatusSourceDeleted,
						})
					}
					continue
				}
				// Evidence from a flagged message can quote its hidden text, so it
				// counts only while it matches the visible text.
				if !skip && (hidden[id] || !recorded && status.Reason == personfacts.EvidenceStatusScopeUnlinked) {
					alignment, err := (PersonSweepEvidenceAligner{Store: s}).Align(ctx, e.Input)
					if errors.Is(err, peoplesweep.ErrSourceTextUnavailable) {
						continue
					}
					if err != nil {
						return counts, err
					}
					if !alignment.Accepted && !hidden[id] {
						continue
					}
					skip = !alignment.Accepted
				}
				if skip {
					withdrawn = append(withdrawn, e.ID)
				}
				if recorded == !skip {
					continue
				}
				reason := personfacts.EvidenceStatusScopeUnlinked
				if !skip {
					if status.Reason != personfacts.EvidenceStatusScopeUnlinked {
						continue
					}
					reason = personfacts.EvidenceStatusScopeRelinked
				}
				g.EvidenceStatusChanges = append(g.EvidenceStatusChanges, personfacts.EvidenceStatusChange{
					EvidenceKey: e.Key, SourceVersion: e.Input.SourceVersion, Supported: !skip, Reason: reason,
				})
			}
		}
	}
	if len(g.EvidenceStatusChanges) == 0 && len(withdrawn) == 0 {
		return counts, nil
	}
	return s.applySweepExclusions(ctx, lease, g, withdrawn)
}

func (s *Store) applySweepExclusions(ctx context.Context, lease peoplesweep.Lease, g personfacts.GenerationInput, withdrawn []int64) (peoplesweep.ApplyMutationMetadata, error) {
	var counts peoplesweep.ApplyMutationMetadata
	err := s.withConversationPolicyPublicationLogged(ctx, func(tx *loggedTx) error {
		current, err := ledger.LockWork(ctx, s.coreTx(tx), lease)
		if err != nil {
			return err
		}
		if !current {
			return peoplesweep.ErrLeaseLost
		}
		if err := s.lockProfileIdentityKeyTxContext(ctx, tx, "person-fact-generation", g.PersonID); err != nil {
			return err
		}
		if err := s.supersedeBriefsCitingEvidenceTx(ctx, tx, g.PersonID, withdrawn); err != nil || len(g.EvidenceStatusChanges) == 0 {
			return err
		}
		// A later send and withdrawal can repeat an identical set of changes.
		var latest int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM person_fact_generations WHERE person_id=?`, g.PersonID).Scan(&latest); err != nil {
			return err
		}
		cursor := strconv.FormatInt(latest, 10)
		g.SourceCursors = []personfacts.SourceCursor{{Lane: "sweep-exclusions", Start: cursor, End: cursor}}
		prepared, err := personfacts.PreparePersonFactGeneration(ctx, g, nil)
		if err != nil {
			return err
		}
		_, facts, err := s.applyPreparedPersonFactGenerationDetailedTx(ctx, tx, prepared, nil)
		if err != nil {
			return err
		}
		counts.DecisionRowsInserted = facts.decisionRowsInserted
		counts.ProjectionRowsWritten = facts.projectionRowsWritten
		return nil
	})
	return counts, err
}
