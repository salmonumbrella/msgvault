package profilecmd

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/clioutput"
	"go.kenn.io/msgvault/internal/textutil"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (r Runtime) Note() *cobra.Command {
	root := &cobra.Command{Use: "note", Short: "Review profile details from a saved daily note"}
	capture := &cobra.Command{Use: "capture <entry-id>", Short: "Ask the selected provider to propose details from a note", Args: cobra.ExactArgs(1)}
	decide := &cobra.Command{Use: "decide <capture-id>", Short: "Accept or reject numbered proposals", Args: cobra.ExactArgs(1)}
	var person int64
	var accept, reject []string
	capture.Flags().Int64Var(&person, "person", 0, "Person linked to the note")
	decide.Flags().StringSliceVar(&accept, "accept", nil, "Items to accept, such as 1,3,4=17 to link mention 4 to person 17")
	decide.Flags().StringSliceVar(&reject, "reject", nil, "Item numbers to reject, separated by commas")
	clioutput.BindResult(capture, func(cmd *cobra.Command, args []string) (generated.NoteCapture, error) {
		entry, err := r.PositiveID(cmd, args[0], "entry")
		if err != nil {
			return generated.NoteCapture{}, err
		}
		if person <= 0 {
			return generated.NoteCapture{}, r.UsageError(cmd, errors.New("--person requires a positive person ID"))
		}
		client, err := r.Open(cmd.Context())
		if err != nil {
			return generated.NoteCapture{}, err
		}
		defer func() { _ = client.Close() }()
		return client.CaptureDayEntry(cmd.Context(), entry, person)
	}, clioutput.WriteCompactJSON, writeNoteCapture)
	clioutput.BindResult(decide, func(cmd *cobra.Command, args []string) (generated.NoteCapture, error) {
		id, err := r.PositiveID(cmd, args[0], "capture")
		if err != nil {
			return generated.NoteCapture{}, err
		}
		decisions, err := r.noteDecisions(cmd, accept, reject)
		if err != nil {
			return generated.NoteCapture{}, err
		}
		client, err := r.Open(cmd.Context())
		if err != nil {
			return generated.NoteCapture{}, err
		}
		defer func() { _ = client.Close() }()
		return client.DecideNoteCapture(cmd.Context(), id, decisions)
	}, clioutput.WriteCompactJSON, writeNoteCapture)
	list := &cobra.Command{Use: "list <person-id>", Short: "Show recent note captures", Args: cobra.ExactArgs(1)}
	var status string
	list.Flags().StringVar(&status, "status", "", "Filter by capture status (proposed, reviewed, stale, running, failed)")
	clioutput.BindResult(list, func(cmd *cobra.Command, args []string) (generated.NoteCapturesResponse, error) {
		id, err := r.PositiveID(cmd, args[0], personValue)
		if err != nil {
			return generated.NoteCapturesResponse{}, err
		}
		client, err := r.Open(cmd.Context())
		if err != nil {
			return generated.NoteCapturesResponse{}, err
		}
		defer func() { _ = client.Close() }()
		return client.ListPersonNoteCaptures(cmd.Context(), id, status)
	}, clioutput.WriteCompactJSON, func(w io.Writer, result generated.NoteCapturesResponse) error {
		for _, c := range result.Captures {
			if err := writeNoteCapture(w, c); err != nil {
				return err
			}
		}
		return nil
	})
	root.AddCommand(capture, list, decide)
	return root
}

