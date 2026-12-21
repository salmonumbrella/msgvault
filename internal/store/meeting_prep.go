package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/gcal/gcalmodel"
	"go.kenn.io/msgvault/internal/mime"
)

const unknownRSVP = "unknown"

// MeetingPrep selects saved profiles without reading the cards themselves.
type MeetingPrep struct {
	Ref           string                `json:"ref"`
	Subject       string                `json:"subject"`
	Decision      string                `json:"decision"`
	Skipped       string                `json:"skipped"`
	Warnings      []string              `json:"warnings"`
	Excluded      MeetingPrepExclusions `json:"excluded"`
	External      []MeetingGuest        `json:"external"`
	Internal      []MeetingGuest        `json:"internal"`
	InternalCount int                   `json:"internal_count"`
	CardRefs      []string              `json:"card_refs"`
	Overflow      int                   `json:"overflow"`
}

type MeetingPrepExclusions struct {
	Owners           int `json:"owners"`
	Rooms            int `json:"rooms"`
	MissingAddresses int `json:"missing_addresses"`
	DeclinedGuests   int `json:"declined_guests"`
	Duplicates       int `json:"duplicates"`
}

type MeetingGuest struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	RSVP        string `json:"rsvp"`
	Role        string `json:"role"`
	Match       string `json:"match"`
	Selection   int    `json:"selection"`
}

// PrepareMeetingContext evaluates one visible occurrence and all identities
// against the same archive snapshot.
func (s *Store) PrepareMeetingContext(ctx context.Context, ref string, includeInternal bool) (MeetingPrep, error) {
	ctx, release, err := s.BeginReadSnapshotContext(ctx)
	if err != nil {
		return MeetingPrep{}, err
	}
	defer release()
	// Resolution and expansion may visit the same calendar several times.
	configs := make(map[int64]calendarSourceConfig)
	ctx = context.WithValue(ctx, meetingSourceConfigsKey{}, configs)
	occ, err := s.calendarOccurrence(ctx, ref, true)
	if err != nil {
		return MeetingPrep{}, err
	}
	result := MeetingPrep{Ref: occ.Ref, Subject: occ.Subject, Decision: "skipped"}
	if occ.Status == calendarCancelledStatus {
		result.Skipped = "cancelled"
		return result, nil
	}
	if occ.AllDay {
		result.Skipped = "all_day"
		return result, nil
	}
	var format string
	const query = `SELECT COALESCE(raw_format, '') FROM message_raw WHERE message_id = ?`
	if err := s.db.QueryRowContext(ctx, query, occ.MessageID).Scan(&format); err != nil {
		return MeetingPrep{}, fmt.Errorf("read calendar format: %w", err)
	}
	if format == rawFormatICS && slices.ContainsFunc(occ.Attendees, func(a calevent.Attendee) bool {
		return a.RSVP == "needs_action"
	}) {
		raw, err := s.meetingPrepRaw(ctx, occ.MessageID)
		if err != nil {
			return MeetingPrep{}, err
		}
		occ.Attendees, err = calevent.ICSBriefAttendees(raw, occ.row.Event.CalendarTimeZone)
		if err != nil {
			return MeetingPrep{}, err
		}
	}
	reply := unknownRSVP
	if format == calevent.MSGraphRawFormat {
		raw, err := s.meetingPrepRaw(ctx, occ.MessageID)
		if err != nil {
			return MeetingPrep{}, err
		}
		allDay, response, err := calevent.GraphBriefEvidence(raw)
		if err != nil {
			return MeetingPrep{}, err
		}
		if allDay == nil {
			result.Warnings = append(result.Warnings, "unknown_all_day")
		}
		reply = response
		if reply == "declined" {
			result.Skipped = "declined_by_owner"
			return result, nil
		}
	}
	return s.prepareAttendees(ctx, result, occ.Attendees, format, configs[occ.SourceID], reply, includeInternal)
}

