package profilecmd

import (
	"errors"
	"fmt"
	"io"
	"strings"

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
	var accept, reject string
	capture.Flags().Int64Var(&person, "person", 0, "Person linked to the note")
	decide.Flags().StringVar(&accept, "accept", "", "Items to accept, such as 1,3,4=17 to link mention 4 to person 17")
	decide.Flags().StringVar(&reject, "reject", "", "Item numbers to reject, separated by commas")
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
	root.AddCommand(capture, decide)
	return root
}

func (r Runtime) noteDecisions(cmd *cobra.Command, accept, reject string) ([]generated.NoteCaptureDecision, error) {
	var decisions []generated.NoteCaptureDecision
	seen := map[int64]bool{}
	for i, list := range []string{accept, reject} {
		if list == "" {
			continue
		}
		for item := range strings.SplitSeq(list, ",") {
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
	fmt.Fprintf(&out, "Capture %d for person %d (%s, %d dropped)\n", c.ID, c.PersonID, c.Status, c.DroppedCount)
	for _, item := range c.Items {
		p := item.Proposal
		value := clioutput.StringOrDash(p.Value)
		switch p.Kind {
		case "attribute":
			value = clioutput.StringOrDash(p.Slug) + " = " + value
		case "contact_frequency":
			if p.Days != nil {
				value = fmt.Sprintf("%d days", *p.Days)
			}
		case "date":
			value = clioutput.StringOrDash(p.DateKind)
			if p.DateLabel != nil {
				value += " " + *p.DateLabel
			}
			if p.Month != nil && p.Day != nil {
				if p.Year != nil {
					value += fmt.Sprintf(" %04d-%02d-%02d", *p.Year, *p.Month, *p.Day)
				} else {
					value += fmt.Sprintf(" %02d-%02d", *p.Month, *p.Day)
				}
			}
		case "reminder":
			value = clioutput.StringOrDash(p.Title) + " due " + clioutput.StringOrDash(p.DueDate)
		}
		if item.CurrentValue != nil {
			value += " (now " + *item.CurrentValue + ")"
		}
		fmt.Fprintf(&out, "%d. %s %s — %q [%s", item.ID, p.Kind, value, p.Quote, item.Decision)
		if item.Outcome != nil {
			fmt.Fprintf(&out, ", %s", *item.Outcome)
			if *item.Outcome == "changed_since_capture" {
				out.WriteString(", capture the note again")
			}
		}
		out.WriteString("]\n")
	}
	if c.Status == "stale" {
		out.WriteString("This note changed. Capture it again before accepting details.\n")
	}
	_, err := io.WriteString(w, textutil.SanitizeTerminalMultiline(out.String()))
	return err
}
