package whatsapp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// An Android edit row is evidence even when the timestamp is unavailable.
// Keep one entry per message so multiple revisions never multiply a batch.
func fetchAndroidEdits(ctx context.Context, db *sql.DB) (map[int64]int64, error) {
	if !hasColumn(ctx, db, "message_edit_info", "message_row_id") {
		return map[int64]int64{}, nil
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

// Index candidate row IDs once, without decoding blobs from chats the import
// never visits. Primary-key lookups avoid repeated scans on older backups that
// lack an index on ZCHATSESSION.
type appleEditIndex struct {
	rows          map[int64][]int64
	push, receipt bool
}

func indexAppleEdits(ctx context.Context, db *sql.DB) (appleEditIndex, error) {
	index := appleEditIndex{
		push: hasColumn(ctx, db, "ZWAMESSAGE", "ZPUSHNAME"),
		receipt: hasColumn(ctx, db, "ZWAMESSAGE", "ZMESSAGEINFO") &&
			hasColumn(ctx, db, "ZWAMESSAGEINFO", "Z_PK") &&
			hasColumn(ctx, db, "ZWAMESSAGEINFO", "ZRECEIPTINFO"),
	}
	var candidates []string
	join := ""
	if index.push {
		candidates = append(candidates, "(COALESCE(m.ZISFROMME, 0) = 0 AND m.ZPUSHNAME IS NOT NULL)")
	}
	if index.receipt {
		join = " LEFT JOIN ZWAMESSAGEINFO i ON i.Z_PK = m.ZMESSAGEINFO"
		candidates = append(candidates, "(COALESCE(m.ZISFROMME, 0) <> 0 AND i.ZRECEIPTINFO IS NOT NULL)")
	}
	if len(candidates) == 0 {
		return index, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT m.Z_PK, m.ZCHATSESSION FROM ZWAMESSAGE m`+join+
		` WHERE m.ZCHATSESSION IS NOT NULL AND (`+strings.Join(candidates, " OR ")+`) ORDER BY m.Z_PK`)
	if err != nil {
		return index, err
	}
	defer func() { _ = rows.Close() }()
	index.rows = make(map[int64][]int64)
	for rows.Next() {
		var id, chat int64
		if err := rows.Scan(&id, &chat); err != nil {
			return index, err
		}
		index.rows[chat] = append(index.rows[chat], id)
	}
	return index, rows.Err()
}

// Read only direction-specific evidence for the chat being visited. Neither
// push names nor the rest of the receipt belong in the archived message.
func fetchAppleEdits(
	ctx context.Context, db *sql.DB, index appleEditIndex, chat int64, aggregates map[int64]appleChatAggregate,
) (map[int64]int64, error) {
	ids := index.rows[chat]
	if len(ids) == 0 {
		return map[int64]int64{}, nil
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	push, receipt, join := "NULL", "NULL", ""
	if index.push {
		push = "CASE WHEN COALESCE(m.ZISFROMME, 0) = 0 THEN m.ZPUSHNAME END"
	}
	if index.receipt {
		receipt = "CASE WHEN COALESCE(m.ZISFROMME, 0) <> 0 THEN i.ZRECEIPTINFO END"
		join = " LEFT JOIN ZWAMESSAGEINFO i ON i.Z_PK = m.ZMESSAGEINFO"
	}
	rows, err := db.QueryContext(ctx, `SELECT m.Z_PK, COALESCE(m.ZISFROMME, 0), `+push+`, `+receipt+
		` FROM json_each(?) ids JOIN ZWAMESSAGE m ON m.Z_PK = ids.value`+join+` ORDER BY m.Z_PK`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	edits := make(map[int64]int64)
	for rows.Next() {
		var id, direction int64
		var pushData, receiptData []byte
		if err := rows.Scan(&id, &direction, &pushData, &receiptData); err != nil {
			return nil, err
		}
		data := pushData
		if direction != 0 {
			data = receiptData
		}
		ms := appleEditTimestamp(direction != 0, data)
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
	if !sent {
		// ZPUSHNAME is a base64 protobuf with the edit time in field 8.
		return appleEditField(applePushName(data), 8)
	}
	// Each ZRECEIPTINFO field 10 entry may hold the edit time in field 4;
	// the last positive one wins.
	var ms int64
	ok := appleProtoWalk(data, func(field uint64, payload []byte, _ uint64) {
		if v := appleEditField(payload, 4); field == 10 && v > 0 {
			ms = v
		}
	})
	if !ok {
		return 0
	}
	return ms
}

// Accept padded and unpadded base64; bad padding fails both decoders.
func applePushName(data []byte) []byte {
	decoded, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(string(data))
	}
	if err != nil {
		return nil
	}
	return decoded
}

func appleEditField(data []byte, field uint64) int64 {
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
