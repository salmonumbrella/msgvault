package directory

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/notedates"
	"go.kenn.io/msgvault/internal/store"
)

type ReminderStore interface {
	CreatePersonReminderContext(ctx context.Context, input store.PersonReminderInput) (*store.PersonReminder, error)
	ListPersonRemindersContext(ctx context.Context, filter store.PersonReminderFilter) ([]store.PersonReminder, error)
	CompletePersonReminderContext(ctx context.Context, id int64) (*store.PersonReminder, error)
	ReopenPersonReminderContext(ctx context.Context, id int64) (*store.PersonReminder, error)
	SnoozePersonReminderContext(ctx context.Context, id int64, until string) (*store.PersonReminder, error)
	UpdatePersonReminderContext(ctx context.Context, id int64, update store.PersonReminderUpdate) (*store.PersonReminder, error)
}

type ReminderSourceEntry struct {
	Date string `json:"date"`
	Kind string `json:"kind,omitempty" enum:"note,call,meeting,email"`
	Body string `json:"body"`
}

type CreatePersonReminderRequest struct {
	SourceEntry   *ReminderSourceEntry `json:"source_entry,omitzero" nullable:"false"`
	Text          string               `json:"text,omitempty"`
	Today         string               `json:"today,omitempty"`
	Title         string               `json:"title,omitempty"`
	DueDate       string               `json:"due_date,omitempty"`
	SourceEntryID *int64               `json:"source_entry_id,omitzero" nullable:"false"`
}

type PersonRemindersResponse struct {
	Reminders []store.PersonReminder `json:"reminders"`
}

type PatchPersonReminderRequest struct {
	Title        *string `json:"title,omitzero" nullable:"false"`
	DueDate      *string `json:"due_date,omitzero" nullable:"false"`
	SnoozedUntil *string `json:"snoozed_until,omitzero" nullable:"true"`
}

type SnoozePersonReminderRequest struct {
	Until string `json:"until"`
}

func (resolve Routes) RegisterReminderRoutes(api huma.API) {
	list := apiwire.NewOperation("listReminders", http.MethodGet, "/reminders", "List follow-up reminders in effective date order")
	list.Parameters = []*huma.Param{
		apiwire.QueryIntegerParam("person_id", "Only reminders for this person"),
		activityDateParam("due_on_or_before", "Latest effective date, inclusive"),
		apiwire.QueryBooleanParam("include_completed", "Also show completed reminders"),
		activityLimitParam("limit", "Page size"), activityOffsetParam("offset", "Rows to skip"),
	}
	list.Errors = []int{400, 401, 403, 500, 503}
	list.Responses = apiwire.JSONResponsesFor[PersonRemindersResponse](api)
	apiwire.AddErrorResponses(api, list.Responses, list.Errors...)
	apiwire.RegisterRawRoute(api, list, resolve.bind((*Handler).listReminders))

	for _, route := range []struct {
		id, method, path, summary string
		body                      *huma.RequestBody
	}{
		{"createPersonReminder", http.MethodPost, "/people/{id}/reminders", "Create or preview a dated reminder", apiwire.JSONRequestBodyFor[CreatePersonReminderRequest](api)},
		{"patchReminder", http.MethodPatch, "/reminders/{id}", "Edit a reminder or clear its snooze with null", apiwire.JSONRequestBodyFor[PatchPersonReminderRequest](api)},
		{"snoozeReminder", http.MethodPost, "/reminders/{id}/snooze", "Snooze a reminder until a date", apiwire.JSONRequestBodyFor[SnoozePersonReminderRequest](api)},
		{"completeReminder", http.MethodPost, "/reminders/{id}/complete", "Mark a reminder complete", nil},
		{"reopenReminder", http.MethodPost, "/reminders/{id}/reopen", "Reopen a reminder", nil},
	} {
		op := apiwire.NewOperation(route.id, route.method, route.path, route.summary)
		op.Parameters = []*huma.Param{activityPathIDParam()}
		op.RequestBody = route.body
		op.Errors = []int{400, 401, 403, 404, 500, 503}
		if route.body != nil {
			op.Errors = append(op.Errors, 415)
		}
		statuses := []int{http.StatusOK}
		if route.id == "createPersonReminder" {
			op.Parameters = append(op.Parameters, apiwire.QueryBooleanParam("dry_run", "Preview without saving"))
			op.Errors = append(op.Errors, 422)
			statuses = append(statuses, http.StatusCreated)
		}
		op.Responses = apiwire.JSONResponsesFor[store.PersonReminder](api, statuses...)
		apiwire.AddErrorResponses(api, op.Responses, op.Errors...)
		apiwire.RegisterRawRoute(api, op, resolve.bind(func(s *Handler, w http.ResponseWriter, r *http.Request) {
			s.writeReminder(w, r, route.id)
		}))
	}
}

func (s *Handler) reminderStore(w http.ResponseWriter) (ReminderStore, bool) {
	st, ok := s.Store.(ReminderStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "service_unavailable", "reminders unavailable")
	}
	return st, ok
}

// QueryBool and QueryInt64 treat an empty value as absent. Reject ambiguous
// options before applying defaults, particularly before a dry run can write.
func invalidReminderQuery(r *http.Request, names ...string) bool {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return true
	}
	for _, name := range names {
		if values, ok := query[name]; ok && (len(values) != 1 || values[0] == "") {
			return true
		}
	}
	return false
}

