package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/identityindex"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/textutil"
)

// SearchParticipant pairs an archive identity with its message envelope.
type SearchParticipant struct {
	Role          string `json:"role"`
	ParticipantID int64  `json:"participant_id"`
	Name          string `json:"name"`
	Email         string `json:"email"`
}

// EligibleRecipientNameExpr keeps per-message names first while checking the
// participant fallback fields against their own current evidence.
// It follows recipientNameExpr's order: a relayed author's envelope address
// precedes the participant's email, and a numeric X ID is the last label.
func EligibleRecipientNameExpr(mrAlias, participantAlias string) string {
	messageName := `CASE WHEN ` + FullParticipantNameWhere(participantAlias+`.id`, mrAlias+`.display_name`) +
		` THEN NULLIF(TRIM(` + mrAlias + `.display_name), '') END`
	displayName := `CASE WHEN ` + FullParticipantNameWhere(participantAlias+`.id`, participantAlias+`.display_name`) +
		` THEN NULLIF(TRIM(` + participantAlias + `.display_name), '') END`
	phone := `CASE WHEN ` + FullParticipantValueWhere(participantAlias+`.id`, `'phone'`, participantAlias+`.phone_number`) +
		` THEN NULLIF(` + participantAlias + `.phone_number, '') END`
	relayed := `CASE WHEN ` + mrAlias + `.is_relayed THEN NULLIF(` + mrAlias + `.email_address, '') END`
	email := `CASE WHEN ` + FullParticipantValueWhere(participantAlias+`.id`, `'email'`, participantAlias+`.email_address`) +
		` THEN NULLIF(` + participantAlias + `.email_address, '') END`
	return `COALESCE(` + messageName + `, ` + displayName + `, ` + phone + `, ` + relayed + `, ` + email + `, ` + identityindex.ParticipantIdentifierExpr(participantAlias, "") + `, '')`
}

// DisplayMessageRolesCTE adds To only for a two-person direct chat whose
// roster includes the sender. Inline records the sender twice and leaves
// delivery to the roster. Other From-only envelopes can be system activity
// (Chatwoot). Mentions do not specify delivery.
func DisplayMessageRolesCTE(where string) string {
	return messageRolesCTE(where, `
 UNION ALL
 SELECT rm.id, rm.source_id, 'to', peer.participant_id, NULL, NULL
 FROM requested_messages rm
 JOIN sources src ON src.id=rm.source_id
 JOIN conversations c ON c.id=rm.conversation_id AND c.conversation_type='direct_chat'
 JOIN conversation_participants sender ON sender.conversation_id=c.id AND sender.participant_id=rm.sender_id
 JOIN conversation_participants peer ON peer.conversation_id=c.id AND peer.participant_id<>rm.sender_id
 WHERE sender.left_at IS NULL AND peer.left_at IS NULL
 AND (SELECT COUNT(*) FROM conversation_participants members WHERE members.conversation_id=c.id)=2
 AND NOT EXISTS (SELECT 1 FROM message_recipients explicit_role WHERE explicit_role.message_id=rm.id
 AND (explicit_role.recipient_type IN ('to','cc','bcc')
      OR (explicit_role.recipient_type='from'
          AND (src.source_type<>'inline' OR explicit_role.participant_id<>rm.sender_id))))`)
}

func searchParticipantsSQL(includeCold bool) string {
	return DisplayMessageRolesCTE("m.id IN (%s) AND "+LexicalMessageWhere("m", includeCold)) + `
SELECT roles.message_id, roles.recipient_type, p.id, ` + EligibleRecipientNameExpr("mr", "p") + `,
 COALESCE(CASE WHEN mr.is_relayed THEN NULLIF(mr.email_address,'') END,
 CASE WHEN ` + FullParticipantValueWhere("p.id", "'email'", "p.email_address") + ` THEN NULLIF(p.email_address,'') END,
 CASE WHEN ` + FullParticipantValueWhere("p.id", "'phone'", "p.phone_number") + ` THEN p.phone_number END, '')
FROM candidate_links roles JOIN participants p ON p.id = roles.participant_id
LEFT JOIN message_recipients mr ON mr.id = roles.recipient_id
ORDER BY roles.message_id, CASE WHEN roles.recipient_type = 'from' THEN 0 ELSE 1 END, roles.recipient_id`
}

// SearchMetadataOptions selects the optional fields allowed for this request.
type SearchMetadataOptions struct {
	IncludeSnippet      bool
	IncludeParticipants bool
}

// SearchMetadata enriches a bounded result page without reading message bodies.
type SearchMetadata struct {
	Participants    []SearchParticipant
	AttachmentNames []string
	AttachmentCount int
	MatchSnippet    string
}

// The + keeps the ID list from becoming one MATCH per ID.
// The rowid range limits that MATCH to the span between the page's smallest and largest id.
// Use FTS5’s largest bounded window so a link and nearby prose can compete
// without a second MATCH or a full-body read. The display limit stays at 160 runes.
const searchMetadataSnippetSQL = `SELECT rowid, snippet(messages_fts, -1, char(1), char(2), '…', 64)
		FROM messages_fts WHERE messages_fts MATCH ? AND rowid BETWEEN ? AND ? AND +rowid IN (%s)`

