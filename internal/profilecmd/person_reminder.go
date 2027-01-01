package profilecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/clioutput"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/textutil"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (r Runtime) Reminder() *cobra.Command {
	return r.reminder(time.Now)
}

func (r Runtime) reminder(now func() time.Time) *cobra.Command {
	root := &cobra.Command{Use: "reminder", Short: "Manage dated follow-ups with people"}
	var text string
	add := &cobra.Command{Use: "add <person-id>", Short: "Save a follow-up with a date in the text", Args: cobra.ExactArgs(1)}
	add.Flags().StringVar(&text, "text", "", "Follow-up including a date, such as Send the deck next Tuesday")
	clioutput.BindResult(add, func(cmd *cobra.Command, args []string) (generated.PersonReminder, error) {
		id, err := r.PositiveID(cmd, args[0], personValue)
		if err != nil {
			return generated.PersonReminder{}, err
		}
		if strings.TrimSpace(text) == "" {
			return generated.PersonReminder{}, r.UsageError(cmd, errors.New("--text is required"))
		}
		client, err := r.Open(cmd.Context())
		if err != nil {
			return generated.PersonReminder{}, err
		}
		defer func() { _ = client.Close() }()
		return client.CreatePersonReminder(cmd.Context(), id, text)
	}, clioutput.WriteCompactJSON, func(w io.Writer, item generated.PersonReminder) error {
		due, err := time.Parse(time.DateOnly, item.DueDate)
		if err != nil {
			return fmt.Errorf("parse reminder due date: %w", err)
		}
		_, err = fmt.Fprintf(w, "Reminder %d: %s, due %s\n", item.ID, textutil.SanitizeTerminal(item.Title), due.Format("Mon 2006-01-02"))
		if err != nil {
			return fmt.Errorf("write reminder: %w", err)
		}
		return nil
	})

	done := &cobra.Command{Use: "done <reminder-id>", Short: "Complete a reminder", Args: cobra.ExactArgs(1)}
	clioutput.BindResult(done, func(cmd *cobra.Command, args []string) (generated.PersonReminder, error) {
		id, err := r.PositiveID(cmd, args[0], "reminder")
		if err != nil {
			return generated.PersonReminder{}, err
		}
		client, err := r.Open(cmd.Context())
		if err != nil {
			return generated.PersonReminder{}, err
		}
		defer func() { _ = client.Close() }()
		return client.CompleteReminder(cmd.Context(), id)
	}, clioutput.WriteCompactJSON, func(w io.Writer, item generated.PersonReminder) error {
		_, err := fmt.Fprintf(w, "Completed reminder %d: %s\n", item.ID, textutil.SanitizeTerminal(item.Title))
		if err != nil {
			return fmt.Errorf("write completed reminder: %w", err)
		}
		return nil
	})
	root.AddCommand(add, r.reminderList(now), done)
	return root
}

func (r Runtime) reminderList(now func() time.Time) *cobra.Command {
	list := &cobra.Command{Use: "list", Short: "List follow-ups by effective date", Args: cobra.NoArgs}
	person := list.Flags().Int64("person", 0, "Only reminders for this person ID")
	days := list.Flags().Int("due-within-days", 0, "Include overdue reminders and those due within 0 to 3660 days")
	all := list.Flags().Bool("all", false, "Include completed reminders")
	clioutput.BindResult(list, func(cmd *cobra.Command, _ []string) (generated.PersonRemindersResponse, error) {
		var result generated.PersonRemindersResponse
		var q generated.ListRemindersQuery
		if cmd.Flags().Changed("person") {
			if *person <= 0 {
				return result, r.UsageError(cmd, errors.New("--person must be positive"))
			}
			q.PersonID = person
		}
		if *days < 0 || *days > 3660 {
			return result, r.UsageError(cmd, errors.New("--due-within-days must be between 0 and 3660"))
		}
		if *all {
			q.IncludeCompleted = all
		}
		ctx := cmd.Context()
		client, err := r.Open(ctx)
		if err != nil {
			return result, err
		}
		defer func() { _ = client.Close() }()
		if cmd.Flags().Changed("due-within-days") {
			zone, err := reminderZone(ctx, client)
			if err != nil {
				return result, err
			}
			date := now().In(zone).AddDate(0, 0, *days).Format(time.DateOnly)
			q.DueOnOrBefore = &date
		}
		const pageSize = 500
		q.Limit = new(int64(pageSize))
		result.Reminders = []generated.PersonReminder{}
		for {
			page, err := client.ListReminders(ctx, q)
			if err != nil {
				return result, err
			}
			result.Reminders = append(result.Reminders, page.Reminders...)
			if len(page.Reminders) < pageSize {
				return result, nil
			}
			q.Offset = new(int64(len(result.Reminders)))
		}
	}, clioutput.WriteCompactJSON, writeReminders)
	return list
}

func reminderZone(ctx context.Context, client *daemonclient.Client) (*time.Location, error) {
	resp, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.GetSettingsResp, error) {
		return api.GetSettingsWithResponse(ctx)
	})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New("empty settings response")
	}
	for _, setting := range resp.JSON200.Settings {
		if setting.Key == "activity.timezone" && setting.Value != nil && setting.Value.SettingValue_OneOf != nil {
			value, err := setting.Value.SettingValue_OneOf.AsSettingValue_OneOf_0()
			if err != nil {
				return nil, err
			}
			return activity.LoadZone(value.String)
		}
	}
	return time.UTC, nil
}

func writeReminders(w io.Writer, result generated.PersonRemindersResponse) error {
	table := textutil.NewTableWriter(w)
	_, _ = fmt.Fprintln(table, "ID\tDUE\tPERSON\tSTATUS\tTITLE")
	for _, item := range result.Reminders {
		person := textutil.SanitizeTerminal(item.PersonName)
		if strings.TrimSpace(person) == "" {
			person = strconv.FormatInt(item.PersonID, 10)
		}
		state := "open"
		if item.CompletedAt != nil {
			state = "done"
		}
		_, _ = fmt.Fprintf(table, "%d\t%s\t%s\t%s\t%s\n", item.ID, textutil.SanitizeTerminal(item.EffectiveDate), person, state, textutil.SanitizeTerminal(item.Title))
	}
	return table.Flush()
}