func (s *Handler) listReminders(w http.ResponseWriter, r *http.Request) {
	st, ok := s.reminderStore(w)
	if !ok {
		return
	}
	person, provided, personErr := apiwire.QueryInt64(r, "person_id")
	completed, _, completedErr := apiwire.QueryBool(r, "include_completed")
	due, dateErr := optionalActivityDateQuery(r, "due_on_or_before")
	limit, limitErr := BoundedActivityQuery(r, "limit", store.ActivityDefaultLimit, 1, store.ActivityMaxLimit)
	offset, offsetErr := BoundedActivityQuery(r, "offset", 0, 0, math.MaxInt)
	if invalidReminderQuery(r, "person_id", "include_completed") ||
		personErr != nil || provided && person <= 0 || completedErr != nil ||
		dateErr != nil || limitErr != nil || offsetErr != nil {
		s.writeActivityError(w, store.ErrInvalidActivityRequest)
		return
	}
	rows, err := st.ListPersonRemindersContext(r.Context(), store.PersonReminderFilter{
		PersonID: person, IncludeCompleted: completed, DueOnOrBefore: due, Limit: limit, Offset: offset})
	if err != nil {
		s.writeActivityError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PersonRemindersResponse{Reminders: rows})
}

func invalidReminder(w http.ResponseWriter) {
	apiwire.WriteError(w, http.StatusBadRequest, "invalid_reminder", "Invalid reminder title or date")
}

func (s *Handler) writeReminder(w http.ResponseWriter, r *http.Request, operation string) {
	st, ok := s.reminderStore(w)
	if !ok {
		return
	}
	id, err := positivePathID(r)
	if err != nil {
		s.writeActivityError(w, err)
		return
	}
	var result *store.PersonReminder
	status := http.StatusOK
	ctx := r.Context()
	switch operation {
	case "createPersonReminder":
		input, ok := s.reminderInput(w, r, id)
		if !ok {
			return
		}
		if !input.DryRun {
			status = http.StatusCreated
		}
		result, err = st.CreatePersonReminderContext(ctx, input)
		if err == nil && !input.DryRun && input.SourceEntry != nil && result.SourceEntryID != nil {
			s.SaveNoteLinkTitles(ctx, *result.SourceEntryID, strings.TrimSpace(input.SourceEntry.Body))
		}
	case "completeReminder":
		result, err = st.CompletePersonReminderContext(ctx, id)
	case "reopenReminder":
		result, err = st.ReopenPersonReminderContext(ctx, id)
	case "snoozeReminder":
		var body SnoozePersonReminderRequest
		if !apiwire.DecodeEntityRequest(w, r, &body, "reminder") {
			return
		}
		result, err = st.SnoozePersonReminderContext(ctx, id, body.Until)
	case "patchReminder":
		var body PatchPersonReminderRequest
		fields, ok := apiwire.DecodeEntityRequestFields(w, r, &body, "reminder")
		if !ok {
			return
		}
		if apiwire.IsJSONNull(fields["title"]) || apiwire.IsJSONNull(fields["due_date"]) {
			invalidReminder(w)
			return
		}
		_, set := fields["snoozed_until"]
		result, err = st.UpdatePersonReminderContext(ctx, id, store.PersonReminderUpdate{
			Title: body.Title, DueDate: body.DueDate, SetSnoozedUntil: set, SnoozedUntil: body.SnoozedUntil})
	}
	switch {
	case err == nil:
		apiwire.WriteJSON(w, status, result)
	case errors.Is(err, store.ErrInvalidPersonReminder):
		invalidReminder(w)
	case errors.Is(err, store.ErrPersonReminderNotFound):
		apiwire.WriteError(w, http.StatusNotFound, "not_found", "Reminder not found")
	default:
		s.writeActivityError(w, err)
	}
}

func (s *Handler) reminderInput(w http.ResponseWriter, r *http.Request, id int64) (store.PersonReminderInput, bool) {
	var body CreatePersonReminderRequest
	fields, ok := apiwire.DecodeEntityRequestFields(w, r, &body, "reminder")
	if !ok {
		return store.PersonReminderInput{}, false
	}
	dry, _, err := apiwire.QueryBool(r, "dry_run")
	input := store.PersonReminderInput{PersonID: id, DryRun: dry, Title: body.Title, DueDate: body.DueDate, SourceEntryID: body.SourceEntryID}
	_, hasText := fields["text"]
	if err != nil || invalidReminderQuery(r, "dry_run") ||
		apiwire.IsJSONNull(fields["source_entry"]) ||
		apiwire.IsJSONNull(fields["source_entry_id"]) || apiwire.IsJSONNull(fields["text"]) ||
		fields["today"] != nil && !hasText ||
		hasText && (fields["title"] != nil || fields["due_date"] != nil) {
		invalidReminder(w)
		return input, false
	}
	if entry := body.SourceEntry; entry != nil {
		input.SourceEntry = &store.DailyNoteEntryInput{LocalDate: entry.Date, Kind: entry.Kind, Body: entry.Body}
	}
	if !hasText {
		return input, true
	}
	var today time.Time
	if fields["today"] != nil {
		today, err = time.Parse(time.DateOnly, body.Today)
		if err != nil {
			invalidReminder(w)
			return input, false
		}
	} else {
		cfg, err := s.currentConfig()
		if err != nil {
			apiwire.WriteError(w, http.StatusServiceUnavailable, "config_invalid", "Could not load reminder settings")
			return input, false
		}
		zone, err := activity.LoadZone(cfg.Activity.Timezone)
		if err != nil {
			apiwire.WriteError(w, http.StatusServiceUnavailable, "config_invalid", "Invalid activity timezone")
			return input, false
		}
		today = s.ClockNow().In(zone)
	}
	match, found := notedates.Find(body.Text, today)
	if !found {
		apiwire.WriteError(w, http.StatusUnprocessableEntity, "reminder_date_missing", `No clear date. Write one such as "next Tuesday" or "Dec 5".`)
		return input, false
	}
	input.Title = notedates.ReminderTitle(body.Text, match)
	input.DueDate = match.Date
	return input, true
}