func (r Runtime) noteDecisions(cmd *cobra.Command, accept, reject []string) ([]generated.NoteCaptureDecision, error) {
	var decisions []generated.NoteCaptureDecision
	seen := map[int64]bool{}
	for i, list := range [][]string{accept, reject} {
		for _, item := range list {
			raw, link, picked := strings.Cut(strings.TrimSpace(item), "=")
			id, err := r.PositiveID(cmd, raw, "item")
			if err != nil {
				return nil, err
			}
			if seen[id] {
				return nil, r.UsageError(cmd, fmt.Errorf("item %d listed twice", id))
			}
			seen[id] = true
			d := generated.NoteCaptureDecision{ItemID: id, Accept: i == 0}
			if picked {
				if !d.Accept {
					return nil, r.UsageError(cmd, errors.New("only accepted mentions take a person ID"))
				}
				person, err := r.PositiveID(cmd, link, personValue)
				if err != nil {
					return nil, err
				}
				d.PersonID = &person
			}
			decisions = append(decisions, d)
		}
	}
	if len(decisions) == 0 {
		return nil, r.UsageError(cmd, errors.New("choose items with --accept or --reject"))
	}
	return decisions, nil
}

func writeNoteCapture(w io.Writer, c generated.NoteCapture) error {
	var out strings.Builder
	fmt.Fprintf(&out, "Capture %d for person %d (%s)\n", c.ID, c.PersonID, textutil.SanitizeTerminal(c.Status))
	var example string
	for _, item := range c.Items {
		p := item.Proposal
		prefix, value := "", clioutput.StringOrDash(p.Value)
		current := clioutput.StringValue(item.CurrentValue)
		switch p.Kind {
		case "attribute":
			prefix = clioutput.StringOrDash(p.Slug) + " = "
		case "contact_frequency":
			if p.Days != nil {
				value = fmt.Sprintf("%d days", *p.Days)
			}
			if current != "" {
				current += " days"
			}
		case "date":
			prefix = clioutput.StringOrDash(p.DateKind) + " "
			if p.DateLabel != nil {
				prefix += *p.DateLabel + " "
			}
			if p.Month != nil && p.Day != nil {
				value = fmt.Sprintf("%s %d", time.Month(*p.Month), *p.Day)
				if p.Year != nil {
					value += fmt.Sprintf(", %04d", *p.Year)
				}
			}
			current = captureDates(current)
		case "reminder":
			value = clioutput.StringOrDash(p.Title) + " due " + clioutput.StringOrDash(p.DueDate)
		}
		if item.Decision == "pending" {
			if current != "" && current != value {
				value += " (now " + current + ")"
			}
			if p.Kind == "mention" {
				example = fmt.Sprintf("%d=<person-id>", item.ID)
			} else if example == "" {
				example = strconv.FormatInt(item.ID, 10)
			}
		}
		line := fmt.Sprintf("%d. %s %s%s — %q [%s", item.ID, p.Kind, prefix, value, p.Quote, item.Decision)
		if item.Outcome != nil {
			line += ", " + *item.Outcome
			if *item.Outcome == "changed_since_capture" {
				line += ", capture the note again"
			}
		}
		out.WriteString(textutil.SanitizeTerminal(line) + "]\n")
	}
	if c.Status == "proposed" && example != "" {
		fmt.Fprintf(&out, "Decide with msgvault person note decide %d --accept %s or --reject <item-id>\n", c.ID, example)
	} else if c.Status == "reviewed" && len(c.Items) == 0 {
		out.WriteString("No details found.\n")
	}
	if c.DroppedCount > 0 {
		fmt.Fprintf(&out, "Suggestions left out because they didn't match the note or fit the profile: %d\n", c.DroppedCount)
	}
	if c.Status == "stale" {
		out.WriteString("This note changed. Capture it again before accepting details.\n")
	} else if c.Status == "failed" {
		if class := clioutput.StringValue(c.FailureClass); class != "" {
			fmt.Fprintf(&out, "Failure: %s\n", textutil.SanitizeTerminal(class))
		}
		out.WriteString("Capture the note again.\n")
	}
	_, err := io.WriteString(w, out.String())
	return err
}

func captureDates(current string) string {
	dates := strings.Split(current, ", ")
	for i, date := range dates {
		if d, err := time.Parse("--01-02", date); err == nil {
			dates[i] = d.Format("January 2")
		} else if d, err := time.Parse(time.DateOnly, date); err == nil {
			dates[i] = d.Format("January 2, 2006")
		}
	}
	return strings.Join(dates, ", ")
}
