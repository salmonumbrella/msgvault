package daemonclient

import (
	"context"
	"errors"
	"time"

	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/store"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (c *Client) ListCalendarOccurrencesContext(ctx context.Context, from, to time.Time) (store.CalendarOccurrencePage, error) {
	response, err := APIResponse(c, func(client *apiclient.Client) (*generated.ListCalendarEventsResp, error) {
		return client.ListCalendarEventsWithResponse(ctx, &generated.ListCalendarEventsRequestOptions{Query: &generated.ListCalendarEventsQuery{From: from, To: to}})
	})
	if err != nil {
		return store.CalendarOccurrencePage{}, err
	}
	if response.JSON200 == nil {
		return store.CalendarOccurrencePage{}, errors.New("calendar events: empty response")
	}
	decoded := response.JSON200
	page := store.CalendarOccurrencePage{Occurrences: make([]store.CalendarOccurrence, 0, len(decoded.Occurrences)), Unexpandable: make([]store.CalendarUnexpandable, 0, len(decoded.Unexpandable))}
	for _, o := range decoded.Occurrences {
		ref := ""
		if o.Ref != nil {
			ref = *o.Ref
		}
		attendees := make([]calevent.Attendee, 0, len(o.Attendees))
		for _, a := range o.Attendees {
			attendees = append(attendees, calevent.Attendee{Email: a.Email, DisplayName: a.DisplayName, Role: a.Role, RSVP: a.Rsvp, IsCopySelf: a.IsSelf})
		}
		page.Occurrences = append(page.Occurrences, store.CalendarOccurrence{Ref: ref, MessageID: o.MessageID, SeriesMessageID: o.SeriesMessageID, SourceID: o.SourceID, Subject: o.Subject, Start: o.Start, End: o.End, AllDay: o.AllDay, StartDate: o.StartDate, EndDate: o.EndDate, Status: o.Status, DeletedFromSource: o.DeletedFromSource, Attendees: attendees})
	}
	for _, u := range decoded.Unexpandable {
		page.Unexpandable = append(page.Unexpandable, store.CalendarUnexpandable(u))
	}
	return page, nil
}

func (c *Client) PrepareMeetingContext(ctx context.Context, ref string, includeInternal bool) (store.MeetingPrep, error) {
	response, err := APIResponse(c, func(client *apiclient.Client) (*generated.PrepareMeetingResp, error) {
		return client.PrepareMeetingWithResponse(ctx, &generated.PrepareMeetingRequestOptions{
			PathParams: &generated.PrepareMeetingPath{Ref: ref},
			Query:      &generated.PrepareMeetingQuery{IncludeInternal: &includeInternal},
		})
	})
	if err != nil {
		return store.MeetingPrep{}, err
	}
	if response.JSON200 == nil {
		return store.MeetingPrep{}, errors.New("prepare meeting: empty response")
	}
	p := response.JSON200
	return store.MeetingPrep{
		Ref: p.Ref, Subject: p.Subject, Decision: p.Decision, Skipped: p.Skipped,
		Warnings: p.Warnings, CardRefs: p.CardRefs, Overflow: int(p.Overflow),
		InternalCount: int(p.InternalCount),
		External:      meetingGuests(p.External), Internal: meetingGuests(p.Internal),
		Excluded: store.MeetingPrepExclusions{
			Owners: int(p.Excluded.Owners), Rooms: int(p.Excluded.Rooms),
			MissingAddresses: int(p.Excluded.MissingAddresses),
			DeclinedGuests:   int(p.Excluded.DeclinedGuests), Duplicates: int(p.Excluded.Duplicates),
		},
	}, nil
}

func meetingGuests(in []generated.MeetingGuest) []store.MeetingGuest {
	out := make([]store.MeetingGuest, len(in))
	for i, g := range in {
		out[i] = store.MeetingGuest{
			Email: g.Email, DisplayName: g.DisplayName, RSVP: g.Rsvp,
			Role: g.Role, Match: g.Match, Selection: int(g.Selection),
		}
	}
	return out
}
