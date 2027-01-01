package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/apiprotocol"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/pkg/client/generated"
)

const (
	dayEntryPath         = "/api/v1/days/{date}/entries"
	remindersPath        = "/api/v1/reminders"
	addReminderPath      = "/api/v1/people/{id}/reminders"
	completeReminderPath = "/api/v1/reminders/{id}/complete"
	snoozeReminderPath   = "/api/v1/reminders/{id}/snooze"
)

func personReminderCapabilities(hasRoute mcpRouteCheck, caps *apiprotocol.MCPCapabilities) []string {
	var names []string
	if hasRoute("createDayEntry", http.MethodPost, dayEntryPath) &&
		hasRoute("getPersonProfile", http.MethodGet, "/api/v1/people/{id}") &&
		mcpRequestPropertiesPresent(caps, "createDayEntry", "author", "person_ids", "kind", "body") {
		names = append(names, "log_person_note")
	}
	if hasRoute("listReminders", http.MethodGet, remindersPath, "person_id", "due_on_or_before", "include_completed", "limit", "offset") {
		names = append(names, "list_person_reminders")
	}
	if hasRoute("createPersonReminder", http.MethodPost, addReminderPath, "dry_run") && mcpRequestPropertiesPresent(caps, "createPersonReminder", "text", "title", "due_date") {
		names = append(names, "add_person_reminder")
	}
	if hasRoute("completeReminder", http.MethodPost, completeReminderPath) && canNameReminders(hasRoute) {
		names = append(names, "complete_person_reminder")
	}
	if hasRoute("snoozeReminder", http.MethodPost, snoozeReminderPath) && mcpRequestPropertiesPresent(caps, "snoozeReminder", "until") && canNameReminders(hasRoute) {
		names = append(names, "snooze_person_reminder")
	}
	return names
}

// canNameReminders reports whether reminderDecisionDetails can read the list.
func canNameReminders(hasRoute mcpRouteCheck) bool {
	return hasRoute("listReminders", http.MethodGet, remindersPath, "include_completed", "limit", "offset")
}

type personNoteArguments struct {
	PersonIDs []int64                                   `json:"person_ids"`
	Date      string                                    `json:"date"`
	Text      string                                    `json:"text"`
	Kind      generated.CreateDailyNoteEntryRequestKind `json:"kind"`
}

type addReminderArguments struct {
	generated.CreatePersonReminderBody

	PersonID int64 `json:"person_id"`
}

type reminderDecisionArguments struct {
	ID    int64  `json:"reminder_id"`
	Until string `json:"until"`
}

func reminderRefusal(code string) bool {
	return code == "invalid_reminder" || code == "reminder_date_missing"
}

// Reminder receipts use store.PersonReminder because a saved person can have
// no display name. The generated validator rejects an empty person_name.
func (b *daemonMCPOperations) executePersonReminder(ctx context.Context, name string, args map[string]any) (*mcpserver.OperationResult, bool, error) {
	invalid := func() (*mcpserver.OperationResult, bool, error) {
		return operationFailure(invalidArguments, false), true, nil
	}
	var result *mcpserver.OperationResult
	var err error
	switch name {
	case "log_person_note":
		input, e := decodeMCPOperationArguments[personNoteArguments](args)
		if e != nil {
			return invalid()
		}
		result, err = readMCPOperationJSON[generated.DailyNoteEntry](ctx, b.client, http.MethodPost, dayEntryPath, &generated.CreateDayEntryRequestOptions{
			PathParams: &generated.CreateDayEntryPath{Date: input.Date},
			Body:       &generated.CreateDayEntryBody{Author: new("mcp"), Body: input.Text, Kind: &input.Kind, PersonIds: input.PersonIDs},
		}, http.StatusCreated)
	case "list_person_reminders":
		query, e := decodeMCPOperationArguments[generated.ListRemindersQuery](args)
		if e != nil {
			return invalid()
		}
		result, err = readMCPOperationJSON[generated.PersonRemindersResponse](ctx, b.client, http.MethodGet, remindersPath, &generated.ListRemindersRequestOptions{Query: &query}, http.StatusOK)
	case "add_person_reminder":
		input, e := decodeMCPOperationArguments[addReminderArguments](args)
		if e != nil {
			return invalid()
		}
		result, err = readMCPOperationJSONWithClassifier[store.PersonReminder](ctx, b.client, http.MethodPost, addReminderPath, &generated.CreatePersonReminderRequestOptions{PathParams: &generated.CreatePersonReminderPath{ID: input.PersonID}, Body: &input.CreatePersonReminderBody}, reminderRefusal, http.StatusCreated)
	case "complete_person_reminder", "snooze_person_reminder":
		input, e := decodeMCPOperationArguments[reminderDecisionArguments](args)
		if e != nil {
			return invalid()
		}
		if name == "complete_person_reminder" {
			result, err = readMCPOperationJSON[store.PersonReminder](ctx, b.client, http.MethodPost, completeReminderPath, &generated.CompleteReminderRequestOptions{PathParams: &generated.CompleteReminderPath{ID: input.ID}}, http.StatusOK)
		} else {
			result, err = readMCPOperationJSONWithClassifier[store.PersonReminder](ctx, b.client, http.MethodPost, snoozeReminderPath, &generated.SnoozeReminderRequestOptions{PathParams: &generated.SnoozeReminderPath{ID: input.ID}, Body: &generated.SnoozeReminderBody{Until: input.Until}}, reminderRefusal, http.StatusOK)
		}
	default:
		return nil, false, nil
	}
	return result, true, err
}

