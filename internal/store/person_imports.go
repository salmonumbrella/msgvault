package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/textimport"
	"go.kenn.io/msgvault/internal/vcard"
)

// PersonImportInput is a fully parsed file. No source bytes are retained.
type PersonImportInput struct {
	MessageID        *int64
	Format, FileName string
	ContentSHA256    string
	Receipt          string
	Unread           []vcard.UnreadDetail
	Entries          []PersonImportEntryInput
}

type PersonImportEntryInput struct {
	Ordinal           int
	LinkedInURL, Skip string
	Details           []vcard.CardDetail
}

func (e PersonImportEntryInput) Name() string {
	for _, d := range e.Details {
		if d.Kind == vcard.DetailFullName && d.Value != "" {
			return d.Value
		}
	}
	return ""
}

type PersonImportLeftOut struct {
	Kind   string             `json:"kind"`
	Reason vcard.UnreadReason `json:"reason"`
	Count  int                `json:"count"`
}

type PersonImport struct {
	MessageID    *int64                `json:"message_id,omitzero"`
	PreviewToken string                `json:"preview_token,omitzero"`
	ID           int64                 `json:"id,omitzero"`
	Format       string                `json:"format"`
	FileName     string                `json:"file_name"`
	Status       string                `json:"status" enum:"complete,interrupted,preview"`
	CreatedAt    time.Time             `json:"created_at"`
	FinishedAt   *time.Time            `json:"finished_at,omitzero"`
	Counts       PersonImportCounts    `json:"counts"`
	LeftOut      []PersonImportLeftOut `json:"left_out"`
	Entries      []PersonImportEntry   `json:"entries,omitempty"`
}

type PersonImportCounts struct {
	Created     int `json:"created"`
	WithHistory int `json:"with_history"`
	Matched     int `json:"matched"`
	Review      int `json:"review"`
	Failed      int `json:"failed"`
	Skipped     int `json:"skipped"`
}

type PersonImportEntry struct {
	Ordinal   int    `json:"ordinal"`
	Name      string `json:"name"`
	Outcome   string `json:"outcome"`
	PersonUID string `json:"person_uid,omitzero"`
	Error     string `json:"error,omitzero"`
}

type importContact struct {
	PersonImportEntryInput

	result PersonImportEntry
	points []personCreateContactPoint
}

// A bare number is accepted only when it has the North American shape.
var nanpPhone = regexp.MustCompile(`^\+1[2-9][0-9]{2}[2-9][0-9]{6}$`)

func prepareImportContact(in PersonImportEntryInput, run personImportRun) importContact {
	c := importContact{PersonImportEntryInput: in, result: PersonImportEntry{Ordinal: in.Ordinal, Name: in.Name()}}
	if in.Skip != "" {
		c.result.Outcome = "skipped"
		c.result.Error = in.Skip
		return c
	}
	if invalidImportText(c.result.Name, MaxPersonCreateNameLength) || validatePersonNameText("formatted", c.result.Name) != nil {
		c.result.Outcome = "failed"
		c.result.Error = "invalid name"
		c.result.Name = ""
		return c
	}
	c.Details = nil
	seen := map[string]vcard.CardDetail{}
	counts := map[ContactAddressKind]int{}
	for _, d := range in.Details {
		if d.Kind == vcard.DetailEmail || d.Kind == vcard.DetailPhone {
			p, err := newPersonCreateContactPoint(ContactAddressKind(d.Kind), PersonCreateContact{Value: d.Value})
			raw := d.Value
			local := !strings.HasPrefix(raw, "+") && !strings.HasPrefix(raw, "00") && !nanpPhone.MatchString(p.normalized)
			invalidPhone := d.Kind == vcard.DetailPhone && (local || strings.ContainsAny(raw, ",;#*") || !textimport.IsE164(p.normalized) || len(vcard.TelephoneParameters(d.URI)) != 0)
			if err != nil || invalidPhone || strings.ContainsRune(raw, 0) {
				run.drop(d.Kind, vcard.UnreadValue)
				continue
			}
			if first, repeated := seen[p.normalized]; repeated {
				run.dropRepeat(p, first, d)
				continue
			}
			seen[p.normalized] = d
			counts[p.kind]++
			if counts[p.kind] > MaxPersonCreateContacts {
				run.drop(d.Kind, vcard.UnreadValue)
				continue
			}
			c.points = append(c.points, p)
		}
		c.Details = append(c.Details, d)
	}
	return c
}

