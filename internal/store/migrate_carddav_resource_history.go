package store

import (
	"context"
	"fmt"
)

// migrateCardDAVResourceHistory repairs what older releases stored about each
// card. It runs after the display-name ownership migration, which reads the
// cleanup baseline cleared here.
func (s *Store) migrateCardDAVResourceHistory(ctx context.Context) error {
	// A local create writes its publication before its resource. Existing SQLite
	// timestamps have one-second resolution, so equal values are ambiguous: a
	// remote card matched by the person's UID can also be published in the same
	// second. Backfill only strict ordering evidence; newly created local
	// resources set locally_published after publication succeeds. Desired and
	// pending state do not affect origin.
	if err := s.runOnceMigration(ctx, migrationCardDAVLocalPublicationOrigin, 1, false, func(ctx context.Context) error {
		return s.runMaintenance(ctx, func(ctx context.Context, tx *loggedTx) error {
			_, err := tx.ExecContext(ctx, `UPDATE carddav_resources SET locally_published = TRUE
				WHERE EXISTS (
					SELECT 1 FROM carddav_publications publication
					WHERE publication.person_id = carddav_resources.person_id
					  AND publication.address_book_id = carddav_resources.address_book_id
					  AND publication.href = carddav_resources.href
					  AND publication.created_at < carddav_resources.created_at
				)`)
			return err
		})
	}); err != nil {
		return fmt.Errorf("migrate CardDAV local publication origin: %w", err)
	}
	// Older releases refilled cleared baselines on refresh. On cards that neither
	// created nor named the person, only revision 1 is safe to keep because
	// it can only match a person who was never revised.
	if err := s.runOnceMigration(ctx, migrationCardDAVRefilledBaseline, 1, false, func(ctx context.Context) error {
		return s.runMaintenance(ctx, func(ctx context.Context, tx *loggedTx) error {
			_, err := tx.ExecContext(ctx, `UPDATE carddav_resources SET person_revision_at_bind = NULL
				WHERE governance <> 'remote' AND owns_display_name = FALSE AND person_revision_at_bind <> 1`)
			return err
		})
	}); err != nil {
		return fmt.Errorf("clear refilled CardDAV cleanup baselines: %w", err)
	}
	return nil
}