func (b *daemonMCPOperations) personReminderDisclosure(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	invalid := &mcpserver.OperationRefusalError{Code: invalidArguments}
	var details map[string]any
	switch name {
	case "log_person_note":
		input, err := decodeMCPOperationArguments[personNoteArguments](args)
		input.Text = strings.TrimSpace(input.Text)
		if err != nil || !store.IsValidLocalDate(input.Date) || input.Text == "" {
			return "", true, invalid
		}
		ids := slices.Concat(input.PersonIDs, store.ParseNoteMentions(input.Text))
		slices.Sort(ids)
		var people []map[string]any
		for _, id := range slices.Compact(ids) {
			person, err := b.relationshipParty(ctx, id, "")
			if err != nil {
				if refusal, ok := errors.AsType[*mcpserver.OperationRefusalError](err); ok && refusal.Code == "person_profile_not_found" {
					return "", true, &mcpserver.OperationRefusalError{Code: "not_found"}
				}
				return "", true, err
			}
			people = append(people, map[string]any{"person_id": id, "name": person.Name})
		}
		details = map[string]any{"date": input.Date, "kind": input.Kind, "text": input.Text, "people": people}
	case "add_person_reminder":
		input, err := decodeMCPOperationArguments[addReminderArguments](args)
		if err != nil {
			return "", true, invalid
		}
		result, err := readMCPQueryJSON[store.PersonReminder](ctx, b.client, addReminderPath, &generated.CreatePersonReminderRequestOptions{
			PathParams: &generated.CreatePersonReminderPath{ID: input.PersonID},
			Query:      &generated.CreatePersonReminderQuery{DryRun: new(true)},
			Body:       &input.CreatePersonReminderBody,
		}, reminderRefusal)
		if err != nil || result.IsError {
			return "", true, operationContextRefusal(result)
		}
		preview, ok := result.Output.(store.PersonReminder)
		if !ok {
			return "", true, operationContextRefusal(nil)
		}
		// Save the approved date even if a relative date changes during confirmation.
		delete(args, "text")
		args["title"], args["due_date"] = preview.Title, preview.DueDate
		details = maps.Clone(args)
		details["person_name"] = personLabel(&preview.PersonName)
	case "complete_person_reminder", "snooze_person_reminder":
		var err error
		if details, err = b.reminderDecisionDetails(ctx, name, args); err != nil {
			return "", true, err
		}
	default:
		return "", false, nil
	}
	details["operation"] = name
	data, err := json.Marshal(details, json.Deterministic(true))
	return string(data), true, err
}

// reminderDecisionDetails names the reminder an approval changes. The daemon
// has no single-reminder read, so this pages the list, completed ones included.
func (b *daemonMCPOperations) reminderDecisionDetails(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	input, err := decodeMCPOperationArguments[reminderDecisionArguments](args)
	if err != nil || name == "snooze_person_reminder" && !store.IsValidLocalDate(input.Until) {
		return nil, &mcpserver.OperationRefusalError{Code: invalidArguments}
	}
	// Leave room under the 1 MiB response cap for maximum-length titles.
	const pageSize = 100
	query := generated.ListRemindersQuery{IncludeCompleted: new(true), Limit: new(int64(pageSize))}
	for offset := int64(0); ; offset += pageSize {
		query.Offset = &offset
		result, err := readMCPOperationJSON[generated.PersonRemindersResponse](ctx, b.client, http.MethodGet, remindersPath, &generated.ListRemindersRequestOptions{Query: &query}, http.StatusOK)
		if err != nil || result.IsError {
			return nil, operationContextRefusal(result)
		}
		page, ok := result.Output.(generated.PersonRemindersResponse)
		if !ok {
			return nil, operationContextRefusal(nil)
		}
		for _, reminder := range page.Reminders {
			if reminder.ID != input.ID {
				continue
			}
			details := maps.Clone(args)
			details["person_id"] = reminder.PersonID
			details["person_name"] = personLabel(&reminder.PersonName)
			details["title"], details["effective_date"] = reminder.Title, reminder.EffectiveDate
			if reminder.CompletedAt != nil {
				details["completed_at"] = reminder.CompletedAt
			}
			return details, nil
		}
		if len(page.Reminders) < pageSize {
			return nil, &mcpserver.OperationRefusalError{Code: "not_found"}
		}
	}
}
