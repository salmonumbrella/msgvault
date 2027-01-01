package store

import (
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

	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/textimport"
	"go.kenn.io/msgvault/internal/vcard"
)

// PersonImportInput is a fully parsed file. No source bytes are retained.
type PersonImportInput struct {
	Format, FileName string
	Omitted          map[string]int
	Entries          []PersonImportEntryInput
}

type PersonImportEntryInput struct {
	Ordinal                        int
	ExternalKey, LinkedInURL, Skip string
	Person                         PersonCreateInput
	Addresses                      []string
}

type PersonImport struct {
	ID         int64               `json:"id,omitzero"`
	Format     string              `json:"format"`
	FileName   string              `json:"file_name"`
	Status     string              `json:"status" enum:"complete,interrupted,preview"`
	CreatedAt  time.Time           `json:"created_at"`
	FinishedAt *time.Time          `json:"finished_at,omitzero"`
	Counts     PersonImportCounts  `json:"counts"`
	Omitted    map[string]int      `json:"omitted"`
	Entries    []PersonImportEntry `json:"entries,omitempty"`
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
	Ordinal   int      `json:"ordinal"`
	Name      string   `json:"name"`
	Outcome   string   `json:"outcome"`
	PersonUID string   `json:"person_uid,omitzero"`
	Unapplied []string `json:"unapplied,omitempty"`
	Error     string   `json:"error,omitzero"`
}

type importContact struct {
	PersonImportEntryInput

	result PersonImportEntry
	points []personCreateContactPoint
}

// A bare number is accepted only when it has the North American shape.
var nanpPhone = regexp.MustCompile(`^\+1[2-9][0-9]{2}[2-9][0-9]{6}$`)

func prepareImportContact(in PersonImportEntryInput) importContact {
	c := importContact{PersonImportEntryInput: in, result: PersonImportEntry{Ordinal: in.Ordinal, Name: in.Person.Name}}
	if in.Skip != "" {
		c.result.Outcome = "skipped"
		c.result.Error = in.Skip
		return c
	}
	clean := func(kind ContactAddressKind, values []PersonCreateContact) []PersonCreateContact {
		var out []PersonCreateContact
		seen := map[string]bool{}
		for _, v := range values {
			if !personCreateContactTypePattern.MatchString(v.Type) {
				v.Type = ""
			}
			p, err := newPersonCreateContactPoint(kind, v)
			raw := strings.TrimSpace(v.Value)
			local := kind == ContactAddressPhone && !strings.HasPrefix(raw, "+") &&
				!strings.HasPrefix(raw, "00") && !nanpPhone.MatchString(p.normalized)
			// Pauses, waits and dialing codes are not part of the subscriber number.
			invalidPhone := kind == ContactAddressPhone && (strings.ContainsAny(raw, ",;#*") || !textimport.IsE164(p.normalized))
			if err != nil || local || invalidPhone {
				c.result.Unapplied = append(c.result.Unapplied, v.Value)
				continue
			}
			if !seen[p.normalized] {
				out = append(out, v)
				seen[p.normalized] = true
			}
		}
		return out
	}
	p := &c.Person
	p.Emails = clean(ContactAddressEmail, p.Emails)
	p.Phones = clean(ContactAddressPhone, p.Phones)
	var err error
	c.points, err = validatePersonCreateInput(*p)
	for _, addr := range c.Addresses {
		if utf8.RuneCountInString(addr) > MaxPersonCreateAddressLength {
			err = fmt.Errorf("%w: address exceeds %d characters", ErrPersonCreateInvalid, MaxPersonCreateAddressLength)
		}
	}
	if err != nil {
		c.result.Outcome = "failed"
		c.result.Error = err.Error()
		c.points = nil
	}
	return c
}

// Group all holders of a shared address in the first transaction. A concurrent
// sync must never see just one spouse as the sole owner of a household phone.
func importBatches(input []PersonImportEntryInput) ([][]importContact, map[string]bool) {
	contacts := make([]importContact, len(input))
	cards := make([]vcard.Contact, len(input))
	for i, in := range input {
		c := prepareImportContact(in)
		contacts[i] = c
		cards[i].FullName = c.Person.Name
		for _, p := range c.points {
			if p.kind == ContactAddressEmail {
				cards[i].Emails = append(cards[i].Emails, p.normalized)
			} else {
				cards[i].Phones = append(cards[i].Phones, p.normalized)
			}
		}
	}
	shared := vcard.AmbiguousContactKeys(cards, func(c vcard.Contact) []string { return slices.Concat(c.Emails, c.Phones) })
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
	omitted     map[string]int
}

var errImportPreview = errors.New("roll back person import preview")