func (s *Store) prepareAttendees(ctx context.Context, result MeetingPrep, attendees []calevent.Attendee, format string, source calendarSourceConfig, reply string, includeInternal bool) (MeetingPrep, error) {
	identities, err := s.identityAddresses(ctx, "SELECT address FROM account_identities")
	if err != nil {
		return MeetingPrep{}, err
	}
	addresses, domains := map[string]bool{}, map[string]bool{}
	for addr := range identities {
		email := calevent.NormalizeEmail(addr)
		if email != "" {
			addresses[email] = true
		}
		if looksLikeEmail(email) {
			domains[mime.ExtractDomain(email)] = true
		}
	}
	// Google self identifies the calendar copy, which can be a subscription.
	useSelf := format == calevent.MSGraphRawFormat || len(domains) == 0
	fallbackSelf := false
	if format == gcalmodel.RawFormat {
		useSelf = source.Primary || source.CalendarID == "primary"
		fallbackSelf = !useSelf && source.CalendarID == "" && slices.ContainsFunc(attendees, func(a calevent.Attendee) bool {
			return a.IsCopySelf
		})
	}
	for _, a := range attendees {
		isSelf := useSelf && a.IsCopySelf
		isOrganizer := reply == "organizer" && a.Role == "organizer"
		if !isSelf && !isOrganizer {
			continue
		}
		if email := calevent.NormalizeEmail(a.Email); email != "" {
			addresses[email] = true
		}
	}
	knownOwner := func(a calevent.Attendee) bool {
		return (useSelf && a.IsCopySelf) || addresses[calevent.NormalizeEmail(a.Email)]
	}
	var excluded MeetingPrepExclusions
	candidates, matches := excluded.guestCandidates(attendees, knownOwner)
	owners, err := s.meetingGuestMatches(ctx, matches, addresses)
	if err != nil {
		return MeetingPrep{}, err
	}
	isOwner := func(a calevent.Attendee) bool {
		return knownOwner(a) || owners.ownsMatch(matches[calevent.NormalizeEmail(a.Email)])
	}
	if reply == unknownRSVP {
		reply = ownerResponse(attendees, isOwner)
		// Without calendar metadata, trust a copy only when no confirmed
		// owner (including a linked alias) supplied a response.
		if reply == unknownRSVP && fallbackSelf {
			useSelf = true
			for _, a := range attendees {
				if email := calevent.NormalizeEmail(a.Email); a.IsCopySelf && email != "" {
					addresses[email] = true
					owners.addOwnerMatch(matches[email])
				}
			}
			excluded = MeetingPrepExclusions{}
			candidates, _ = excluded.guestCandidates(attendees, knownOwner)
			reply = ownerResponse(attendees, isOwner)
		}
		if reply == "declined" {
			result.Skipped = "declined_by_owner"
			return result, nil
		}
	}
	result.Excluded = excluded
	guests := result.eligibleGuests(candidates, owners, matches)
	if reply == unknownRSVP {
		result.Warnings = append(result.Warnings, "unknown_owner_response")
	}
	result.selectCards(guests, domains, matches, includeInternal)
	if err := s.fillInternalGuestNames(ctx, result.Internal, matches); err != nil {
		return MeetingPrep{}, err
	}
	return result, nil
}

// Selection has already deduplicated saved people, including overflow guests.
func (s *Store) fillInternalGuestNames(ctx context.Context, guests []MeetingGuest, matches map[string]*personCreateMatches) error {
	saved, observed := map[int64]*MeetingGuest{}, map[int64]*MeetingGuest{}
	for i := range guests {
		g := &guests[i]
		if g.DisplayName != "" {
			continue
		}
		switch g.Match {
		case "observed_only":
			for id := range matches[g.Email].participants {
				observed[id] = g
			}
		case "saved":
			for id := range matches[g.Email].people {
				saved[id] = g
			}
		}
	}
	fill := func(missing map[int64]*MeetingGuest, query string) error {
		return queryInChunksContext(ctx, s.db, slices.Sorted(maps.Keys(missing)), nil, query, func(rows *loggedRows) error {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			missing[id].DisplayName = name
			return nil
		})
	}
	if err := fill(saved, `SELECT id, COALESCE(display_name, '') FROM persons WHERE id IN (%s)`); err != nil {
		return err
	}
	return fill(observed, `SELECT id, COALESCE(display_name, '') FROM participants WHERE id IN (%s)`)
}

