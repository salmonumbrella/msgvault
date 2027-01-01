package store

import (
	"context"
	"encoding/json/v2"
	"fmt"
)

func (s *Store) DailyNoteLinkTitlesContext(ctx context.Context, ids []int64) (map[int64]map[string]string, error) {
	marks, args := sortedIDPlaceholders(ids)
	if len(args) == 0 {
		return map[int64]map[string]string{}, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, link_titles FROM daily_note_entries WHERE id IN ("+marks+")", args...)
	if err != nil {
		return nil, fmt.Errorf("query note link titles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make(map[int64]map[string]string)
	for rows.Next() {
		var id int64
		var data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, fmt.Errorf("scan note link titles: %w", err)
		}
		var titles map[string]string
		if err := json.Unmarshal([]byte(data), &titles); err != nil {
			return nil, fmt.Errorf("decode note link titles: %w", err)
		}
		result[id] = titles
	}
	return result, rows.Err()
}

func (s *Store) SetDailyNoteLinkTitlesContext(ctx context.Context, id int64, body string, titles map[string]string) error {
	data, err := json.Marshal(titles)
	if err != nil {
		return fmt.Errorf("encode note link titles: %w", err)
	}
	_, err = s.db.ExecContext(ctx, "UPDATE daily_note_entries SET link_titles = ? WHERE id = ? AND body = ?", string(data), id, body)
	if err != nil {
		return fmt.Errorf("save note link titles: %w", err)
	}
	return nil
}
