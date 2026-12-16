package whatsapp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// An Android edit row is evidence even when the timestamp is unavailable.
// Keep one entry per message so multiple revisions never multiply a batch.
func fetchAndroidEdits(ctx context.Context, db *sql.DB) (map[int64]int64, error) {
	if !hasColumn(ctx, db, "message_edit_info", "message_row_id") {
		return nil, nil
	}
	timestamp := "NULL"
	if hasColumn(ctx, db, "message_edit_info", "edited_timestamp") {
		timestamp = "e.edited_timestamp"
	}
	rows, err := db.QueryContext(ctx, `SELECT m._id, `+timestamp+`
		FROM message_edit_info e JOIN message m ON m._id = e.message_row_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	edits := make(map[int64]int64)
	for rows.Next() {
		var id int64
		var value sql.NullString
		if err := rows.Scan(&id, &value); err != nil {
			return nil, err
		}
		ms, err := strconv.ParseInt(value.String, 10, 64)
		if err != nil {
			ms = 0
		}
		edits[id] = max(edits[id], ms)
	}
	return edits, rows.Err()
}

// Read only the direction-specific evidence. Neither push names nor the
// rest of the receipt belong in the archived message.
func fetchAppleEdits(
	ctx context.Context, db *sql.DB, aggregates map[int64]appleChatAggregate,
) (map[int64]int64, error) {
	var queries []string
	if hasColumn(ctx, db, "ZWAMESSAGE", "ZPUSHNAME") {
		queries = append(queries, `
			SELECT Z_PK, ZCHATSESSION, 0, ZPUSHNAME FROM ZWAMESSAGE
			WHERE ZCHATSESSION IS NOT NULL AND ZISFROMME = 0 AND ZPUSHNAME IS NOT NULL`)
	}
	if hasColumn(ctx, db, "ZWAMESSAGE", "ZMESSAGEINFO") &&
		hasColumn(ctx, db, "ZWAMESSAGEINFO", "Z_PK") &&
		hasColumn(ctx, db, "ZWAMESSAGEINFO", "ZRECEIPTINFO") {
		queries = append(queries, `
			SELECT m.Z_PK, m.ZCHATSESSION, 1, i.ZRECEIPTINFO FROM ZWAMESSAGE m
			JOIN ZWAMESSAGEINFO i ON i.Z_PK = m.ZMESSAGEINFO
			WHERE m.ZCHATSESSION IS NOT NULL AND m.ZISFROMME = 1 AND i.ZRECEIPTINFO IS NOT NULL`)
	}
	if len(queries) == 0 {
		return nil, nil
	}
	// Stable row order keeps each chat's edit digest reproducible.
	rows, err := db.QueryContext(ctx, strings.Join(queries, " UNION ALL ")+" ORDER BY 1")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	edits := make(map[int64]int64)
	for rows.Next() {
		var id int64
		var chat int64
		var sent bool
		var data []byte
		if err := rows.Scan(&id, &chat, &sent, &data); err != nil {
			return nil, err
		}
		ms := appleEditTimestamp(sent, data)
		if ms == 0 {
			continue
		}
		edits[id] = ms
		if a, ok := aggregates[chat]; ok {
			a.Edits = sha256.Sum256(fmt.Appendf(a.Edits[:], "%d %d", id, ms))
			aggregates[chat] = a
		}
	}
	return edits, rows.Err()
}

func appleEditTimestamp(sent bool, data []byte) int64 {
	var field uint64
	if sent {
		// ZRECEIPTINFO field 10 contains the edit time in field 4.
		data, _ = appleProtoField(data, 10)
		field = 4
	} else {
		// ZPUSHNAME is a base64 protobuf with the edit time in field 8.
		decoded, err := base64.StdEncoding.DecodeString(string(data))
		if err != nil {
			return 0
		}
		data, field = decoded, 8
	}
	text, ms := appleProtoField(data, field)
	if text != nil {
		var err error
		ms, err = strconv.ParseUint(string(text), 10, 63)
		if err != nil {
			return 0
		}
	}
	if ms > math.MaxInt64 {
		return 0
	}
	return int64(ms)
}
