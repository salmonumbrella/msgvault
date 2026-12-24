package query

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/sqldialect"
	"go.kenn.io/msgvault/internal/sqliteutil"
	"go.kenn.io/msgvault/internal/textutil"
)

const (
	// MessageBodyContextSnippetBytes is the maximum UTF-8 byte length of one
	// body-search context snippet.
	MessageBodyContextSnippetBytes = 300
	// MessageBodyContextMaxSnippets caps contexts returned for one message.
	MessageBodyContextMaxSnippets = 5

	// Context extraction deliberately has a request-wide budget. Search bodies
	// are imported data and may be attacker-controlled; multiplying a per-body
	// allowance by the HTTP result limit would otherwise make one request do
	// hundreds of megabytes of tokenization work.
	messageBodyContextRequestScanBytes = 1 * 1024 * 1024
	// SQLite FTS5 highlight() repeatedly copies its output for dense matches.
	messageBodyContextSQLiteScanBytes = 64 * 1024
	// PostgreSQL's indexed body input is byte-capped at 700 kB on the
	// incremental path. Keeping the canonical probe at or below that bound
	// avoids creating a tsvector larger than the one that produced the hit.
	messageBodyContextPostgresScanBytes = 700_000

	messageBodyContextMaxQueryTerms     = 32
	messageBodyContextMaxQueryBytes     = 32 * 1024
	messageBodyContextMaxQueryLexemes   = 256
	messageBodyContextMaxMarkers        = 2_048
	messageBodyContextMaxCandidateBytes = 8 * 1024 * 1024
)

type bodyContextSpan struct {
	start int
	end   int
}

type bodyContextMarkers struct {
	start string
	end   string
}

type bodyContextSourceState struct {
	scanTruncated bool
}

type parsedBodyContext struct {
	messageID int64
	group     int
	plain     string
	spans     []bodyContextSpan
	truncated bool
}

type bodyContextGroupKey struct {
	messageID int64
	group     int
}

type messageBodyContextAccumulator struct {
	snippets  []string
	seen      map[string]struct{}
	groups    map[int]bodyContextSpan
	truncated bool
}

func validateMessageBodyContextQuery(terms []string) error {
	if len(terms) == 0 {
		return fmt.Errorf("%w: requires at least one search term", ErrMessageBodySearchInvalidQuery)
	}
	if len(terms) > messageBodyContextMaxQueryTerms {
		return fmt.Errorf("%w: supports at most %d free-text terms",
			ErrMessageBodySearchInvalidQuery, messageBodyContextMaxQueryTerms)
	}
	totalBytes := 0
	for _, term := range terms {
		totalBytes += len(term)
		if len(sqldialect.EscapeTSQueryTerm(term)) > messageBodyContextMaxQueryLexemes {
			return fmt.Errorf("%w: one term expands beyond the %d-lexeme limit",
				ErrMessageBodySearchInvalidQuery, messageBodyContextMaxQueryLexemes)
		}
	}
	if totalBytes > messageBodyContextMaxQueryBytes {
		return fmt.Errorf("%w: free text exceeds the %d-byte limit",
			ErrMessageBodySearchInvalidQuery, messageBodyContextMaxQueryBytes)
	}
	return nil
}

func (e *SQLiteEngine) searchableBodyContextTerms(
	ctx context.Context,
	terms []string,
) ([]string, error) {
	switch e.dialect.messageBodyContextBackend() {
	case messageBodyContextPostgreSQL:
		searchable := make([]string, 0, len(terms))
		for _, term := range terms {
			if _, arg := e.dialect.BuildFTSBodyTerm([]string{term}); arg != "" {
				searchable = append(searchable, term)
			}
		}
		return searchable, nil
	case messageBodyContextSQLite:
		return sqliteSearchableBodyContextTerms(ctx, terms)
	default:
		return nil, errors.New("message body context is unavailable for this query dialect")
	}
}

