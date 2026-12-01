package store

import (
	"context"
	"fmt"
)

// erasePersonFactEvidenceForMessages removes verbatim source content while
// retaining the evidence row and its provenance. The message predicate is
// evaluated in the same transaction as the hard delete.
func (s *Store) erasePersonFactEvidenceForMessages(
	ctx context.Context,
	exec sourceIdentityExec,
	messagePredicate string,
	args ...any,
) error {
	_, err := exec(ctx, s.Rebind(`UPDATE person_fact_evidence
		SET excerpt = '', source_url = ''
		WHERE message_id IN (SELECT id FROM messages WHERE `+messagePredicate+`)`), args...)
	if err != nil {
		return fmt.Errorf("erase person fact evidence excerpts: %w", err)
	}
	return nil
}