func invalidImportText(value string, limit int) bool {
	return strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) || utf8.RuneCountInString(value) > limit
}

// Group all holders of a shared address in the first transaction. A concurrent
// sync must never see just one spouse as the sole owner of a household phone.
func importBatches(run personImportRun, input []PersonImportEntryInput) ([][]importContact, map[string]bool) {
	contacts := make([]importContact, len(input))
	cards := make([]vcard.Contact, len(input))
	for i, in := range input {
		c := prepareImportContact(in, run)
		contacts[i] = c
		var keys []string
		for _, p := range c.points {
			keys = append(keys, p.normalized)
		}
		slices.Sort(keys)
		// Emails holds both kinds: a normalized phone never equals an email.
		cards[i] = vcard.Contact{FullName: c.result.Name + "\x00" + c.LinkedInURL + "\x00" + strings.Join(keys, "\x00"), Emails: keys}
	}
	shared := vcard.AmbiguousContactKeys(cards, func(c vcard.Contact) []string { return c.Emails })
	var first, rest []importContact
	for _, c := range contacts {
		if slices.ContainsFunc(c.points, func(p personCreateContactPoint) bool { return shared[p.normalized] }) {
			first = append(first, c)
		} else {
			rest = append(rest, c)
		}
	}
	var batches [][]importContact
	if len(first) > 0 {
		batches = append(batches, first)
	}
	return slices.AppendSeq(batches, slices.Chunk(rest, 100)), shared
}

type personImportRun struct {
	id          int64
	format, ref string
	hash        string
	created     map[int64]bool
	left        map[vcard.UnreadDetail]int
}

func (run personImportRun) drop(kind vcard.DetailKind, reason vcard.UnreadReason) {
	if kind == vcard.DetailFullName {
		kind = "name"
	}
	run.left[vcard.UnreadDetail{Property: string(kind), Reason: reason}]++
}

// dropRepeat counts what a repeated email or phone on one card carries that
// the first one, the copy that is kept, lacks.
func (run personImportRun) dropRepeat(p personCreateContactPoint, first, repeat vcard.CardDetail) {
	kept := PersonContactPoint{AddressKind: p.kind, NormalizedValue: p.normalized,
		Envelope: ValueEnvelope{TypeTokens: first.Types, TypeLabel: trimmedOrNil(&first.Label), Pref: first.Pref}}
	if !holdsImportMetadata(kept, p, ValueEnvelopeInput{TypeTokens: repeat.Types, TypeLabel: trimmedOrNil(&repeat.Label), Pref: repeat.Pref}) {
		run.drop(repeat.Kind, vcard.UnreadMetadata)
	}
}

func (run personImportRun) counts() []PersonImportLeftOut {
	var out []PersonImportLeftOut
	for k, n := range run.left {
		out = append(out, PersonImportLeftOut{k.Property, k.Reason, n})
	}
	slices.SortFunc(out, func(a, b PersonImportLeftOut) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Reason, b.Reason))
	})
	return out
}

var errImportPreview = errors.New("roll back person import preview")

