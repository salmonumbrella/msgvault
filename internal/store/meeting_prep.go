package store

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/mime"
)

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
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(raw_format, '') FROM message_raw WHERE message_id = ?", occ.MessageID).Scan(&format); err != nil {
		return MeetingPrep{}, fmt.Errorf("read calendar format: %w", err)
	}
	reply := "unknown"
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
	// On a subscribed calendar the copy belongs to someone else. Only
	// fall back to self without account identities, or for a Graph organizer
	// explicitly identified by the mailbox response.
	useSelf := len(addresses) == 0
	for _, a := range occ.Attendees {
		if !(useSelf && a.IsCopySelf) && !(reply == "organizer" && a.Role == "organizer") {
			continue
		}
		if email := calevent.NormalizeEmail(a.Email); email != "" {
			addresses[email] = true
		}
	}
	matches, owners, err := s.meetingGuestMatches(ctx, occ.Attendees, addresses)
	if err != nil {
		return MeetingPrep{}, err
	}
	isOwner := func(a calevent.Attendee) bool {
		email := calevent.NormalizeEmail(a.Email)
		return (useSelf && a.IsCopySelf) || addresses[email] || owners.ownsMatch(matches[email])
	}
	if reply == "unknown" {
		attendees := occ.Attendees
		if format == rawFormatICS && slices.ContainsFunc(attendees, func(a calevent.Attendee) bool {
			return a.RSVP == "needs_action" && isOwner(a)
		}) {
			raw, err := s.meetingPrepRaw(ctx, occ.MessageID)
			if err != nil {
				return MeetingPrep{}, err
			}
			attendees, err = calevent.ICSBriefAttendees(raw, occ.row.Event.CalendarTimeZone)
			if err != nil {
				return MeetingPrep{}, err
			}
		}
		reply = ownerResponse(attendees, isOwner)
		if reply == "declined" {
			result.Skipped = "declined_by_owner"
			return result, nil
		}
	}
	var guests []MeetingGuest
	seen := map[string]bool{}
	for _, a := range occ.Attendees {
		email := calevent.NormalizeEmail(a.Email)
		switch {
		case isOwner(a):
			result.Excluded.Owners++
		case a.Role == "room" || calevent.IsRoomAttendee(email, false):
			result.Excluded.Rooms++
		case email == "":
			result.Excluded.MissingAddresses++
		case a.RSVP == "declined":
			result.Excluded.DeclinedGuests++
		case seen[email]:
			result.Excluded.Duplicates++
		default:
			seen[email] = true
			guests = append(guests, MeetingGuest{Email: email, DisplayName: a.DisplayName, Role: a.Role, RSVP: a.RSVP})
		}
	}
	if reply == "unknown" {
		result.Warnings = append(result.Warnings, "unknown_owner_response")
	}
	result.selectCards(guests, domains, matches, includeInternal)
	return result, nil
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
		reply := "unknown"
		for _, a := range attendees {
			if a.IsCopySelf != self || a.RSVP == "" || a.RSVP == "unknown" || !isOwner(a) {
				continue
			}
			if a.RSVP == "declined" {
				return a.RSVP
			}
			reply = a.RSVP
		}
		if reply != "unknown" {
			return reply
		}
	}
	return "unknown"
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

func (s *Store) meetingGuestMatches(ctx context.Context, attendees []calevent.Attendee, addresses map[string]bool) (map[string]*personCreateMatches, loopOwners, error) {
	owners, err := s.loopOwnerIdentities(ctx)
	if err != nil {
		return nil, owners, err
	}
	matches := map[string]*personCreateMatches{}

	// A declined address can still identify an owner through a linked alias.
	for _, a := range attendees {
		email := calevent.NormalizeEmail(a.Email)
		if email == "" || a.Role == "room" || calevent.IsRoomAttendee(email, false) {
			continue
		}
		matches[email] = nil
	}
	if len(matches) == 0 {
		return matches, owners, nil
	}
	// Resolve curated account addresses even when only an alias is invited.
	for email := range addresses {
		if looksLikeEmail(email) {
			matches[email] = nil
		}
	}
	err = s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		emails := slices.Sorted(maps.Keys(matches))
		// Keep service-formatted lookups within their filtered email limit.
		for batch := range slices.Chunk(emails, 500) {
			points := make([]personCreateContactPoint, len(batch))
			for i, email := range batch {
				points[i] = personCreateContactPoint{kind: ContactAddressEmail, normalized: email}
			}
			formatted, err := s.loadServiceFormattedContactOwnersTx(ctx, tx, points)
			if err != nil {
				return err
			}
			clusters, bound, err := matchContactPointsTx(ctx, tx, points, formatted, owners.participants, func(point personCreateContactPoint) *personCreateMatches {
				m := newPersonCreateMatches()
				matches[point.normalized] = m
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
		}
		for email, m := range matches {
			// A self address may have a saved profile without an account participant.
			if addresses[email] && len(m.people)+len(m.participants) == 1 {
				for id := range m.people {
					owners.persons[id] = struct{}{}
				}
				for id := range m.participants {
					owners.participants[id] = struct{}{}
				}
			}
		}
		return nil
	})
	return matches, owners, err
}

func (r *MeetingPrep) selectCards(guests []MeetingGuest, domains map[string]bool, matches map[string]*personCreateMatches, includeInternal bool) {
	internal := func(g MeetingGuest) bool { return domains[mime.ExtractDomain(g.Email)] }
	// Prefer the first external alias even when cards follow invitation order.
	representative := map[string]int{}
	refs := make([]string, len(guests))
	for i := range guests {
		g := &guests[i]
		m := matches[g.Email]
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
		refs[i] = ref
		if ref != "" {
			first, ok := representative[ref]
			if !ok || (internal(guests[first]) && !internal(*g)) {
				representative[ref] = i
			}
		}
	}
	var order, colleagues []int
	for i, ref := range refs {
		if ref != "" && representative[ref] != i {
			r.Excluded.Duplicates++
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