func (s *Store) GetSearchMetadata(ctx context.Context, ids []int64, q *search.Query, opts SearchMetadataOptions) (map[int64]SearchMetadata, error) {
	result := make(map[int64]SearchMetadata, len(ids))
	// The caller's search already chose these IDs, so hydrate them exactly.
	// Semantic hits are not filtered by room policy here; re-filtering would
	// leave a returned hit without its attachments.
	// Attachment rows can lag the authoritative stored count while sync is writing them.
	err := queryInChunksContext(ctx, s.db, ids, nil, `SELECT m.id, COALESCE(m.attachment_count, 0), a.id IS NOT NULL, COALESCE(a.filename, '')
		FROM messages m LEFT JOIN attachments a ON a.message_id = m.id
		WHERE m.id IN (%s) ORDER BY m.id, a.id`, func(rows *loggedRows) error {
		var id int64
		var count int
		var hasRow bool
		var name string
		if err := rows.Scan(&id, &count, &hasRow, &name); err != nil {
			return err
		}
		item, ok := result[id]
		if !ok {
			item.AttachmentNames = []string{}
		}
		item.AttachmentCount = count
		if hasRow && name != "" {
			item.AttachmentNames = append(item.AttachmentNames, name)
		}
		result[id] = item
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("search attachment metadata: %w", err)
	}
	if opts.IncludeParticipants {
		err = queryInChunksContext(ctx, s.db, ids, nil, searchParticipantsSQL(q != nil && q.IncludeCold), func(rows *loggedRows) error {
			var id int64
			var participant SearchParticipant
			if err := rows.Scan(&id, &participant.Role, &participant.ParticipantID, &participant.Name, &participant.Email); err != nil {
				return err
			}
			item := result[id]
			item.Participants = append(item.Participants, participant)
			result[id] = item
			return nil
		})
		if err != nil {
			return result, fmt.Errorf("search participants: %w", err)
		}
	}
	if len(ids) == 0 || !opts.IncludeSnippet || !q.HasTextTerms() || s.IsPostgreSQL() || !s.ftsSearchReadyContext(ctx) {
		return result, nil
	}
	expression := s.dialect.BuildFTSArg(q.TextTerms)
	if q.HasOR() {
		var alternatives []string
		for _, alternative := range q.Alternatives {
			if branch := s.dialect.BuildFTSArg(slices.Concat(q.TextTerms, alternative.TextTerms)); branch != "" {
				alternatives = append(alternatives, "("+branch+")")
			}
		}
		expression = strings.Join(alternatives, " OR ")
	}
	if expression == "" {
		return result, nil
	}
	minID, maxID := slices.Min(ids), slices.Max(ids)
	err = queryInChunksContext(ctx, s.db, ids, []any{expression, minID, maxID}, searchMetadataSnippetSQL, func(rows *loggedRows) error {
		var id int64
		var excerpt string
		if err := rows.Scan(&id, &excerpt); err != nil {
			return err
		}
		if item, ok := result[id]; ok {
			item.MatchSnippet = boundedMatchSnippet(excerpt)
			result[id] = item
		}
		return nil
	})
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("search match context: %w", ctx.Err())
	}
	// Optional excerpts can fall back to previews without losing attachment metadata.
	return result, nil
}

var snippetURL = regexp.MustCompile(`(?i)\x01?https?\x02?://[^\s\p{Z}<>"'()]+`)

// Work on marked text: only FTS knows which tokens matched a phrase or prefix.
func preferSnippetProse(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}
	prose := snippetURL.ReplaceAllString(text, "…")
	if strings.ContainsRune(prose, 1) {
		return prose
	}

	// A URL may be the only evidence. Keep the host and, for a path or
	// query match, the highlighted token rather than the tracking string.
	return snippetURL.ReplaceAllStringFunc(text, func(link string) string {
		scheme, rest, _ := strings.Cut(link, "://")
		i := strings.IndexAny(rest, "/?#")
		if i < 0 {
			return link
		}
		host := scheme + "://" + rest[:i]
		if strings.ContainsRune(host, 1) {
			return host + "/…"
		}
		_, after, matched := strings.Cut(rest[i:], "\x01")
		if !matched {
			return "…"
		}
		token, _, _ := strings.Cut(after, "\x02")
		return host + "/…\x01" + token + "\x02…"
	})
}

func boundedMatchSnippet(text string) string {
	runes := []rune(preferSnippetProse(text))
	start := 0
	for i, r := range runes {
		if r == 1 {
			if i > 80 {
				start = max(0, i-4)
			}
			break
		}
	}
	if start > 0 {
		runes = append([]rune{'…'}, runes[start:]...)
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == 1 || r == 2 {
			return -1
		}
		return r
	}, string(runes))
	if short := textutil.PrefixRunes(cleaned, 160); short != cleaned {
		return short + "…"
	}
	return cleaned
}