func (s *Store) ImportPeopleContext(ctx context.Context, input PersonImportInput, preview bool) (*PersonImport, error) {
	run := personImportRun{format: input.Format, hash: input.ContentSHA256, created: map[int64]bool{}, left: map[vcard.UnreadDetail]int{}}
	for _, u := range input.Unread {
		run.left[u]++
	}
	batches, shared := importBatches(run, input.Entries)
	var err error
	var report *PersonImport
	write := func(batch []importContact, finish bool) error {
		return s.withPolicyAttributionTxContext(ctx, func(tx *loggedTx) error {
			if err := s.lockParticipantDirectoryMutationTxContext(ctx, tx); err != nil {
				return err
			}
			if run.id == 0 {
				if !preview && input.Receipt != "" {
					var id int64
					err := tx.QueryRowContext(ctx, `SELECT id FROM person_imports
 WHERE receipt=? AND finished_at IS NOT NULL ORDER BY id LIMIT 1`, input.Receipt).Scan(&id)
					if err == nil {
						report, err = personImportTx(ctx, tx, id)
						return err
					}
					if !errors.Is(err, sql.ErrNoRows) {
						return err
					}
				}
				if err := tx.QueryRowContext(ctx, `INSERT INTO person_imports(message_id,format,file_name,content_sha256,receipt,left_out)
 VALUES(?,?,?,?,?,'[]') RETURNING id`, input.MessageID, input.Format, input.FileName, run.hash, trimmedOrNil(&input.Receipt)).Scan(&run.id); err != nil {
					return err
				}
				run.ref = fmt.Sprintf("person-import:%d", run.id)
			}
			id := run.id
			if len(batch) > 0 {
				if err := s.importBatchTx(ctx, tx, run, batch, shared); err != nil {
					return err
				}
				leftOut, err := json.Marshal(run.counts())
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE person_imports SET left_out=? WHERE id=?`, string(leftOut), id); err != nil {
					return err
				}
			}
			if !finish {
				return nil
			}
			if _, err := s.matchSavedContactsTx(ctx, tx, true); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE person_import_entries SET outcome='with_history'
 WHERE import_id=? AND outcome='created' AND EXISTS (
 SELECT 1 FROM persons p JOIN person_participants pp ON pp.person_id=p.id
 WHERE p.vcard_uid=person_import_entries.person_uid AND (
 EXISTS (SELECT 1 FROM messages WHERE sender_id=pp.participant_id) OR
 EXISTS (SELECT 1 FROM message_recipients WHERE participant_id=pp.participant_id) OR
 EXISTS (SELECT 1 FROM conversation_participants WHERE participant_id=pp.participant_id)))`, id); err != nil {
				return err
			}
			// Keep the matched name as it was at save time, even if the person is renamed.
			if input.MessageID != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE person_import_entries SET name=COALESCE(
 (SELECT NULLIF(p.display_name,'') FROM persons p WHERE p.vcard_uid=person_import_entries.person_uid), name)
 WHERE import_id=? AND outcome='matched'`, id); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE person_imports SET finished_at=`+s.dialect.Now()+` WHERE id=?`, id); err != nil {
				return err
			}
			var err error
			report, err = personImportTx(ctx, tx, id)
			if err != nil {
				return err
			}
			if preview {
				report.ID = 0
				report.Status = "preview"
				for i := range report.Entries {
					report.Entries[i].PersonUID = ""
				}
				return errImportPreview
			}
			return nil
		})
	}
	if preview {
		err = write(slices.Concat(batches...), true)
		if errors.Is(err, errImportPreview) {
			return report, nil
		}
		return nil, err
	}
	for _, batch := range batches {
		if err := write(batch, false); err != nil {
			return nil, err
		}
		if report != nil {
			return report, nil
		}
		if s.personImportAfterBatchHook != nil {
			s.personImportAfterBatchHook()
		}
	}
	err = write(nil, true)
	return report, err
}

