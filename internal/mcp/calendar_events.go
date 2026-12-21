package mcp

import (
	"context"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/store"
)

const ToolListCalendarEvents = "list_calendar_events"

type CalendarEventsBackend interface {
	PrepareMeetingContext(ctx context.Context, ref string, includeInternal bool) (store.MeetingPrep, error)
	ListCalendarOccurrencesContext(ctx context.Context, from, to time.Time) (store.CalendarOccurrencePage, error)
}

func listCalendarEventsDefinition() toolDefinition {
	properties := map[string]*jsonschema.Schema{
		"from": meetingTimestampSchema("Inclusive RFC3339 window start"),
		"to":   meetingTimestampSchema("Exclusive RFC3339 window end"),
	}
	d := readDefinition(
		ToolListCalendarEvents,
		untrustedCalendarContent+" List archived calendar occurrences. Pass each occurrence's ref to get_meeting_record for linked notes; windows exceeding series or exception limits return query_too_broad.",
		closedObject(properties, "from", "to"),
		outputSchemaFor[store.CalendarOccurrencePage](),
		(*handlers).listCalendarEvents,
	)
	d.availability = func(c catalogCapabilities) bool { return c.calEvents }
	return d
}

func (h *handlers) listCalendarEvents(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	from, err := meetingTimestampArg(args, "from")
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	if from == nil {
		return toolErrorResult("from is required and must be an RFC3339 timestamp"), nil
	}
	to, err := meetingTimestampArg(args, "to")
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	if to == nil {
		return toolErrorResult("to is required and must be an RFC3339 timestamp"), nil
	}
	if !from.Before(*to) {
		return toolErrorResult("from must be before to"), nil
	}
	page, err := h.calEvents.ListCalendarOccurrencesContext(ctx, *from, *to)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	return jsonResult(page)
}

const ToolPrepareMeeting = "prepare_meeting"

func prepareMeetingDefinition() toolDefinition {
	d := readDefinition(ToolPrepareMeeting, untrustedCalendarContent+" Select up to eight saved people for an archived calendar occurrence (owner only). Fetch card_refs in order with get_person_card.",
		closedObject(map[string]*jsonschema.Schema{
			"ref":              stringSchema("Occurrence ref from list_calendar_events"),
			"include_internal": booleanSchema("Preserve invitation order across domains"),
		}, "ref"), outputSchemaFor[store.MeetingPrep](), (*handlers).prepareMeeting)
	d.availability = func(c catalogCapabilities) bool { return c.meetingPrep }
	return d
}

func (h *handlers) prepareMeeting(ctx context.Context, req toolRequest) (*toolResult, error) {
	if h.delegatedOnly || h.calEvents == nil {
		return toolErrorResult("Meeting preparation requires owner access"), nil
	}
	args := req.GetArguments()
	ref, _ := args["ref"].(string)
	if ref == "" {
		return toolErrorResult("ref is required"), nil
	}
	include, _ := args["include_internal"].(bool)
	result, err := h.calEvents.PrepareMeetingContext(ctx, ref, include)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	return jsonResult(result)
}
