package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/calrecur"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/store"
)

const calendarEventDeletedStatus = "deleted"

type calendarEventsClient interface {
	PrepareMeetingContext(ctx context.Context, ref string, includeInternal bool) (store.MeetingPrep, error)
	ListCalendarOccurrencesContext(ctx context.Context, from, to time.Time) (store.CalendarOccurrencePage, error)
}
type calendarEventsOpen func(context.Context) (calendarEventsClient, func(), error)

func openCalendarEvents(ctx context.Context) (calendarEventsClient, func(), error) {
	client, _, err := OpenHTTPStore(ctx)
	if err != nil {
		return nil, func() {}, fmt.Errorf("open daemon: %w", err)
	}
	return client, func() { _ = client.Close() }, nil
}
func newCalendarEventsCommand(open calendarEventsOpen) *cobra.Command {
	var from, to string
	var jsonOutput bool
	command := &cobra.Command{Use: "events --from <date> --to <date>", Short: "List archived calendar events", Args: cobra.NoArgs}
	command.Flags().StringVar(&from, "from", "", "window start: YYYY-MM-DD or RFC3339")
	command.Flags().StringVar(&to, "to", "", "exclusive window end: YYYY-MM-DD or RFC3339")
	command.Flags().BoolVar(&jsonOutput, "json", false, "print occurrences and attendees as JSON")
	_ = command.MarkFlagRequired("from")
	_ = command.MarkFlagRequired("to")
	command.PreRunE = archivedCalendarFlags(command)
	command.RunE = func(cmd *cobra.Command, _ []string) error {
		bounds := make([]time.Time, 2)
		for i, value := range []string{from, to} {
			var err error
			bounds[i], err = parseCalendarEventsBound(value)
			if err != nil {
				return usageErr(cmd, fmt.Errorf("--%s: use YYYY-MM-DD or RFC3339 with an offset", []string{"from", "to"}[i]))
			}
		}
		if bounds[1].Before(bounds[0]) || bounds[1].Equal(bounds[0]) && bounds[1].Format(time.DateOnly) <= bounds[0].Format(time.DateOnly) {
			return usageErr(cmd, errors.New("--to must be after --from"))
		}
		client, cleanup, err := open(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()
		page, err := client.ListCalendarOccurrencesContext(cmd.Context(), bounds[0], bounds[1])
		if err != nil {
			var apiError *daemonclient.APIError
			if errors.As(err, &apiError) && apiError.Code == "query_too_broad" {
				return fmt.Errorf("%w%s", store.ErrQueryTooBroad, strings.TrimPrefix(apiError.Message, store.ErrQueryTooBroad.Error()))
			}
			return err
		}
		if jsonOutput {
			data, err := json.Marshal(page)
			if err != nil {
				return fmt.Errorf("write calendar events: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
			if err != nil {
				return fmt.Errorf("write calendar events: %w", err)
			}
			return nil
		}
		if len(page.Occurrences) == 0 {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "No archived calendar events from %s to %s.\n", from, to); err != nil {
				return fmt.Errorf("write calendar events: %w", err)
			}
		} else {
			writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(writer, "START\tEND (EXCL)\tSTATUS\tID\tREF\tTITLE"); err != nil {
				return fmt.Errorf("write calendar events: %w", err)
			}
			for _, o := range page.Occurrences {
				start, end := o.Start.In(time.Local).Format("2006-01-02 15:04"), o.End.In(time.Local).Format("2006-01-02 15:04")
				if o.AllDay {
					start, end = o.StartDate, o.EndDate
				}
				if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%s\t%s\n", start, end, calendarOccurrenceStatus(o), o.MessageID, o.Ref, normalizeSearchTableText(o.Subject)); err != nil {
					return fmt.Errorf("write calendar events: %w", err)
				}
			}
			if err := writer.Flush(); err != nil {
				return fmt.Errorf("write calendar events: %w", err)
			}
		}
		return writeCalendarExpansionWarnings(cmd.ErrOrStderr(), page.Unexpandable)
	}
	return command
}

func writeCalendarExpansionWarnings(out io.Writer, events []store.CalendarUnexpandable) error {
	if len(events) == 0 {
		return nil
	}
	noun := "events"
	if len(events) == 1 {
		noun = "event"
	}
	if _, err := fmt.Fprintf(out, "%d %s could not be expanded: ", len(events), noun); err != nil {
		return fmt.Errorf("write calendar events: %w", err)
	}
	for i, event := range events {
		if i > 0 {
			if _, err := fmt.Fprint(out, ", "); err != nil {
				return fmt.Errorf("write calendar events: %w", err)
			}
		}
		if _, err := fmt.Fprintf(out, "message %d (%s)", event.MessageID, event.Reason); err != nil {
			return fmt.Errorf("write calendar events: %w", err)
		}
	}
	if _, err := fmt.Fprintln(out); err != nil {
		return fmt.Errorf("write calendar events: %w", err)
	}
	return nil
}

func parseCalendarEventsBound(value string) (time.Time, error) {
	layout := time.RFC3339
	if len(value) == len(time.DateOnly) {
		layout = time.DateOnly
	}
	parsed, err := time.Parse(layout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse calendar bound: %w", err)
	}
	if layout == time.RFC3339 {
		return parsed, nil
	}
	boundary, exists, err := calrecur.CivilDateBoundary(value, time.Local)
	if err != nil || exists && boundary.Format(time.TimeOnly) == "00:00:00" {
		return boundary, err
	}
	// Send midnight at the resolved instant so all-day filtering keeps the
	// requested civil date even when the local clock skips midnight or a day.
	return boundary.In(time.FixedZone("", int(parsed.Sub(boundary)/time.Second))), nil
}

func calendarOccurrenceStatus(o store.CalendarOccurrence) string {
	if o.DeletedFromSource {
		return calendarEventDeletedStatus
	}
	return o.Status
}

func archivedCalendarFlags(command *cobra.Command) func(*cobra.Command, []string) error {
	// Shadow the live-command flags with hidden local copies so help does not
	// offer them. Reject them before opening the daemon.
	liveOnly := []string{"account", "dry-run", "read-only", "send-updates"}
	command.Flags().String("account", "", "")
	command.Flags().String("send-updates", "", "")
	command.Flags().Bool("dry-run", false, "")
	command.Flags().Bool("read-only", false, "")
	for _, name := range liveOnly {
		_ = command.Flags().MarkHidden(name)
	}
	return func(cmd *cobra.Command, _ []string) error {
		for _, name := range liveOnly {
			if cmd.Flags().Changed(name) {
				return usageErr(cmd, fmt.Errorf("--%s is only valid for live calendar commands", name))
			}
		}
		return nil
	}
}

func newCalendarPrepCommand(open calendarEventsOpen) *cobra.Command {
	var include, asJSON bool
	command := &cobra.Command{Use: "prep <evt-ref>", Short: "Select person cards for an archived calendar occurrence", Args: cobra.ExactArgs(1)}
	command.Flags().BoolVar(&include, "include-internal", false, "keep invitation order across domains")
	command.Flags().BoolVar(&asJSON, "json", false, "print the decision and ordered card references as JSON")
	command.PreRunE = archivedCalendarFlags(command)
	command.RunE = func(cmd *cobra.Command, args []string) error {
		client, cleanup, err := open(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()
		prep, err := client.PrepareMeetingContext(cmd.Context(), args[0], include)
		if err != nil {
			return err
		}
		if asJSON {
			return json.MarshalWrite(cmd.OutOrStdout(), prep)
		}
		return writeMeetingPrep(cmd.OutOrStdout(), prep)
	}
	return command
}

func writeMeetingPrep(out io.Writer, p store.MeetingPrep) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n%s", p.Ref, normalizeSearchTableText(p.Subject), p.Decision)
	if p.Skipped != "" {
		fmt.Fprintf(&b, ": %s", p.Skipped)
	}
	fmt.Fprintln(&b)
	for _, warning := range p.Warnings {
		fmt.Fprintf(&b, "Warning: %s\n", warning)
	}
	if p.Skipped == "" {
		e := p.Excluded
		fmt.Fprintf(&b, "owners: %d  rooms: %d  missing_addresses: %d  declined_guests: %d  duplicates: %d  overflow: %d\n", e.Owners, e.Rooms, e.MissingAddresses, e.DeclinedGuests, e.Duplicates, p.Overflow)
		for _, group := range []struct {
			name   string
			guests []store.MeetingGuest
		}{{"External", p.External}, {"Internal", p.Internal}} {
			fmt.Fprintf(&b, "\n%s (%d)\n", group.name, len(group.guests))
			w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
			for _, g := range group.guests {
				status := g.Match
				if g.Selection > 0 && g.Selection <= len(p.CardRefs) {
					status = fmt.Sprintf("%d. %s", g.Selection, p.CardRefs[g.Selection-1])
				} else if status == "saved" {
					status = "overflow"
				}
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", normalizeSearchTableText(g.DisplayName), normalizeSearchTableText(g.Email), g.Role, g.RSVP, status); err != nil {
					return fmt.Errorf("write meeting guest: %w", err)
				}
			}
			if err := w.Flush(); err != nil {
				return fmt.Errorf("flush meeting guests: %w", err)
			}
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}