func (s *Store) importBatchTx(ctx context.Context, tx *loggedTx, run personImportRun, batch []importContact, shared map[string]bool) error {
	var refs []personfacts.OrganizationReference
	for _, c := range batch {
		for _, d := range c.Details {
			if d.Job != nil {
				refs = append(refs, personfacts.OrganizationReference{Name: d.Job.Organization})
			}
		}
	}
	if len(refs) > 0 {
		if err := s.lockAttributeDefinitionCatalogTx(ctx, tx, false); err != nil {
			return err
		}
		if err := s.lockPersonFactOrganizationTableForReferencesTx(ctx, tx, refs); err != nil {
			return err
		}
	}
	var formatted serviceFormattedContactOwners
	changed := false
	for _, c := range batch {
		if c.result.Outcome == "" {
			if err := s.loadSaved(ctx, tx, &formatted, c.points); err != nil {
				return err
			}
			updated, err := s.importContactTx(ctx, tx, &c, run, shared, formatted)
			if err != nil {
				return fmt.Errorf("import contact %d: %w", c.Ordinal, err)
			}
			changed = changed || updated
		}
		r := c.result
		if _, err := tx.ExecContext(ctx, `INSERT INTO person_import_entries(import_id,ordinal,name,outcome,person_uid,error)
 VALUES(?,?,?,?,?,?)`, run.id, c.Ordinal, r.Name, r.Outcome, trimmedOrNil(&r.PersonUID), r.Error); err != nil {
			return err
		}
	}
	if changed {
		if err := s.bumpPersonDisplayNameRevisionContext(ctx, tx); err != nil {
			return err
		}
		_, err := s.bumpIdentityRevisionContext(ctx, tx)
		return err
	}
	return nil
}

const previousImportOwnerSQL = `SELECT p.id FROM person_import_entries e
 JOIN person_imports i ON i.id=e.import_id
 LEFT JOIN person_uid_aliases a ON a.retired_uid=e.person_uid
 JOIN persons p ON p.vcard_uid=e.person_uid OR p.id=a.surviving_person_id
 WHERE i.content_sha256=? AND i.format=? AND e.ordinal=? ORDER BY i.id DESC LIMIT 1`

func previousImportOwner(ctx context.Context, tx *loggedTx, run personImportRun, ordinal int) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, previousImportOwnerSQL, run.hash, run.format, ordinal).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Store) importContactTx(ctx context.Context, tx *loggedTx, c *importContact, run personImportRun, shared map[string]bool, formatted serviceFormattedContactOwners) (bool, error) {
	previous, err := previousImportOwner(ctx, tx, run, c.Ordinal)
	if err != nil {
		return false, err
	}
	matches, err := s.collectPersonContactMatchesTx(ctx, tx, c.points, formatted, true)
	if err != nil {
		return false, err
	}
	var members, owners []int64
	if c.LinkedInURL != "" {
		pid, found, err := participantIdentifierTargetTx(ctx, tx, "linkedin", c.LinkedInURL)
		if err != nil {
			return false, err
		}
		if found {
			members, err = s.linkedMembersTx(ctx, tx, pid)
			if err != nil {
				return false, err
			}
			owners, err = personIDsForParticipantsTx(ctx, tx, members)
			if err != nil {
				return false, err
			}
			if len(owners) == 0 {
				matches.participants[members[0]] = true
			}
			for _, owner := range owners {
				matches.people[owner] = true
			}
		}
	}
	id, unique := importOwner(previous, matches, owners, shared, run.created)
	fresh := id == 0
	review := len(matches.people) > 0 && id == 0
	if previous != 0 && id == 0 {
		id = previous
		fresh = false
	}
	var name string
	if fresh {
		c.result.Outcome = "created"
		c.result.PersonUID, err = newVCardUID()
		if err != nil {
			return false, err
		}
		name = c.result.Name
		if err := tx.QueryRowContext(ctx, `INSERT INTO persons(vcard_uid,display_name) VALUES(?,?) RETURNING id`, c.result.PersonUID, name).Scan(&id); err != nil {
			return false, err
		}
		run.created[id] = true
	} else {
		c.result.Outcome = "matched"
		if err := tx.QueryRowContext(ctx, `SELECT vcard_uid,COALESCE(display_name,'') FROM persons WHERE id=?`, id).Scan(&c.result.PersonUID, &name); err != nil {
			return false, err
		}
	}
	if review {
		if err := s.importReviewTx(ctx, tx, &c.result, id, c.LinkedInURL, run, matches); err != nil {
			return false, err
		}
		if !fresh {
			return false, nil
		}
	} else if len(matches.people) == 0 && len(matches.participants) > 1 {
		if err := s.importSenderPairsTx(ctx, tx, &c.result, run, matches); err != nil {
			return false, err
		}
	}
	if !fresh && !unique {
		return false, nil
	}
	changed, err := s.writeImportDetailsTx(ctx, tx, id, name, c, run, matches.basis, fresh)
	if err != nil {
		return false, err
	}
	if c.LinkedInURL != "" && len(owners) == 0 {
		if len(members) == 0 {
			pid, err := s.ensureParticipantByIdentifierTx(ctx, tx, "linkedin", c.LinkedInURL, c.result.Name)
			if err != nil {
				return false, err
			}
			members = []int64{pid}
		}
		held, err := importPairOutsideTx(ctx, tx, members)
		if err != nil {
			return false, err
		}
		if held {
			run.drop("social profile", "ambiguous")
			return changed, nil
		}
		inserted, err := s.bindPersonParticipantsTx(ctx, tx, id, members)
		if err != nil {
			return false, err
		}
		if inserted {
			return true, s.finishAutomaticMemberChangesTx(ctx, tx, cardDAVPersonSet{id: {}})
		}
	}
	return changed, nil
}

