// Package macoscalls reads Phone and FaceTime history on the client.
package macoscalls

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/sqliteutil"
)

var fields = []string{
	"ZUNIQUE_ID", "ZDATE", "ZDURATION", "ZORIGINATED", "ZANSWERED", "ZADDRESS", "ZNAME",
	"ZHANDLE_TYPE", "ZSERVICE_PROVIDER", "ZCALLTYPE", "ZPARTICIPANTGROUPUUID", "ZORIGINATINGDEVICENAME", "ZDISCONNECTED_CAUSE",
}

// Read holds one SQLite snapshot for the SELECT, releasing it before any upload.
// A malformed row is reported by position and column only.
func Read(ctx context.Context, path, email string, skip func(int, string)) ([]messageimport.Request, error) {
	db, err := sqliteutil.OpenReadOnlyDatabase(ctx, path, "ZCALLRECORD")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	columns, err := sqliteutil.TableColumns(ctx, db, "ZCALLRECORD")
	if err != nil {
		return nil, err
	}
	var selectList []string
	for _, field := range fields {
		expr := "+" + field // Discard declared TIMESTAMP affinity so ZDATE stays numeric.
		if !columns[field] {
			if field == "ZUNIQUE_ID" || field == "ZDATE" {
				return nil, fmt.Errorf("missing required column %s", field)
			}
			expr = "NULL"
		} else if field == "ZADDRESS" {
			expr = "CAST(ZADDRESS AS TEXT)"
		}
		selectList = append(selectList, expr)
	}
	rows, err := db.QueryContext(ctx, "SELECT "+strings.Join(selectList, ",")+" FROM ZCALLRECORD")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	values := make([]any, len(fields))
	dest := make([]any, len(fields))
	for i := range values {
		dest[i] = &values[i]
	}
	var requests []messageimport.Request
	for n := 1; rows.Next(); n++ {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(fields))
		var bad string
		for i, field := range fields {
			v, ok := columnValue(field, values[i])
			if !ok {
				bad = field
				break
			}
			row[field] = v
		}
		if bad != "" {
			skip(n, bad)
			continue
		}
		req, bad := message(row, email)
		if bad != "" {
			skip(n, bad)
			continue
		}
		requests = append(requests, req)
	}
	return requests, rows.Err()
}

func columnValue(field string, value any) (any, bool) {
	if value == nil {
		return nil, true
	}
	switch v := value.(type) {
	case []byte:
		if field == "ZPARTICIPANTGROUPUUID" {
			id, err := uuid.FromBytes(v)
			return id.String(), err == nil
		}
	case string:
		return v, apiimport.ValidateText(field, v) == nil
	case float64:
		return v, !math.IsInf(v, 0) && !math.IsNaN(v)
	case int64:
		return v, true
	}
	return nil, false
}
