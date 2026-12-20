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
	format, raw, err := calendarSnapshot(ctx, s.db, occ.MessageID)
	if err != nil {
		return MeetingPrep{}, err
	}
	reply := "unknown"
	// Google and ICS encode date vs date-time in the start itself. Graph
	// supplies an independent flag, even on a timed-looking occurrence.
	if format == calevent.MSGraphRawFormat {
		var allDay *bool
		allDay, reply, err = calevent.GraphBriefEvidence(raw)
		if err != nil {
			return MeetingPrep{}, err
		}
		if allDay == nil {
			result.Warnings = append(result.Warnings, "unknown_all_day")
		}
	}
	if reply == "declined" {
		result.Skipped = "declined_by_owner"
		return result, nil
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
	// A provider may mark only one copy of the owner's address as self.
	for _, a := range occ.Attendees {
		if email := calevent.NormalizeEmail(a.Email); a.IsCopySelf && email != "" {
			addresses[email] = true
		}
	}
	matches, owners, err := s.meetingGuestMatches(ctx, occ.Attendees, addresses)
	if err != nil {
		return MeetingPrep{}, err
	}
	var guests []MeetingGuest
	seen := map[string]bool{}
	for _, a := range occ.Attendees {
		email := calevent.NormalizeEmail(a.Email)
		switch {
		case a.IsCopySelf || addresses[email] || owners.ownsMatch(matches[email]):
			result.Excluded.Owners++
			if a.RSVP == "declined" {
				result.Skipped = "declined_by_owner"
				result.Excluded = MeetingPrepExclusions{}
				return result, nil
			}
			if a.RSVP != "" && a.RSVP != "unknown" {
				reply = a.RSVP
			}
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

func (o loopOwners) ownsMatch(m *personCreateMatches) bool {
	if m == nil {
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
	var points []personCreateContactPoint
	for _, a := range attendees {
		email := calevent.NormalizeEmail(a.Email)
		if _, seen := matches[email]; seen || email == "" || a.Role == "room" {
			continue
		}
		matches[email] = nil
		points = append(points, personCreateContactPoint{kind: ContactAddressEmail, value: email, normalized: email})
	}
	if len(points) == 0 {
		return matches, owners, nil
	}
	err = s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		formatted, err := s.loadServiceFormattedContactOwnersTx(ctx, tx, points)
		if err != nil {
			return err
		}
		resolve := s.contactResolver(ctx, tx)
		for _, id := range slices.Collect(maps.Keys(owners.participants)) {
			cluster, err := resolve(id)
			if err != nil {
				return err
			}
			owners.participants[cluster.canonical] = struct{}{}
			for _, person := range cluster.people {
				owners.persons[person] = struct{}{}
			}
		}
		for _, p := range points {
			m, err := s.matchContactsTx(ctx, tx, []personCreateContactPoint{p}, formatted, resolve)
			if err != nil {
				return err
			}
			matches[p.normalized] = m
			// A self address may have a saved profile without an account participant.
			if addresses[p.normalized] && len(m.people)+len(m.participants) == 1 {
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
	if !includeInternal {
		var colleagues []MeetingGuest
		external := guests[:0]
		for _, guest := range guests {
			if internal(guest) {
				colleagues = append(colleagues, guest)
			} else {
				external = append(external, guest)
			}
		}
		guests = append(external, colleagues...)
	}
	seen := map[string]bool{}
	for _, g := range guests {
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
		if ref != "" && seen[ref] {
			r.Excluded.Duplicates++
			continue
		}
		seen[ref] = true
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