// A shared number can corroborate a private address but cannot choose
// between its holders. A receipt can identify a repeat, never authorize edits.
func importOwner(previous int64, m *personCreateMatches, profile []int64, shared map[string]bool, created map[int64]bool) (int64, bool) {
	holders := map[string]map[int64]bool{}
	hold := func(value string, id int64) {
		if holders[value] == nil {
			holders[value] = map[int64]bool{}
		}
		holders[value][id] = true
	}
	for _, id := range profile {
		hold("linkedin", id)
	}
	for _, b := range m.basis {
		if b.PersonID == nil || shared[b.Value] && created[*b.PersonID] {
			continue
		}
		hold(b.Value, *b.PersonID)
	}
	id := previous
	unique := false
	for value, ids := range holders {
		if len(ids) == 1 && !shared[value] {
			unique = true
			if id == 0 {
				for owner := range ids {
					id = owner
				}
			}
		}
	}
	for _, ids := range holders {
		if !ids[id] {
			return 0, false
		}
	}
	return id, unique
}

const importAddressExistsSQL = `SELECT EXISTS(
 SELECT 1 FROM person_addresses
 WHERE person_id=? AND active_until IS NULL AND superseded_at IS NULL
 AND (original_value=? OR (
  COALESCE(post_office_box,'')=? AND COALESCE(extended_address,'')=?
  AND COALESCE(street_address,'')=? AND COALESCE(locality,'')=?
  AND COALESCE(region,'')=? AND COALESCE(postal_code,'')=? AND COALESCE(country_name,'')=?)))`