func (r *MeetingPrep) eligibleGuests(candidates []calevent.Attendee, owners loopOwners, matches map[string]*personCreateMatches) []MeetingGuest {
	var guests []MeetingGuest
	for _, a := range candidates {
		email := a.Email
		if owners.ownsMatch(matches[email]) {
			r.Excluded.Owners++
			continue
		}
		guests = append(guests, MeetingGuest{Email: email, DisplayName: a.DisplayName, Role: a.Role, RSVP: a.RSVP})
	}
	return guests
}

func (s *Store) meetingPrepRaw(ctx context.Context, id int64) ([]byte, error) {
	var raw []byte
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		var err error
		_, raw, err = s.loadMeetingRaw(ctx, tx, id)
		return err
	})
	return raw, err
}

// A known reply from the owner's calendar copy takes precedence over
// other aliases. Within each tier a decline wins regardless of row order.
func ownerResponse(attendees []calevent.Attendee, isOwner func(calevent.Attendee) bool) string {
	for _, self := range []bool{true, false} {
		reply := unknownRSVP
		for _, a := range attendees {
			if a.IsCopySelf != self || a.RSVP == "" || a.RSVP == unknownRSVP || !isOwner(a) {
				continue
			}
			if a.RSVP == "declined" {
				return a.RSVP
			}
			reply = a.RSVP
		}
		if reply != unknownRSVP {
			return reply
		}
	}
	return unknownRSVP
}

// A self address may have a saved profile without an account participant.
func (o loopOwners) addOwnerMatch(m *personCreateMatches) {
	if m == nil || len(m.people)+len(m.participants) != 1 {
		return
	}
	for id := range m.people {
		o.persons[id] = struct{}{}
	}
	for id := range m.participants {
		o.participants[id] = struct{}{}
	}
}

func (o loopOwners) ownsMatch(m *personCreateMatches) bool {
	if m == nil || len(m.people)+len(m.participants) != 1 {
		return false
	}
	for id := range m.people {
		if _, ok := o.persons[id]; ok {
			return true
		}
	}
	for id := range m.participants {
		if _, ok := o.participants[id]; ok {
			return true
		}
	}
	return false
}

// A decline wins across duplicate addresses and aliases alike.
func strongerRSVP(first, next string) string {
	rank := map[string]int{"needs_action": 1, "tentative": 2, "accepted": 3, "declined": 4}
	if rank[next] > rank[first] {
		return next
	}
	return first
}

// Keep declined addresses until linked owner and guest aliases have been resolved.
func (r *MeetingPrepExclusions) guestCandidates(attendees []calevent.Attendee, knownOwner func(calevent.Attendee) bool) ([]calevent.Attendee, map[string]*personCreateMatches) {
	positions := map[string]int{}
	var candidates []calevent.Attendee
	matches := map[string]*personCreateMatches{}
	for _, a := range attendees {
		a.Email = calevent.NormalizeEmail(a.Email)
		switch {
		case knownOwner(a):
			r.Owners++
		case a.Role == "room":
			r.Rooms++
		case a.Email == "":
			r.MissingAddresses++
		default:
			if i, ok := positions[a.Email]; ok {
				r.Duplicates++
				candidates[i].DisplayName = cmp.Or(candidates[i].DisplayName, a.DisplayName)
				candidates[i].RSVP = strongerRSVP(candidates[i].RSVP, a.RSVP)
				continue
			}
			positions[a.Email] = len(candidates)
			candidates = append(candidates, a)
			matches[a.Email] = nil
		}
	}
	return candidates, matches
}

