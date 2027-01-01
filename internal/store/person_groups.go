package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store/dbcore"
)

// MaxPersonBatch bounds submitted IDs before duplicate removal.
const MaxPersonBatch = 500

var (
	ErrPersonGroupNotFound  = errors.New("person group not found")
	ErrPersonGroupNameTaken = errors.New("person group name already taken")
	ErrInvalidPersonGroup   = errors.New("invalid person group")
	ErrTooManyPeople        = errors.New("at most 500 people per request")
)

// PersonGroup includes the unarchived member count even on a person's group list.
type PersonGroup struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Icon        string    `json:"icon"`
	Position    int       `json:"position"`
	MemberCount int       `json:"member_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func personGroupIcon(icon string) string {
	if icon = strings.TrimSpace(icon); icon == "" {
		return "users"
	}
	return icon
}

func queryPersonGroups(ctx context.Context, q dbcore.Querier, where string, args ...any) ([]PersonGroup, error) {
	rows, err := q.QueryContext(ctx, `SELECT g.id, g.name, g.icon, g.position,
		(SELECT COUNT(DISTINCT m.person_id) FROM person_group_members m WHERE m.group_id = g.id
		 AND NOT EXISTS (SELECT 1 FROM person_archive a WHERE a.person_id = m.person_id)),
		g.created_at, g.updated_at FROM person_groups g `+where+` ORDER BY g.position, g.id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	groups := []PersonGroup{}
	for rows.Next() {
		var g PersonGroup
		if err := rows.Scan(&g.ID, &g.Name, &g.Icon, &g.Position, &g.MemberCount, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

func (s *Store) ListPersonGroupsContext(ctx context.Context) ([]PersonGroup, error) {
	return queryPersonGroups(ctx, s.db, "")
}

func (s *Store) ListPersonGroupsForPersonContext(ctx context.Context, personID int64) ([]PersonGroup, error) {
	var groups []PersonGroup
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.requirePersonsExistTx(ctx, tx, personID); err != nil {
			return err
		}
		var err error
		groups, err = queryPersonGroups(ctx, tx, `WHERE EXISTS (SELECT 1 FROM person_group_members m WHERE m.group_id = g.id AND m.person_id = ?)`, personID)
		return err
	})
	return groups, err
}

// Serialize Directory changes with merges without editing contact revisions.
func (s *Store) mutateDirectory(ctx context.Context, fn func(*loggedTx) error) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

func (s *Store) CreatePersonGroupContext(ctx context.Context, name, icon string) (*PersonGroup, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, ErrInvalidPersonGroup
	}
	var group PersonGroup
	err := s.mutateDirectory(ctx, func(tx *loggedTx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO person_groups (name, name_key, icon, position)
			VALUES (?, ?, ?, (SELECT COALESCE(MAX(position), -1) + 1 FROM person_groups))
			RETURNING id, name, icon, position, created_at, updated_at`, name, foldDirectoryText(name), personGroupIcon(icon)).Scan(
			&group.ID, &group.Name, &group.Icon, &group.Position, &group.CreatedAt, &group.UpdatedAt)
		if err != nil && s.dialect.IsConflictError(err) {
			return ErrPersonGroupNameTaken
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &group, nil
}

func (s *Store) PatchPersonGroupContext(ctx context.Context, groupID int64, name, icon *string) (*PersonGroup, error) {
	if (name == nil && icon == nil) || (name != nil && strings.TrimSpace(*name) == "") {
		return nil, ErrInvalidPersonGroup
	}
	var group PersonGroup
	err := s.mutateDirectory(ctx, func(tx *loggedTx) error {
		groups, err := queryPersonGroups(ctx, tx, "WHERE g.id = ?", groupID)
		if err != nil {
			return err
		}
		if len(groups) == 0 {
			return ErrPersonGroupNotFound
		}
		group = groups[0]
		if name != nil {
			group.Name = strings.TrimSpace(*name)
		}
		if icon != nil {
			group.Icon = personGroupIcon(*icon)
		}
		err = tx.QueryRowContext(ctx, `UPDATE person_groups
			SET name = ?, name_key = ?, icon = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? RETURNING updated_at`, group.Name, foldDirectoryText(group.Name), group.Icon, groupID).Scan(&group.UpdatedAt)
		if err != nil && s.dialect.IsConflictError(err) {
			return ErrPersonGroupNameTaken
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &group, nil
}

func (s *Store) DeletePersonGroupContext(ctx context.Context, groupID int64) error {
	return s.mutateDirectory(ctx, func(tx *loggedTx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM person_groups WHERE id = ?", groupID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return ErrPersonGroupNotFound
		}
		return err
	})
}

func (s *Store) ReorderPersonGroupsContext(ctx context.Context, groupIDs []int64) ([]PersonGroup, error) {
	var groups []PersonGroup
	err := s.mutateDirectory(ctx, func(tx *loggedTx) error {
		ids, err := dbcore.QueryIDs(ctx, tx, nil, "SELECT id FROM person_groups ORDER BY id")
		if err != nil {
			return err
		}
		if groupIDs == nil || len(ids) != len(groupIDs) || !slices.Equal(ids, sortedUniqueInt64s(groupIDs...)) {
			return ErrInvalidPersonGroup
		}
		for position, id := range groupIDs {
			if _, err := tx.ExecContext(ctx, `UPDATE person_groups SET position = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, position, id); err != nil {
				return err
			}
		}
		groups, err = queryPersonGroups(ctx, tx, "")
		return err
	})
	return groups, err
}

func (s *Store) AddPersonGroupMembersContext(ctx context.Context, groupID int64, personIDs []int64) ([]int64, error) {
	return s.changePersonGroupMembers(ctx, groupID, personIDs, true)
}

func (s *Store) RemovePersonGroupMembersContext(ctx context.Context, groupID int64, personIDs []int64) ([]int64, error) {
	return s.changePersonGroupMembers(ctx, groupID, personIDs, false)
}

func (s *Store) changePersonGroupMembers(ctx context.Context, groupID int64, personIDs []int64, add bool) ([]int64, error) {
	if len(personIDs) == 0 {
		return nil, ErrInvalidPersonGroup
	}
	if len(personIDs) > MaxPersonBatch {
		return nil, ErrTooManyPeople
	}
	ids := sortedUniqueInt64s(personIDs...)
	var changed []int64
	err := s.mutateDirectory(ctx, func(tx *loggedTx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM person_groups WHERE id = ?)", groupID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrPersonGroupNotFound
		}
		params := dbcore.Placeholders(len(ids))
		query := `DELETE FROM person_group_members WHERE group_id = ? AND person_id IN (` + params + `) RETURNING person_id`
		if add {
			if err := s.requirePersonsExistTx(ctx, tx, ids...); err != nil {
				return err
			}
			query = `INSERT INTO person_group_members (group_id, person_id)
				SELECT g.id, p.id FROM person_groups g CROSS JOIN persons p
				WHERE g.id = ? AND p.id IN (` + params + `)
				  AND NOT EXISTS (SELECT 1 FROM person_group_members m
				                  WHERE m.group_id = g.id AND m.person_id = p.id)
				RETURNING person_id`
		}
		var err error
		changed, err = dbcore.QueryIDs(ctx, tx, []int64{}, query, appendInt64Args([]any{groupID}, ids)...)
		return err
	})
	slices.Sort(changed)
	return slices.Compact(changed), err
}