func (s *Store) writeImportDetailsTx(ctx context.Context, tx *loggedTx, id int64, name string, c *importContact, run personImportRun, basis []PersonMatchBasis, fresh bool) (bool, error) {
	changed := fresh
	write := func() error {
		if strings.TrimSpace(name) == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE persons SET display_name=?,display_name_source_name_id=NULL WHERE id=?`, c.result.Name, id); err != nil {
				return err
			}
			changed = true
		} else if name != c.result.Name {
			run.drop(vcard.DetailFullName, "kept")
		}
		for _, d := range c.Details {
			env := ValueEnvelopeInput{Source: ProvenanceVCardImport, SourceRef: &run.ref, TypeTokens: d.Types, TypeLabel: trimmedOrNil(&d.Label), Pref: d.Pref}
			if strings.ContainsRune(d.Label, 0) {
				run.drop(d.Kind, vcard.UnreadMetadata)
				env.TypeLabel = nil
			}
			switch d.Kind {
			case vcard.DetailFullName:
				if d.Value != c.result.Name && d.Value != name {
					run.drop(d.Kind, "kept")
				}
				continue
			case vcard.DetailEmail, vcard.DetailPhone:
				p := c.points[0]
				c.points = c.points[1:]
				added, err := s.addMissingImportPointTx(ctx, tx, id, p, env, basis, run)
				if err != nil {
					return err
				}
				if !added {
					continue
				}
			case vcard.DetailAddress:
				if invalidImportText(d.Value, MaxPersonCreateAddressLength) {
					run.drop(d.Kind, vcard.UnreadValue)
					continue
				}
				a := d.Address
				var exists bool
				if err := tx.QueryRowContext(ctx, importAddressExistsSQL, id, d.Value, a[0], a[1], a[2], a[3], a[4], a[5], a[6]).Scan(&exists); err != nil {
					return err
				}
				if exists {
					continue
				}
				if _, err := s.addPersonAddressTx(ctx, tx, id, PersonAddressInput{AddressKind: PersonAddressPostal, OriginalValue: d.Value, Envelope: env,
					PostOfficeBox: trimmedOrNil(&a[0]), ExtendedAddress: trimmedOrNil(&a[1]),
					StreetAddress: trimmedOrNil(&a[2]), Locality: trimmedOrNil(&a[3]),
					Region: trimmedOrNil(&a[4]), PostalCode: trimmedOrNil(&a[5]), CountryName: trimmedOrNil(&a[6])}); err != nil {
					return err
				}
			case vcard.DetailJob:
				if invalidImportText(d.Job.Organization, MaxPersonCreateOrgLength) || d.Job.Title != "" && invalidImportText(d.Job.Title, MaxPersonCreateTitleLength) {
					run.drop(d.Kind, vcard.UnreadValue)
					continue
				}
				var same bool
				err := tx.QueryRowContext(ctx, `SELECT o.name=? AND COALESCE(e.title,'')=? AS same
 FROM employments e JOIN organizations o ON o.id=e.organization_id
 WHERE e.person_id=? AND e.is_current ORDER BY same DESC LIMIT 1`, d.Job.Organization, d.Job.Title, id).Scan(&same)
				if err == nil {
					if !same {
						run.drop(d.Kind, "kept")
					}
					continue
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				saved, err := s.createPersonEmploymentTx(ctx, tx, id, d.Job.Organization, d.Job.Title, env.Source, standaloneValueOptions{sourceRef: &run.ref, skipAmbiguousOrg: true})
				if err != nil {
					return err
				}
				if !saved {
					run.drop(d.Kind, "ambiguous")
					continue
				}
			case vcard.DetailNote:
				if invalidImportText(d.Value, MaxPersonCreateNoteLength) {
					run.drop(d.Kind, vcard.UnreadValue)
					continue
				}
				def, err := s.getAttributeDefinitionByUniversalIDTx(ctx, tx, AttributeUniversalIDNotes)
				if err != nil {
					return err
				}
				current, found, err := s.currentPersonAttributeValueTx(ctx, tx, id, def.ID, 0)
				if err != nil {
					return err
				}
				if found {
					if stringValue(current.Value.Text) != d.Value {
						run.drop(d.Kind, "kept")
					}
					continue
				}
				now := time.Now().UTC()
				if _, err := s.setPersonAttributeValueTx(ctx, tx, *def, PersonAttributeValueInput{PersonID: id, DefinitionSlug: def.Slug, Value: AttributeValue{Type: AttributeValueText, Text: &d.Value}, Source: env.Source, SourceRef: env.SourceRef}, now, now); err != nil {
					return err
				}
			default:
				run.drop(d.Kind, vcard.UnreadUnsupported)
				continue
			}
			changed = true
		}
		return nil
	}
	if fresh {
		return true, write()
	}
	if err := s.reviewInferenceExportChangesTx(ctx, tx, id, write); err != nil || !changed {
		return false, err
	}
	if err := s.bumpPersonRevisionsTx(ctx, tx, id); err != nil {
		return false, err
	}
	return true, s.invalidatePersonEnrichmentIdentitiesAfterRevisionTx(ctx, tx, id)
}

// addMissingImportPointTx adds an email or phone the person lacks. A saved one
// is never edited, so types, a label or a preferred mark it doesn't already
// hold are counted as left out.
func (s *Store) addMissingImportPointTx(ctx context.Context, tx *loggedTx, id int64, p personCreateContactPoint, env ValueEnvelopeInput, basis []PersonMatchBasis, run personImportRun) (bool, error) {
	if !slices.ContainsFunc(basis, func(m PersonMatchBasis) bool {
		return m.PersonID != nil && *m.PersonID == id && m.Matched == "contact_point" && m.Value == p.normalized
	}) {
		_, err := s.addPersonContactPointTx(ctx, tx, id, PersonContactPointInput{AddressKind: p.kind, OriginalValue: p.value, Envelope: env})
		return err == nil, err
	}
	saved, err := s.listPersonContactPointsTx(ctx, tx, id, true)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(saved, func(v PersonContactPoint) bool { return holdsImportMetadata(v, p, env) }) {
		run.drop(vcard.DetailKind(p.kind), vcard.UnreadMetadata)
	}
	return false, nil
}

func holdsImportMetadata(v PersonContactPoint, p personCreateContactPoint, env ValueEnvelopeInput) bool {
	// A service may keep the value as typed, so match it as the lookup does.
	typed, err := NormalizeServiceValue(nil, p.kind, v.OriginalValue)
	if v.AddressKind != p.kind || v.NormalizedValue != p.normalized && (err != nil || typed != p.normalized) {
		return false
	}
	saved := v.Envelope
	if env.TypeLabel != nil && (saved.TypeLabel == nil || *saved.TypeLabel != *env.TypeLabel) {
		return false
	}
	if env.Pref != nil && (saved.Pref == nil || *saved.Pref != *env.Pref) {
		return false
	}
	return !slices.ContainsFunc(env.TypeTokens, func(want string) bool {
		return !slices.ContainsFunc(saved.TypeTokens, func(have string) bool { return strings.EqualFold(have, want) })
	})
}

// proposeImportPairTx records a possible match. A pair the user already decided
// comes back unchanged, so only an open one holds the entry for review.
func (s *Store) proposeImportPairTx(ctx context.Context, tx *loggedTx, result *PersonImportEntry, in IdentityMatchCandidateInput, kind IdentityMatchEndpointKind, left, right int64) (int64, error) {
	pair, _, err := s.upsertIdentityMatchCandidateTx(ctx, tx, in, kind, left, kind, right, nil, false)
	if err != nil {
		return 0, err
	}
	if pair.State == IdentityMatchStateCandidate || pair.State == IdentityMatchStateConflict {
		result.Outcome = "review"
	}
	return pair.ID, nil
}

func (s *Store) importSenderPairsTx(ctx context.Context, tx *loggedTx, result *PersonImportEntry, run personImportRun, m *personCreateMatches) error {
	ids := slices.Sorted(maps.Keys(m.participants))
	point := m.basis[0]
	in := IdentityMatchCandidateInput{Basis: IdentityMatchBasis(point.Kind), NormalizedValue: &point.Value, State: IdentityMatchStateCandidate, Source: ProvenanceVCardImport, SourceRef: &run.ref}
	for _, other := range ids[1:] {
		pairID, err := s.proposeImportPairTx(ctx, tx, result, in, IdentityMatchParticipant, ids[0], other)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity_match_evidence(candidate_id,evidence_kind,evidence_ref,source) VALUES(?,'person_import',?,?)`, pairID, run.ref, in.Source); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) importReviewTx(ctx context.Context, tx *loggedTx, result *PersonImportEntry, id int64, profile string, run personImportRun, matches *personCreateMatches) error {
	kept := map[string]bool{}
	for _, owner := range slices.Sorted(maps.Keys(matches.people)) {
		basis, value := IdentityMatchStableProviderID, profile
		for _, m := range matches.basis {
			if m.PersonID != nil && *m.PersonID == owner {
				basis, value = IdentityMatchBasis(m.Kind), m.Value
				break
			}
		}
		if owner == id || run.created[owner] && kept[value] {
			continue
		}
		kept[value] = kept[value] || run.created[owner]
		in := IdentityMatchCandidateInput{Basis: basis, NormalizedValue: &value, State: IdentityMatchStateCandidate, Source: ProvenanceVCardImport, SourceRef: &run.ref}
		if _, err := s.proposeImportPairTx(ctx, tx, result, in, IdentityMatchPerson, min(owner, id), max(owner, id)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetPersonImportContext(ctx context.Context, id int64) (*PersonImport, error) {
	var report *PersonImport
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		var err error
		report, err = personImportTx(ctx, tx, id)
		return err
	})
	return report, err
}

func (s *Store) ListPersonImportsContext(ctx context.Context) ([]PersonImport, error) {
	var reports []PersonImport
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		var err error
		reports, err = personImportReportsTx(ctx, tx, 0)
		return err
	})
	return reports, err
}

