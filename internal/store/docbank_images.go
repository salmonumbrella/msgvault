package store

import (
	"context"
	"strings"
	"time"
)

const imageJoin = ` FROM docbank_attachment_deliveries d LEFT JOIN docbank_attachment_processing p
 ON p.destination_key=d.destination_key AND p.content_hash=d.content_hash
 AND p.receipt_node=d.node_id AND p.receipt_version=d.version_id AND p.image_profile=?
 WHERE d.destination_key=? AND ` + imageDelivered + " AND "

// DocbankImages pages by receipt for catch-up, or by due time for enrolled work.
func (s *Store) DocbankImages(ctx context.Context, dest, profile, fp, after string, limit int, due bool) ([]DocbankAttachmentProcessing, error) {
	query := `SELECT d.content_hash,d.node_id,d.version_id,d.upload_name,COALESCE(p.fingerprint,''),COALESCE(p.reviewed_plan,''),COALESCE(p.outcome,''),COALESCE(p.job_id,''),COALESCE(p.text_state,''),COALESCE(p.embedding_state,''),COALESCE(p.recheck_until,0)` + imageJoin + s.documentSearchVisible()
	args := []any{profile, dest}
	if due {
		// Only fresh deliveries lack a fingerprint. A changed profile needs a new review.
		query += ` AND (p.fingerprint='' OR p.fingerprint=?) AND p.next_action_at<=? ORDER BY p.next_action_at,d.content_hash LIMIT ?`
		args = append(args, fp, s.timestampValue(time.Now().UTC()), limit)
	} else {
		query += ` AND d.content_hash>? ORDER BY d.content_hash LIMIT ?`
		args = append(args, after, limit)
	}
	rows, err := s.db.QueryContext(ctx, s.Rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []DocbankAttachmentProcessing
	for rows.Next() {
		var d DocbankAttachmentProcessing
		if err := rows.Scan(&d.ContentHash, &d.NodeID, &d.VersionID, &d.Name, &d.Fingerprint, &d.ReviewedPlan, &d.Outcome, &d.JobID, &d.TextState, &d.EmbeddingState, &d.RecheckUntil); err != nil {
			return nil, err
		}
		if d.Fingerprint != "" && d.Fingerprint != fp {
			d.Outcome = "blocked:profile_changed"
			d.ReviewedPlan = ""
			d.JobID, d.TextState, d.EmbeddingState, d.RecheckUntil = "", "", "", 0
		}
		d.Fingerprint = fp
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *Store) EnrollDocbankImages(ctx context.Context, dest, profile, fp string, files []DocbankAttachmentProcessing) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		q := boundQuerier{ctx: ctx, q: tx}
		for _, d := range files {
			if err := s.enrollImage(q, dest, profile, fp, d, true); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) enrollImage(q boundQuerier, dest, profile, fp string, d DocbankAttachmentProcessing, explicit bool) error {
	query := `INSERT INTO docbank_attachment_processing AS p
 (destination_key,content_hash,receipt_node,receipt_version,image_profile,fingerprint,reviewed_plan,outcome,job_id,next_action_at)
 SELECT d.destination_key,d.content_hash,d.node_id,d.version_id,?,?,?,?,'',?
 FROM docbank_attachment_deliveries d WHERE d.destination_key=? AND d.content_hash=? AND d.node_id=? AND d.version_id=? AND ` + imageDelivered
	if explicit {
		query += " AND " + s.documentSearchVisible()
	}
	query += ` ON CONFLICT(destination_key,content_hash) DO `
	if !explicit {
		query += "NOTHING"
	} else {
		query += `UPDATE SET receipt_node=excluded.receipt_node,receipt_version=excluded.receipt_version,
 image_profile=excluded.image_profile,fingerprint=excluded.fingerprint,reviewed_plan=excluded.reviewed_plan,
 outcome=excluded.outcome,job_id='',
 next_action_at=excluded.next_action_at,recheck_until=0,embedding_state='',text_state=''
 WHERE p.image_profile<>excluded.image_profile OR p.fingerprint<>excluded.fingerprint
 OR (p.next_action_at IS NULL AND p.outcome<>'completed')`
	}
	outcome := "queued"
	next := s.timestampValue(time.Now().UTC())
	if strings.HasPrefix(d.Outcome, "blocked:") || strings.HasPrefix(d.Outcome, "skipped:") {
		outcome, next = d.Outcome, nil
	}
	_, err := q.Exec(query, profile, fp, d.ReviewedPlan, outcome, next, dest, d.ContentHash, d.NodeID, d.VersionID)
	return err
}

func (s *Store) DocbankImageVisible(ctx context.Context, dest, profile string, d DocbankAttachmentProcessing) (bool, error) {
	var visible bool
	err := s.db.QueryRowContext(ctx, s.Rebind(`SELECT EXISTS(SELECT 1`+imageJoin+s.documentSearchVisible()+` AND p.content_hash=? AND d.node_id=? AND d.version_id=? AND (p.fingerprint='' OR p.fingerprint=?))`), profile, dest, d.ContentHash, d.NodeID, d.VersionID, d.Fingerprint).Scan(&visible)
	return visible, err
}

func (s *Store) RecordDocbankImage(ctx context.Context, dest, profile string, d DocbankAttachmentProcessing, next time.Time) error {
	var at any
	if !next.IsZero() {
		at = s.timestampValue(next)
	}
	_, err := s.db.ExecContext(ctx, s.Rebind(`UPDATE docbank_attachment_processing SET fingerprint=?,outcome=?,job_id=?,next_action_at=?,text_state=?,embedding_state=?,recheck_until=?
 WHERE destination_key=? AND content_hash=? AND image_profile=? AND receipt_node=? AND receipt_version=? AND (fingerprint='' OR fingerprint=?)`), d.Fingerprint, d.Outcome, d.JobID, at, d.TextState, d.EmbeddingState, d.RecheckUntil, dest, d.ContentHash, profile, d.NodeID, d.VersionID, d.Fingerprint)
	return err
}

type DocbankImageSummary struct {
	Delivered       int64            `json:"delivered"`
	Profile         string           `json:"profile"`
	Off             int64            `json:"off"`
	Historical      int64            `json:"historical"`
	Queued          int64            `json:"queued"`
	Blocked         int64            `json:"blocked"`
	Skipped         int64            `json:"skipped"`
	Failed          int64            `json:"failed"`
	Published       int64            `json:"published"`
	Extracted       int64            `json:"extracted"`
	VerifiedEmpty   int64            `json:"verified_empty"`
	Unavailable     int64            `json:"unavailable"`
	Unconfigured    int64            `json:"embedding_unconfigured"`
	Pending         int64            `json:"embedding_pending"`
	Unresolved      int64            `json:"embedding_unresolved"`
	EmbeddingFailed int64            `json:"embedding_failed"`
	Embedded        int64            `json:"embedded"`
	Reasons         map[string]int64 `json:"reasons"`
	Retry           string           `json:"retry"`
	PixelSearch     string           `json:"pixel_search"`
}

func (s *Store) DocbankImageCounts(ctx context.Context, dest, profile string) (DocbankImageSummary, error) {
	r := DocbankImageSummary{Profile: profile, Reasons: map[string]int64{}, Retry: "Resolve the reported cause. Run msgvault docbank attachments backfill --images, review each page and use its --apply --preview-token command to retry failures. Repeat with each printed --after hash until empty.", PixelSearch: "msgvault multimodal status"}
	rows, err := s.db.QueryContext(ctx, s.Rebind(`SELECT COALESCE(p.outcome,''),COALESCE(p.text_state,''),COALESCE(p.embedding_state,''),
 COALESCE(p.fingerprint<>'' AND p.fingerprint<>(SELECT value FROM archive_metadata WHERE key=?),FALSE),COUNT(*)`+imageJoin+s.documentSearchVisible()+` GROUP BY 1,2,3,4`), docbankProcessingKey(dest, profile), profile, dest)
	if err != nil {
		return r, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var outcome, text, embedding string
		var n int64
		var changed bool
		if err := rows.Scan(&outcome, &text, &embedding, &changed, &n); err != nil {
			return r, err
		}
		r.Delivered += n
		if profile == "" {
			r.Off += n
			r.Reasons["image_profile_off"] += n
			continue
		}
		if changed {
			r.Historical += n
			r.Reasons["profile_changed"] += n
			continue
		}
		switch outcome {
		case "":
			r.Historical += n
		case "queued", "requested":
			r.Queued += n
		case "completed":
		default:
			kind, reason, _ := strings.Cut(outcome, ":")
			switch kind {
			case "blocked":
				r.Blocked += n
			case "skipped":
				r.Skipped += n
			default:
				r.Failed += n
			}
			r.Reasons[reason] += n
		}
		switch text {
		case "ready":
			r.Extracted += n
		case "verified_empty":
			r.VerifiedEmpty += n
		case "unavailable":
			r.Unavailable += n
		}
		switch embedding {
		case "unconfigured":
			r.Unconfigured += n
		case "pending":
			r.Pending += n
		case "unresolved":
			r.Unresolved += n
		case "failed":
			r.EmbeddingFailed += n
		case "embedded":
			r.Embedded += n
		}
	}
	r.Published = r.Extracted + r.VerifiedEmpty
	return r, rows.Err()
}