// sqliteSearchableBodyContextTerms asks unicode61 itself which term groups
// contain tokens. A Go Unicode-category prefilter is not equivalent: SQLite's
// frozen table intentionally treats some code points assigned after Unicode
// 6.1 as tokens, so host-language classification could silently broaden an
// AND query by dropping a real group.
func sqliteSearchableBodyContextTerms(ctx context.Context, terms []string) ([]string, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	scratch, err := sql.Open(sqliteutil.DriverName(), ":memory:")
	if err != nil {
		return nil, fmt.Errorf("open SQLite body-context term probe: %w", err)
	}
	scratch.SetMaxOpenConns(1)
	defer func() { _ = scratch.Close() }()
	if _, err := scratch.ExecContext(ctx, `CREATE VIRTUAL TABLE term_probe USING fts5(
		term_id UNINDEXED,
		body,
		tokenize='unicode61 remove_diacritics 1'
	)`); err != nil {
		return nil, fmt.Errorf("create SQLite body-context term probe: %w", err)
	}

	values := make([]string, len(terms))
	args := make([]any, 0, 3*len(terms))
	for i, term := range terms {
		values[i] = "(?, ?, ?)"
		// SQLiteQueryDialect removes embedded '*' before quoting the MATCH
		// phrase, so probe the same literal text rather than tokenizing '*' as
		// a separator here.
		args = append(args, i+1, i, strings.ReplaceAll(term, "*", ""))
	}
	if _, err := scratch.ExecContext(ctx, fmt.Sprintf(`
		INSERT INTO term_probe(rowid, term_id, body) VALUES %s
	`, strings.Join(values, ", ")), args...); err != nil {
		return nil, fmt.Errorf("populate SQLite body-context term probe: %w", err)
	}

	dialect := SQLiteQueryDialect{}
	parts := make([]string, len(terms))
	args = args[:0]
	for i, term := range terms {
		_, queryArg := dialect.BuildFTSBodyTerm([]string{term})
		parts[i] = fmt.Sprintf(`
			SELECT %d AS term_index
			FROM term_probe
			WHERE rowid = ? AND term_probe MATCH ?
		`, i)
		args = append(args, i+1, queryArg)
	}
	rows, err := scratch.QueryContext(ctx, fmt.Sprintf(`
		WITH searchable AS (%s)
		SELECT term_index FROM searchable ORDER BY term_index
	`, strings.Join(parts, " UNION ALL ")), args...)
	if err != nil {
		return nil, fmt.Errorf("probe SQLite body-context terms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	searchable := make([]string, 0, len(terms))
	for rows.Next() {
		var index int
		if err := rows.Scan(&index); err != nil {
			return nil, fmt.Errorf("scan SQLite body-context term probe: %w", err)
		}
		searchable = append(searchable, terms[index])
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate SQLite body-context term probe: %w", err)
	}
	return searchable, nil
}

// attachMessageBodySearchContexts extracts contexts in a bounded number of
// set-based operations. Each backend searches each bounded body prefix
// with its native FTS implementation, so context matching cannot drift from
// SQLite unicode61 or PostgreSQL's simple text-search configuration.
func (e *SQLiteEngine) attachMessageBodySearchContexts(
	ctx context.Context,
	results []MessageSummary,
	terms []string,
) error {
	if len(results) == 0 {
		return nil
	}
	if err := validateMessageBodyContextQuery(terms); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	markers, err := newBodyContextMarkers()
	if err != nil {
		return err
	}
	ids := make([]int64, len(results))
	for i := range results {
		ids[i] = results[i].ID
	}

	searchableTerms, err := e.searchableBodyContextTerms(ctx, terms)
	if err != nil {
		return err
	}
	perBodyScanBytes := max(1, messageBodyContextRequestScanBytes/len(results))
	if e.dialect.messageBodyContextBackend() == messageBodyContextPostgreSQL {
		perBodyScanBytes = min(perBodyScanBytes, messageBodyContextPostgresScanBytes)
	} else {
		perBodyScanBytes = min(perBodyScanBytes, messageBodyContextSQLiteScanBytes)
	}
	states, bodies, err := e.loadBodyContextPrefixes(ctx, ids, perBodyScanBytes)
	if err != nil {
		return err
	}
	canonicalMatches, err := e.canonicalBodyContextMatches(ctx, ids, bodies, searchableTerms)
	if err != nil {
		return err
	}
	// Context output is capped at five groups, but stale-index validation is
	// not. A legacy index can only be trusted when every searchable AND group
	// matches a fully scanned canonical body; otherwise a sixth (non-rendered)
	// term could hide a false index hit.
	for _, result := range results {
		state := states[result.ID]
		if state.scanTruncated {
			continue
		}
		for group := range searchableTerms {
			key := bodyContextGroupKey{messageID: result.ID, group: group}
			if _, matchesCanonical := canonicalMatches[key]; !matchesCanonical {
				return fmt.Errorf(
					"%w: indexed body for message %d does not match its stored body",
					ErrMessageBodySearchIndexStale, result.ID,
				)
			}
		}
	}
	var parsed []parsedBodyContext
	switch e.dialect.messageBodyContextBackend() {
	case messageBodyContextSQLite:
		parsed, err = e.sqliteBodyContexts(ctx, bodies, searchableTerms, markers)
	case messageBodyContextPostgreSQL:
		parsed, err = e.postgresBodyContexts(ctx, bodies, searchableTerms, markers)
	default:
		return errors.New("message body context is unavailable for this query dialect")
	}
	if err != nil {
		return err
	}

	remaining := messageBodyContextMaxCandidateBytes
	for i := range parsed {
		item := &parsed[i]
		if e.dialect.messageBodyContextBackend() == messageBodyContextPostgreSQL {
			item.validatePostgresBodyContextCandidates(searchableTerms[item.group], &remaining)
		}
		// A token cut by the scan budget may be an artificial match.
		if states[item.messageID].scanTruncated {
			for len(item.spans) > 0 && item.spans[len(item.spans)-1].end == len(item.plain) {
				item.spans = item.spans[:len(item.spans)-1]
			}
		}
	}

	accumulators := make(map[int64]*messageBodyContextAccumulator, len(results))
	for _, result := range results {
		state, ok := states[result.ID]
		if !ok {
			return fmt.Errorf("message %d body context source is unavailable", result.ID)
		}
		accumulators[result.ID] = &messageBodyContextAccumulator{
			seen:      make(map[string]struct{}),
			groups:    make(map[int]bodyContextSpan),
			truncated: state.scanTruncated,
		}
	}
	for _, item := range parsed {
		acc := accumulators[item.messageID]
		acc.truncated = acc.truncated || item.truncated
		spans := item.spans
		if len(spans) == 0 {
			continue
		}
		if item.group >= MessageBodyContextMaxSnippets {
			acc.groups[item.group] = bodyContextSpan{}
			continue
		}
		body := bodies[item.messageID]
		window := bodyContextWindow(body, spans[0])
		acc.groups[item.group] = window
		snippet := body[window.start:window.end]
		if _, duplicate := acc.seen[snippet]; !duplicate {
			acc.seen[snippet] = struct{}{}
			acc.snippets = append(acc.snippets, snippet)
		}
	}

	// Another term's excerpt can cover a later occurrence of this term.
	for _, item := range parsed {
		acc := accumulators[item.messageID]
	matches:
		for _, span := range item.spans {
			for _, window := range acc.groups {
				if span.start >= window.start && span.end <= window.end {
					continue matches
				}
			}
			acc.truncated = true
			break
		}
	}
	for i := range results {
		acc := accumulators[results[i].ID]
		acc.truncated = acc.truncated || len(acc.groups) < len(searchableTerms)
		results[i].BodyContextSnippets = acc.snippets
		results[i].BodyContextSnippetsTruncated = acc.truncated
	}
	return nil
}

func newBodyContextMarkers() (bodyContextMarkers, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return bodyContextMarkers{}, fmt.Errorf("generate body context markers: %w", err)
	}
	base := "mv" + hex.EncodeToString(random[:])
	return bodyContextMarkers{
		start: base + "s",
		end:   base + "e",
	}, nil
}

func bodyContextIDPlaceholders(ids []int64) (string, []any) {
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	return strings.Join(placeholders, ", "), args
}

func (e *SQLiteEngine) loadBodyContextPrefixes(
	ctx context.Context,
	ids []int64,
	scanBytes int,
) (map[int64]bodyContextSourceState, map[int64]string, error) {
	idPlaceholders, idArgs := bodyContextIDPlaceholders(ids)
	var args []any
	var querySQL string
	switch e.dialect.messageBodyContextBackend() {
	case messageBodyContextSQLite:
		// SQLite materializes an entire TEXT cell before evaluating substr(),
		// even when only a tiny prefix is requested. octet_length() is served
		// from record metadata, so CASE can reject an oversized cell before it
		// is loaded. Eligible values total at most the request budget (plus
		// one UTF-8 guard per result); oversized values become explicitly
		// truncated with no misleading fallback context.
		limit := scanBytes + utf8.UTFMax
		args = append([]any{limit, limit}, idArgs...)
		querySQL = fmt.Sprintf(`
			SELECT mb.message_id,
				CASE
					WHEN COALESCE(octet_length(mb.body_text), 0) <= ?
					THEN CAST(COALESCE(mb.body_text, '') AS BLOB)
					ELSE X''
				END,
				COALESCE(octet_length(mb.body_text), 0) > ?
			FROM message_bodies mb
			WHERE mb.message_id IN (%s)
			ORDER BY mb.message_id
		`, idPlaceholders)
	case messageBodyContextPostgreSQL:
		args = append([]any{scanBytes + utf8.UTFMax}, idArgs...)
		querySQL = fmt.Sprintf(`
			SELECT mb.message_id,
				COALESCE(convert_to(
					SUBSTRING(COALESCE(mb.body_text, '') FROM 1 FOR ?), 'UTF8'
				), ''::bytea),
				FALSE
			FROM message_bodies mb
			WHERE mb.message_id IN (%s)
			ORDER BY mb.message_id
		`, idPlaceholders)
	default:
		return nil, nil, errors.New("message body context is unavailable for this query dialect")
	}
	rows, err := e.queryContext(ctx, querySQL, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("load bounded message body prefixes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	states := make(map[int64]bodyContextSourceState, len(ids))
	bodies := make(map[int64]string, len(ids))
	for rows.Next() {
		var messageID int64
		var raw []byte
		var sourceTruncated bool
		if err := rows.Scan(&messageID, &raw, &sourceTruncated); err != nil {
			return nil, nil, fmt.Errorf("scan bounded message body prefix: %w", err)
		}
		prefix, prefixTruncated, err := validBodyContextPrefix(raw, scanBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("message %d body context: %w", messageID, err)
		}
		prefix = textutil.ReplaceNUL(prefix)
		bodies[messageID] = prefix
		states[messageID] = bodyContextSourceState{
			scanTruncated: sourceTruncated || prefixTruncated,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate bounded message body prefixes: %w", err)
	}
	return states, bodies, nil
}

func validBodyContextPrefix(raw []byte, scanBytes int) (string, bool, error) {
	cut := min(len(raw), scanBytes)
	for cut > 0 && cut < len(raw) && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	prefix := raw[:cut]
	if !utf8.Valid(prefix) {
		return "", false, errors.New("stored body prefix is not valid UTF-8")
	}
	return string(prefix), len(raw) > cut, nil
}

func (e *SQLiteEngine) canonicalBodyContextMatches(
	ctx context.Context,
	ids []int64,
	bodies map[int64]string,
	terms []string,
) (map[bodyContextGroupKey]struct{}, error) {
	matches := make(map[bodyContextGroupKey]struct{})
	if len(ids) == 0 || len(terms) == 0 {
		return matches, nil
	}

	if e.dialect.messageBodyContextBackend() == messageBodyContextSQLite {
		scratch, err := sql.Open(sqliteutil.DriverName(), ":memory:")
		if err != nil {
			return nil, fmt.Errorf("open SQLite canonical body-context probe: %w", err)
		}
		scratch.SetMaxOpenConns(1)
		defer func() { _ = scratch.Close() }()
		if _, err := scratch.ExecContext(ctx, `CREATE VIRTUAL TABLE canonical_bodies USING fts5(
			message_id UNINDEXED,
			body,
			tokenize='unicode61 remove_diacritics 1'
		)`); err != nil {
			return nil, fmt.Errorf("create SQLite canonical body-context probe: %w", err)
		}
		values := make([]string, len(ids))
		args := make([]any, 0, 3*len(ids))
		for i, messageID := range ids {
			values[i] = "(?, ?, ?)"
			args = append(args, i+1, messageID, bodies[messageID])
		}
		if _, err := scratch.ExecContext(ctx, fmt.Sprintf(`
			INSERT INTO canonical_bodies(rowid, message_id, body) VALUES %s
		`, strings.Join(values, ", ")), args...); err != nil {
			return nil, fmt.Errorf("populate SQLite canonical body-context probe: %w", err)
		}
		parts := make([]string, len(terms))
		args = args[:0]
		for group, term := range terms {
			_, queryArg := e.dialect.BuildFTSBodyTerm([]string{term})
			parts[group] = fmt.Sprintf(`
				SELECT message_id, %d AS group_id
				FROM canonical_bodies
				WHERE canonical_bodies MATCH ?
			`, group)
			args = append(args, queryArg)
		}
		rows, err := scratch.QueryContext(ctx, strings.Join(parts, " UNION ALL "), args...)
		if err != nil {
			return nil, fmt.Errorf("query SQLite canonical body-context probe: %w", err)
		}
		defer func() { _ = rows.Close() }()
		return scanCanonicalBodyContextMatches(rows)
	}

	if e.dialect.messageBodyContextBackend() != messageBodyContextPostgreSQL {
		return nil, errors.New("message body context is unavailable for this query dialect")
	}
	sourceValues := make([]string, len(ids))
	args := make([]any, 0, 2*len(ids)+len(terms))
	for i, messageID := range ids {
		sourceValues[i] = "(?::bigint, ?::text)"
		args = append(args, messageID, sqldialect.CanonicalFTSText(bodies[messageID]))
	}
	queryValues := make([]string, len(terms))
	for group, term := range terms {
		queryValues[group] = fmt.Sprintf("(%d, ?::text)", group)
		args = append(args, sqldialect.CanonicalFTSText(term))
	}
	rows, err := e.queryContext(ctx, fmt.Sprintf(`
		WITH
		canonical_bodies(message_id, body) AS (VALUES %s),
		query_groups(group_id, query) AS (VALUES %s)
		SELECT b.message_id, q.group_id
		FROM canonical_bodies b
		CROSS JOIN query_groups q
		WHERE strpos(' ' || b.body, ' ' || q.query) > 0
	`, strings.Join(sourceValues, ", "), strings.Join(queryValues, ", ")), args...)
	if err != nil {
		return nil, fmt.Errorf("query PostgreSQL canonical body-context probe: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanCanonicalBodyContextMatches(rows)
}

func scanCanonicalBodyContextMatches(rows *sql.Rows) (map[bodyContextGroupKey]struct{}, error) {
	matches := make(map[bodyContextGroupKey]struct{})
	for rows.Next() {
		var key bodyContextGroupKey
		if err := rows.Scan(&key.messageID, &key.group); err != nil {
			return nil, fmt.Errorf("scan canonical body-context match: %w", err)
		}
		matches[key] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate canonical body-context matches: %w", err)
	}
	return matches, nil
}

func (e *SQLiteEngine) sqliteBodyContexts(
	ctx context.Context,
	bodies map[int64]string,
	terms []string,
	markers bodyContextMarkers,
) ([]parsedBodyContext, error) {
	if len(bodies) == 0 {
		return nil, nil
	}
	scratch, err := sql.Open(sqliteutil.DriverName(), ":memory:")
	if err != nil {
		return nil, fmt.Errorf("open SQLite body-context scratch index: %w", err)
	}
	scratch.SetMaxOpenConns(1)
	defer func() { _ = scratch.Close() }()
	if _, err := scratch.ExecContext(ctx, `CREATE VIRTUAL TABLE body_prefixes USING fts5(
		body,
		tokenize='unicode61 remove_diacritics 1'
	)`); err != nil {
		return nil, fmt.Errorf("create SQLite body-context scratch index: %w", err)
	}

	values := make([]string, 0, len(bodies))
	args := make([]any, 0, 2*len(bodies))
	for id, body := range bodies {
		values = append(values, "(?, ?)")
		args = append(args, id, body)
	}
	if _, err := scratch.ExecContext(ctx, fmt.Sprintf(`
		INSERT INTO body_prefixes(rowid, body) VALUES %s
	`, strings.Join(values, ", ")), args...); err != nil {
		return nil, fmt.Errorf("populate SQLite body-context scratch index: %w", err)
	}

	rawParts := make([]string, 0, len(terms))
	args = args[:0]
	for group, term := range terms {
		_, arg := e.dialect.BuildFTSBodyTerm([]string{term})
		if arg == "" {
			continue
		}
		rawParts = append(rawParts, fmt.Sprintf(`
			SELECT rowid, %d AS group_id,
				highlight(body_prefixes, 0, ?, ?) AS marked
			FROM body_prefixes
			WHERE body_prefixes MATCH ?
		`, group))
		args = append(args, markers.start, markers.end, arg)
	}
	if len(rawParts) == 0 {
		return nil, errors.New("message body context query has no searchable terms")
	}
	rows, err := scratch.QueryContext(ctx, strings.Join(rawParts, " UNION ALL "), args...)
	if err != nil {
		return nil, fmt.Errorf("query bounded SQLite body contexts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return e.scanBodyContexts(ctx, rows, bodies, markers)
}

func (e *SQLiteEngine) postgresBodyContexts(
	ctx context.Context,
	bodies map[int64]string,
	terms []string,
	markers bodyContextMarkers,
) ([]parsedBodyContext, error) {
	if len(bodies) == 0 {
		return nil, nil
	}
	sourceValues := make([]string, 0, len(bodies))
	args := make([]any, 0, 3*len(bodies)+2*len(terms)+1)
	for id, body := range bodies {
		sourceValues = append(sourceValues, "(?::bigint, ?::text, ?::text)")
		folded, _ := sqldialect.FoldFTSText(body)
		args = append(args, id, folded, sqldialect.CanonicalFTSText(folded))
	}
	queryValues := make([]string, 0, len(terms))
	for group, term := range terms {
		arg := sqldialect.TSQuery([]string{term}, "", " <-> ")
		if arg == "" {
			continue
		}
		queryValues = append(queryValues, fmt.Sprintf("(%d, to_tsquery('simple', ?), ?::text)", group))
		args = append(args, arg, sqldialect.CanonicalFTSText(term))
	}
	if len(queryValues) == 0 {
		return nil, errors.New("message body context query has no searchable terms")
	}
	options := fmt.Sprintf(
		"StartSel=%s, StopSel=%s, HighlightAll=true",
		markers.start, markers.end,
	)
	args = append(args, options)
	rows, err := e.queryContext(ctx, fmt.Sprintf(`
		WITH
		prefixes(message_id, body, canonical) AS (VALUES %s),
		query_groups(group_id, query, pattern) AS (VALUES %s)
		SELECT c.message_id, q.group_id,
			ts_headline('simple', c.body, q.query, ?) AS marked
		FROM prefixes c
		CROSS JOIN query_groups q
		WHERE strpos(' ' || c.canonical, ' ' || q.pattern) > 0
	`, strings.Join(sourceValues, ", "), strings.Join(queryValues, ", ")), args...)
	if err != nil {
		return nil, fmt.Errorf("query bounded PostgreSQL body contexts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return e.scanBodyContexts(ctx, rows, bodies, markers)
}

func (e *SQLiteEngine) scanBodyContexts(
	ctx context.Context, rows *sql.Rows, bodies map[int64]string, markers bodyContextMarkers,
) ([]parsedBodyContext, error) {
	var parsed []parsedBodyContext
	for rows.Next() {
		var item parsedBodyContext
		var marked string
		if err := rows.Scan(&item.messageID, &item.group, &marked); err != nil {
			return nil, fmt.Errorf("scan body context: %w", err)
		}
		plain, spans, truncated, err := parseMarkedBodyContext(ctx, marked, markers)
		if err != nil {
			return nil, fmt.Errorf("parse message %d body context: %w", item.messageID, err)
		}
		item.plain = bodies[item.messageID]
		expected := item.plain
		var offsets []int
		if e.dialect.messageBodyContextBackend() == messageBodyContextPostgreSQL {
			expected, offsets = sqldialect.FoldFTSText(item.plain)
		}
		if plain != expected {
			return nil, fmt.Errorf("message %d backend-native body context does not align with its source", item.messageID)
		}
		if offsets != nil {
			for i := range spans {
				spans[i].start = offsets[spans[i].start]
				spans[i].end = offsets[spans[i].end]
			}
		}
		item.spans = spans
		item.truncated = truncated
		parsed = append(parsed, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate body contexts: %w", err)
	}
	// Keep highlighted bodies out of database temporary sort files.
	sort.Slice(parsed, func(i, j int) bool {
		a, b := parsed[i], parsed[j]
		if a.messageID != b.messageID {
			return a.messageID < b.messageID
		}
		return a.group < b.group
	})
	return parsed, nil
}

func (item *parsedBodyContext) validatePostgresBodyContextCandidates(term string, remaining *int) {
	lexemes := len(sqldialect.EscapeTSQueryTerm(term))
	if lexemes > 1 {
		// ts_headline marks individual words even outside a matching phrase.
		pattern := " " + sqldialect.CanonicalFTSText(term)
		words := item.spans
		item.spans = words[:0]
	candidates:
		for start, word := range words {
			for _, last := range words[start:min(start+lexemes, len(words))] {
				fragment := item.plain[word.start:last.end]
				if len(fragment) > *remaining {
					item.truncated = true
					break candidates
				}
				*remaining -= len(fragment)
				if strings.Contains(" "+sqldialect.CanonicalFTSText(fragment), pattern) {
					item.spans = append(item.spans, bodyContextSpan{start: word.start, end: last.end})
					break
				}
			}
		}
	}
}

func parseMarkedBodyContext(
	ctx context.Context,
	marked string,
	markers bodyContextMarkers,
) (string, []bodyContextSpan, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, false, err
	}
	truncated := false
	var plain strings.Builder
	plain.Grow(len(marked))
	spans := make([]bodyContextSpan, 0)
	cursor := 0
	for cursor < len(marked) {
		if len(spans)%256 == 0 {
			if err := ctx.Err(); err != nil {
				return "", nil, false, err
			}
		}
		relStart := strings.Index(marked[cursor:], markers.start)
		if relStart < 0 {
			plain.WriteString(marked[cursor:])
			break
		}
		markerStart := cursor + relStart
		plain.WriteString(marked[cursor:markerStart])
		matchStart := plain.Len()
		matchTextStart := markerStart + len(markers.start)
		relEnd := strings.Index(marked[matchTextStart:], markers.end)
		if relEnd < 0 {
			return "", nil, false, errors.New("body context has an unterminated match marker")
		}
		markerEnd := matchTextStart + relEnd
		plain.WriteString(marked[matchTextStart:markerEnd])
		spans = append(spans, bodyContextSpan{start: matchStart, end: plain.Len()})
		cursor = markerEnd + len(markers.end)
		if len(spans) >= messageBodyContextMaxMarkers {
			truncated = strings.Contains(marked[cursor:], markers.start)
			remainder := strings.ReplaceAll(marked[cursor:], markers.start, "")
			remainder = strings.ReplaceAll(remainder, markers.end, "")
			plain.WriteString(remainder)
			break
		}
	}
	if len(spans) == 0 {
		return "", nil, false, errors.New("backend-native body context contains no match markers")
	}
	return plain.String(), spans, truncated, nil
}

func bodyContextWindow(body string, match bodyContextSpan) bodyContextSpan {
	matchLen := min(match.end-match.start, MessageBodyContextSnippetBytes)
	start := max(0, match.start-(MessageBodyContextSnippetBytes-matchLen)/2)
	end := min(len(body), start+MessageBodyContextSnippetBytes)
	start = max(0, end-MessageBodyContextSnippetBytes)
	for start < end && !utf8.RuneStart(body[start]) {
		start++
	}
	for end > start && end < len(body) && !utf8.RuneStart(body[end]) {
		end--
	}
	return bodyContextSpan{start: start, end: end}
}