func personImportReportsTx(ctx context.Context, tx *loggedTx, id int64) ([]PersonImport, error) {
	where := "ORDER BY id DESC LIMIT 20"
	var args []any
	if id != 0 {
		where = "WHERE id=?"
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `WITH recent AS (SELECT * FROM person_imports `+where+`),
 counts AS (SELECT import_id,outcome,COUNT(*) AS total FROM person_import_entries
 WHERE import_id IN (SELECT id FROM recent) GROUP BY import_id,outcome)
 SELECT i.id,(SELECT m.id FROM messages m WHERE m.id=i.message_id AND `+LiveMessagesWhere("m", false)+`),
 i.format,i.file_name,i.created_at,i.finished_at,i.left_out,c.outcome,c.total
 FROM recent i JOIN counts c ON c.import_id=i.id ORDER BY i.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var reports []PersonImport
	for rows.Next() {
		var r PersonImport
		var leftOut, outcome string
		var n int
		if err := rows.Scan(&r.ID, &r.MessageID, &r.Format, &r.FileName, &r.CreatedAt, &r.FinishedAt, &leftOut, &outcome, &n); err != nil {
			return nil, err
		}
		if len(reports) == 0 || reports[len(reports)-1].ID != r.ID {
			r.Status = "complete"
			if r.FinishedAt == nil {
				r.Status = "interrupted"
			}
			if err := json.Unmarshal([]byte(leftOut), &r.LeftOut); err != nil {
				return nil, err
			}
			reports = append(reports, r)
		}
		counts := &reports[len(reports)-1].Counts
		switch outcome {
		case "created":
			counts.Created = n
		case "matched":
			counts.Matched = n
		case "with_history":
			counts.WithHistory = n
		case "review":
			counts.Review = n
		case "failed":
			counts.Failed = n
		case "skipped":
			counts.Skipped = n
		}
	}
	return reports, rows.Err()
}

func personImportTx(ctx context.Context, tx *loggedTx, id int64) (*PersonImport, error) {
	reports, err := personImportReportsTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if id <= 0 || len(reports) == 0 {
		return nil, sql.ErrNoRows
	}
	r := &reports[0]
	rows, err := tx.QueryContext(ctx, `SELECT ordinal,name,outcome,COALESCE(person_uid,''),error
 FROM person_import_entries e JOIN person_imports i ON i.id=e.import_id
 WHERE e.import_id=? AND (i.message_id IS NOT NULL OR outcome IN ('with_history','review','failed','skipped')) ORDER BY ordinal`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e PersonImportEntry
		if err := rows.Scan(&e.Ordinal, &e.Name, &e.Outcome, &e.PersonUID, &e.Error); err != nil {
			return nil, err
		}
		r.Entries = append(r.Entries, e)
	}
	return r, rows.Err()
}