func (s *Store) ImportPeopleContext(ctx context.Context, input PersonImportInput, preview bool) (*PersonImport, error) {
	batches, shared := importBatches(input.Entries)
	run := personImportRun{format: input.Format, omitted: map[string]int{}}
	maps.Copy(run.omitted, input.Omitted)
	var err error
	var report *PersonImport
	write := func(batch []importContact, finish bool) error {
		return s.withPolicyAttributionTxContext(ctx, func(tx *loggedTx) error {
			if err := s.lockParticipantDirectoryMutationTxContext(ctx, tx); err != nil {
				return err
			}
			if run.id == 0 {
				if err := tx.QueryRowContext(ctx, `INSERT INTO person_imports(format,file_name,omitted) VALUES(?,?,'{}') RETURNING id`, input.Format, input.FileName).Scan(&run.id); err != nil {
					return err
				}
				run.ref = fmt.Sprintf("person-import:%d", run.id)
			}
			id := run.id
			if len(batch) > 0 {
				if err := s.importBatchTx(ctx, tx, run, batch, shared); err != nil {
					return err
				}
				omitted, err := json.Marshal(run.omitted)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE person_imports SET omitted=? WHERE id=?`, string(omitted), id); err != nil {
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
		if s.personImportAfterBatchHook != nil {
			s.personImportAfterBatchHook()
		}
	}
	err = write(nil, true)
	return report, err
}

func (s *Store) importBatchTx(ctx context.Context, tx *loggedTx, run personImportRun, batch []importContact, shared map[string]bool) error {
	id := run.id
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
		unapplied, err := json.Marshal(r.Unapplied)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO person_import_entries(import_id,ordinal,external_key,name,outcome,person_uid,unapplied,error)
 VALUES(?,?,?,?,?,?,?,?)`, id, c.Ordinal, c.ExternalKey, r.Name, r.Outcome, trimmedOrNil(&r.PersonUID), string(unapplied), r.Error); err != nil {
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

func previousImportOwner(ctx context.Context, tx *loggedTx, format, key string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM person_import_entries e
 JOIN person_imports i ON i.id=e.import_id
 LEFT JOIN person_uid_aliases a ON a.retired_uid=e.person_uid
 JOIN persons p ON p.vcard_uid=e.person_uid OR p.id=a.surviving_person_id
 WHERE e.external_key=? AND i.format=? ORDER BY e.import_id DESC,e.ordinal DESC LIMIT 1`, key, format).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Store) importContactTx(ctx context.Context, tx *loggedTx, c *importContact, run personImportRun, shared map[string]bool, formatted serviceFormattedContactOwners) (bool, error) {
	ref := run.ref
	id, err := previousImportOwner(ctx, tx, run.format, c.ExternalKey)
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
			for _, owner := range owners {
				matches.people[owner] = true
			}
		}
	}
	if id == 0 && len(matches.people) == 1 {
		if len(owners) == 1 {
			id = owners[0]
		}
		for _, m := range matches.basis {
			if m.PersonID != nil && !shared[m.Value] {
				id = *m.PersonID
			}
		}
	}
	c.Person.Source = ProvenanceVCardImport
	changed := true
	if id != 0 {
		c.result.Outcome = "matched"
		if c.Person.Org != "" {
			run.omitted["ORG"]++
		}
		if c.Person.Title != "" {
			run.omitted["TITLE"]++
		}
		if c.Person.Note != "" {
			run.omitted["NOTE"]++
		}
		if len(c.Addresses) > 0 {
			run.omitted["ADR"] += len(c.Addresses)
		}
		changed, err = s.extendImportedPersonTx(ctx, tx, id, c, ref, matches.basis)
		if err != nil {
			return false, err
		}
	} else {
		c.result.Outcome = "created"
		id, err = s.createImportedPersonTx(ctx, tx, c, run)
		if err != nil {
			return false, err
		}
		if len(matches.people) > 0 {
			c.result.Outcome = "review"
			if c.LinkedInURL != "" {
				c.result.Unapplied = append(c.result.Unapplied, c.LinkedInURL)
			}
			return true, s.importReviewTx(ctx, tx, id, c.LinkedInURL, run, matches)
		}
	}
	if c.LinkedInURL != "" && len(owners) == 0 {
		if len(members) == 0 {
			pid, err := s.ensureParticipantByIdentifierTx(ctx, tx, "linkedin", c.LinkedInURL, c.Person.Name)
			if err != nil {
				return false, err
			}
			members = []int64{pid}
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

func (s *Store) createImportedPersonTx(ctx context.Context, tx *loggedTx, c *importContact, run personImportRun) (int64, error) {
	ref := run.ref
	uid, err := newVCardUID()
	if err != nil {
		return 0, err
	}
	c.result.PersonUID = uid
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO persons(vcard_uid,display_name) VALUES(?,?) RETURNING id`, uid, c.Person.Name).Scan(&id); err != nil {
		return 0, err
	}
	opts := standaloneValueOptions{sourceRef: &ref, omitted: run.omitted}
	if err := s.addStandalonePersonValuesTx(ctx, tx, id, c.Person, c.points, opts); err != nil {
		return 0, err
	}
	for _, addr := range c.Addresses {
		if _, err := s.addPersonAddressTx(ctx, tx, id, PersonAddressInput{AddressKind: PersonAddressPostal, StreetAddress: &addr, OriginalValue: addr, Envelope: ValueEnvelopeInput{Source: ProvenanceVCardImport, SourceRef: &ref}}); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (s *Store) extendImportedPersonTx(ctx context.Context, tx *loggedTx, id int64, c *importContact, ref string, basis []PersonMatchBasis) (bool, error) {
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT vcard_uid,COALESCE(display_name,'') FROM persons WHERE id=?`, id).Scan(&c.result.PersonUID, &name); err != nil {
		return false, err
	}
	var add []personCreateContactPoint
	for _, p := range c.points {
		held, other := false, false
		for _, m := range basis {
			if m.PersonID == nil || m.Kind != p.kind || m.Value != p.normalized {
				continue
			}
			if *m.PersonID != id {
				other = true
			} else if m.Matched == "contact_point" {
				held = true
			}
		}
		if !held && other {
			c.result.Unapplied = append(c.result.Unapplied, p.value)
		}
		if !held && !other {
			add = append(add, p)
		}
	}
	if len(add) == 0 && strings.TrimSpace(name) != "" {
		return false, nil
	}
	if err := s.bumpPersonRevisionsTx(ctx, tx, id); err != nil {
		return false, err
	}
	err := s.reviewInferenceExportChangesTx(ctx, tx, id, func() error {
		if strings.TrimSpace(name) == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE persons SET display_name=?,display_name_source_name_id=NULL WHERE id=?`, c.Person.Name, id); err != nil {
				return err
			}
		}
		return s.addStandalonePersonValuesTx(ctx, tx, id, PersonCreateInput{Source: ProvenanceVCardImport}, add, standaloneValueOptions{sourceRef: &ref, skipName: true})
	})
	if err != nil {
		return false, err
	}
	return true, s.invalidatePersonEnrichmentIdentitiesAfterRevisionTx(ctx, tx, id)
}

func (s *Store) importReviewTx(ctx context.Context, tx *loggedTx, id int64, profile string, run personImportRun, matches *personCreateMatches) error {
	ref := run.ref
	// Keep every pre-existing owner, but only the first new holder of a shared number or email.
	if len(matches.people) > 1 {
		created, err := dbcore.QueryIDs(ctx, tx, nil, `SELECT p.id FROM person_import_entries e
 JOIN persons p ON p.vcard_uid=e.person_uid
 WHERE e.import_id=? AND e.outcome IN ('created','review') ORDER BY p.id`, run.id)
		if err != nil {
			return err
		}
		kept := false
		for _, owner := range created {
			if !matches.people[owner] {
				continue
			}
			if kept {
				delete(matches.people, owner)
			}
			kept = true
		}
	}
	for owner := range matches.people {
		basis, value := IdentityMatchStableProviderID, profile
		for _, m := range matches.basis {
			if m.PersonID != nil && *m.PersonID == owner {
				basis, value = IdentityMatchBasis(m.Kind), m.Value
				break
			}
		}
		in := IdentityMatchCandidateInput{Basis: basis, NormalizedValue: &value, State: IdentityMatchStateCandidate, Source: ProvenanceVCardImport, SourceRef: &ref}
		if _, _, err := s.upsertIdentityMatchCandidateTx(ctx, tx, in, IdentityMatchPerson, min(owner, id), IdentityMatchPerson, max(owner, id), nil, false); err != nil {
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
 SELECT i.id,i.format,i.file_name,i.created_at,i.finished_at,i.omitted,c.outcome,c.total
 FROM recent i JOIN counts c ON c.import_id=i.id ORDER BY i.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var reports []PersonImport
	for rows.Next() {
		var r PersonImport
		var omitted, outcome string
		var n int
		if err := rows.Scan(&r.ID, &r.Format, &r.FileName, &r.CreatedAt, &r.FinishedAt, &omitted, &outcome, &n); err != nil {
			return nil, err
		}
		if len(reports) == 0 || reports[len(reports)-1].ID != r.ID {
			r.Status = "complete"
			if r.FinishedAt == nil {
				r.Status = "interrupted"
			}
			if err := json.Unmarshal([]byte(omitted), &r.Omitted); err != nil {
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
	rows, err := tx.QueryContext(ctx, `SELECT ordinal,name,outcome,COALESCE(person_uid,''),unapplied,error
 FROM person_import_entries WHERE import_id=? AND (outcome IN ('with_history','review','failed','skipped') OR unapplied<>'[]') ORDER BY ordinal`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e PersonImportEntry
		var unapplied string
		if err := rows.Scan(&e.Ordinal, &e.Name, &e.Outcome, &e.PersonUID, &unapplied, &e.Error); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(unapplied), &e.Unapplied); err != nil {
			return nil, err
		}
		r.Entries = append(r.Entries, e)
	}
	return r, rows.Err()
}