func (s *Store) meetingGuestMatches(ctx context.Context, matches map[string]*personCreateMatches, addresses map[string]bool) (loopOwners, error) {
	if len(matches) == 0 {
		return loopOwners{}, nil
	}
	owners, err := s.ownerParticipants(ctx)
	if err != nil {
		return owners, err
	}
	// Resolve curated account addresses even when only an alias is invited.
	phones := map[string]bool{}
	for address := range addresses {
		if looksLikeEmail(address) {
			matches[address] = nil
			continue
		}
		// Account identities can be numeric handles. Require an explicit
		// international prefix before normalizing a standalone phone.
		if !strings.HasPrefix(address, "+") || strings.IndexFunc(address, func(r rune) bool {
			return !unicode.IsDigit(r) && !unicode.IsSpace(r) && !strings.ContainsRune("+().-", r)
		}) >= 0 {
			continue
		}
		if phone, err := NormalizeServiceValue(nil, ContactAddressPhone, address); err == nil {
			phones[phone] = true
		}
	}
	err = s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		emails := slices.Sorted(maps.Keys(matches))
		points := make([]personCreateContactPoint, 0, len(emails)+len(phones))
		for _, email := range emails {
			points = append(points, personCreateContactPoint{kind: ContactAddressEmail, normalized: email})
		}
		for phone := range phones {
			points = append(points, personCreateContactPoint{kind: ContactAddressPhone, normalized: phone})
		}
		formatted, err := s.loadServiceFormattedContactOwnersTx(ctx, tx, points)
		if err != nil {
			return err
		}
		var ownerMatches []*personCreateMatches
		clusters, bound, err := matchContactPointsTx(ctx, tx, points, formatted, owners.participants, func(point personCreateContactPoint) *personCreateMatches {
			m := newPersonCreateMatches()
			if point.kind == ContactAddressEmail {
				matches[point.normalized] = m
			}
			if point.kind == ContactAddressPhone || addresses[point.normalized] {
				ownerMatches = append(ownerMatches, m)
			}
			return m
		})
		if err != nil {
			return err
		}
		for id := range owners.participants {
			root := clusters[id]
			owners.participants[root] = struct{}{}
			for _, person := range bound[root] {
				owners.persons[person] = struct{}{}
			}
		}
		for _, m := range ownerMatches {
			owners.addOwnerMatch(m)
		}
		return nil
	})
	return owners, err
}

func (r *MeetingPrep) selectCards(guests []MeetingGuest, domains map[string]bool, matches map[string]*personCreateMatches, includeInternal bool) {
	internal := func(g MeetingGuest) bool { return domains[mime.ExtractDomain(g.Email)] }
	// Prefer the first external alias even when cards follow invitation order.
	representative := map[string]int{}
	refs := make([]string, len(guests))
	for i := range guests {
		g := &guests[i]
		ref := g.matchRef(matches[g.Email])
		refs[i] = ref
		if ref == "" {
			continue
		}
		first, ok := representative[ref]
		if !ok {
			representative[ref] = i
			continue
		}
		name := cmp.Or(guests[first].DisplayName, g.DisplayName)
		reply := strongerRSVP(guests[first].RSVP, g.RSVP)
		if internal(guests[first]) && !internal(*g) {
			if includeInternal {
				// Show the external alias at the person's first invitation.
				guests[first] = *g
			} else {
				representative[ref] = i
			}
		}
		selected := &guests[representative[ref]]
		selected.DisplayName = cmp.Or(selected.DisplayName, name)
		selected.RSVP = reply
	}
	var order, colleagues []int
	for i, ref := range refs {
		if ref != "" && representative[ref] != i {
			r.Excluded.Duplicates++
			continue
		}
		if guests[i].RSVP == "declined" {
			r.Excluded.DeclinedGuests++
			continue
		}
		if !includeInternal && internal(guests[i]) {
			colleagues = append(colleagues, i)
		} else {
			order = append(order, i)
		}
	}
	for _, i := range append(order, colleagues...) {
		g, ref := guests[i], refs[i]
		if g.Match == "saved" {
			if len(r.CardRefs) < 8 {
				r.CardRefs = append(r.CardRefs, ref)
				g.Selection = len(r.CardRefs)
			} else {
				r.Overflow++
			}
		}
		if internal(g) {
			r.Internal = append(r.Internal, g)
		} else {
			r.External = append(r.External, g)
		}
	}
	r.InternalCount = len(r.Internal)
	switch {
	case len(r.External) > 0:
		r.Decision = "prepare"
	case r.InternalCount > 0:
		r.Decision = "internal_only"
	default:
		r.Decision = "no_eligible_people"
	}
}

func (g *MeetingGuest) matchRef(m *personCreateMatches) string {
	var ref string
	switch {
	case len(m.people)+len(m.participants) > 1:
		g.Match = "ambiguous"
	case len(m.people) == 1:
		g.Match = "saved"
		for id := range m.people {
			ref = fmt.Sprintf("person:%d", id)
		}
	case len(m.participants) == 1:
		g.Match = "observed_only"
		for id := range m.participants {
			ref = fmt.Sprintf("participant:%d", id)
		}
	default:
		g.Match = "unknown"
	}
	return ref
}
