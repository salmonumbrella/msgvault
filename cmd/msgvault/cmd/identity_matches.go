package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/kit/textdecode"
	"go.kenn.io/msgvault/internal/clioutput"
	"go.kenn.io/msgvault/internal/textutil"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func newIdentityMatchesCommand() *cobra.Command {
	command := &cobra.Command{Use: "matches", Short: "Review suggested identity matches", Args: cobra.NoArgs}
	scan := &cobra.Command{Use: "scan", Short: "Find possible duplicates among saved people", Args: cobra.NoArgs,
		Long: `Compare saved people by email, phone and name, and list likely copies for review.
It also removes open pairs from earlier scans that no longer match.
Nothing is merged. Saving a contacts file runs the same check.`}
	clioutput.BindResult(scan, func(cmd *cobra.Command, _ []string) (*generated.PersonDuplicateScanResult, error) {
		client, _, err := OpenHTTPStore(cmd.Context())
		if err != nil {
			return nil, err
		}
		defer func() { _ = client.Close() }()
		return client.ScanIdentityMatches(cmd.Context())
	}, clioutput.WriteCompactJSON, func(w io.Writer, r *generated.PersonDuplicateScanResult) error {
		_, _ = fmt.Fprintf(w, "Checked %d saved people. Possible duplicates: %d added, %d removed.\n", r.PeopleChecked, r.CandidatesAdded, r.CandidatesRemoved)
		return nil
	})
	command.AddCommand(scan, newIdentityMatchesListCommand())
	command.AddCommand(newIdentityMatchesShowCommand())
	command.AddCommand(newIdentityMatchesDecisionCommand("accept"))
	command.AddCommand(newIdentityMatchesDecisionCommand("reject"))
	return command
}

func newIdentityMatchesListCommand() *cobra.Command {
	var state string
	var limit, offset int64
	command := &cobra.Command{
		Use: "list", Short: "List reviewable identity matches", Args: cobra.NoArgs,
	}
	clioutput.BindResult(command, func(cmd *cobra.Command, _ []string) (*generated.IdentityMatchCandidatesResponse, error) {
		if state != "all" && state != "candidate" && state != "accepted" &&
			state != "rejected" && state != "conflict" {
			return nil, usageErr(cmd, errors.New("--state must be candidate, accepted, rejected, conflict, or all"))
		}
		if limit < 1 || limit > 500 || offset < 0 {
			return nil, usageErr(cmd, errors.New("--limit must be 1–500 and --offset must be nonnegative"))
		}
		client, _, err := OpenHTTPStore(cmd.Context())
		if err != nil {
			return nil, err
		}
		defer func() { _ = client.Close() }()
		return client.ListIdentityMatches(cmd.Context(), state, limit, offset)
	}, clioutput.WriteCompactJSON, writeIdentityMatchesTable)
	command.Flags().Lookup(flagJSON).Usage = "Print the complete API response"
	command.Flags().StringVar(&state, "state", "candidate", "Candidate state or all")
	command.Flags().Int64Var(&limit, "limit", 100, "Maximum matches (1–500)")
	command.Flags().Int64Var(&offset, "offset", 0, "Zero-based page offset")
	return command
}

func newIdentityMatchesShowCommand() *cobra.Command {
	command := &cobra.Command{
		Use: "show <id>", Short: "Inspect one identity match and its review token", Args: cobra.ExactArgs(1),
	}
	clioutput.BindResult(command, func(cmd *cobra.Command, args []string) (*generated.IdentityMatchCandidate, error) {
		id, err := positiveIdentityMatchID(args[0])
		if err != nil {
			return nil, usageErr(cmd, err)
		}
		client, _, err := OpenHTTPStore(cmd.Context())
		if err != nil {
			return nil, err
		}
		defer func() { _ = client.Close() }()
		return client.GetIdentityMatch(cmd.Context(), id)
	}, clioutput.WriteCompactJSON, writeIdentityMatchDetail)
	command.Flags().Lookup(flagJSON).Usage = "Print the complete API response"
	return command
}

func newIdentityMatchesDecisionCommand(action string) *cobra.Command {
	var token, notesFile string
	var notesStdin bool
	command := &cobra.Command{
		Use: action + " <id>", Short: strings.ToUpper(action[:1]) + action[1:] + " an identity match",
		Args: cobra.ExactArgs(1),
	}
	clioutput.BindView(command, func(cmd *cobra.Command, args []string) (clioutput.View, error) {
		id, err := positiveIdentityMatchID(args[0])
		if err != nil {
			return clioutput.View{}, usageErr(cmd, err)
		}
		if strings.TrimSpace(token) == "" {
			return clioutput.View{}, usageErr(cmd, errors.New("--review-token is required; inspect the match first"))
		}
		if cmd.Flags().Changed("notes-file") && notesStdin {
			return clioutput.View{}, usageErr(cmd, errors.New("--notes-file and --notes-stdin are mutually exclusive"))
		}
		notes, err := identityMatchesNotes(cmd, notesFile, notesStdin, identityMatchesNotesLimit)
		if err != nil {
			return clioutput.View{}, err
		}
		client, _, err := OpenHTTPStore(cmd.Context())
		if err != nil {
			return clioutput.View{}, err
		}
		defer func() { _ = client.Close() }()
		if action == "accept" {
			response, err := client.AcceptIdentityMatch(cmd.Context(), id, token, notes)
			if err != nil {
				return clioutput.View{}, err
			}
			return identityMatchDecisionView(response, &response.Candidate,
				response.IdentityRevision, string(response.CacheState)), nil
		}
		response, err := client.RejectIdentityMatch(cmd.Context(), id, token, notes)
		if err != nil {
			return clioutput.View{}, err
		}
		return identityMatchDecisionView(response, &response.Candidate,
			response.IdentityRevision, string(response.CacheState)), nil
	})
	command.Flags().Lookup(flagJSON).Usage = "Print the complete API response"
	command.Flags().StringVar(&token, "review-token", "", "Token from the reviewed match")
	command.Flags().StringVar(&notesFile, "notes-file", "", "Read decision notes from a file")
	command.Flags().BoolVar(&notesStdin, "notes-stdin", false, "Read decision notes from standard input")
	return command
}

func positiveIdentityMatchID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("identity match ID must be a positive integer")
	}
	return id, nil
}

const identityMatchesNotesLimit = 1 << 20 // 1 MiB

// identityMatchesNotes reads the requested notes, rejecting more than limit
// bytes of decoded text.
func identityMatchesNotes(cmd *cobra.Command, file string, stdin bool, limit int64) (*string, error) {
	if !stdin && !cmd.Flags().Changed("notes-file") {
		return nil, nil //nolint:nilnil // No notes were requested; omit the optional API field.
	}
	reader := cmd.InOrStdin()
	if !stdin {
		opened, err := os.Open(file)
		if err != nil {
			return nil, fmt.Errorf("open notes file: %w", err)
		}
		defer func() { _ = opened.Close() }()
		reader = opened
	}
	// Windows PowerShell saves text as UTF-8 or UTF-16 with a mark, or as
	// Windows-1252.
	decoded, _, err := textdecode.NewReader(cmd.Context(), reader, "", false)
	if err != nil {
		return nil, fmt.Errorf("read identity match notes: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(decoded, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read identity match notes: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, errors.New("identity match notes exceed 1 MiB")
	}
	notes := strings.TrimSpace(string(data))
	return &notes, nil
}

func identityMatchDecisionView(response any, candidate *generated.IdentityMatchCandidate, revision int64, cacheState string) clioutput.View {
	return clioutput.View{JSON: response, Text: func(w io.Writer) error {
		return writeIdentityMatchDecision(w, candidate, revision, cacheState)
	}}
}

// matchLevel spells a tier as the Web UI does, such as "Check carefully".
func matchLevel(tier generated.PersonDuplicateReviewTier) string {
	level := strings.ReplaceAll(string(tier), "_", " ")
	if level == "" {
		return ""
	}
	return strings.ToUpper(level[:1]) + level[1:]
}

func writeIdentityMatchesTable(w io.Writer, response *generated.IdentityMatchCandidatesResponse) error {
	tw := newTableWriter(w)
	_, _ = fmt.Fprintln(tw, "ID\tSTATE\tENDPOINTS\tBASIS\tMATCH\tREASON\tEVIDENCE\tREVIEW TOKEN\tBLOCKER")
	for _, candidate := range response.Candidates {
		var tier, reason string
		if v := candidate.Review; v != nil {
			tier, reason = matchLevel(v.Tier), v.Reason
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s:%d → %s:%d\t%s\t%s\t%s\t%d\t%s\t%s\n",
			candidate.ID, candidate.State, candidate.LeftKind, candidate.LeftID,
			candidate.RightKind, candidate.RightID, candidate.Basis, textutil.SanitizeTerminal(tier), textutil.SanitizeTerminal(reason),
			len(candidate.Evidence), textutil.SanitizeTerminal(stringOrEmpty(candidate.ReviewToken)),
			textutil.SanitizeTerminal(stringOrEmpty(candidate.Blocker)))
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush identity match table: %w", err)
	}
	return nil
}

func writeIdentityMatchDetail(w io.Writer, c *generated.IdentityMatchCandidate) error {
	var out strings.Builder
	_, _ = fmt.Fprintf(&out, "Match %d: %s:%d → %s:%d\nState: %s\nBasis: %s\nEvidence: %d\nReview token: %s\n",
		c.ID, c.LeftKind, c.LeftID, c.RightKind, c.RightID, c.State, c.Basis, len(c.Evidence), textutil.SanitizeTerminal(stringOrEmpty(c.ReviewToken)))
	if v := c.Review; v != nil {
		side := func(p generated.PersonDuplicateSide) string {
			if p.Detail != "" {
				return textutil.SanitizeTerminal(p.Name + " (" + p.Detail + ")")
			}
			return textutil.SanitizeTerminal(p.Name)
		}
		_, _ = fmt.Fprintf(&out, "Left: %s\nRight: %s\nMatch: %s. %s\n", side(v.Left), side(v.Right), textutil.SanitizeTerminal(matchLevel(v.Tier)), textutil.SanitizeTerminal(v.Reason))
		for _, warning := range v.Cautions {
			_, _ = fmt.Fprintln(&out, "Caution:", textutil.SanitizeTerminal(warning))
		}
	}
	for _, evidence := range c.Evidence {
		_, _ = fmt.Fprintf(&out, "  - %s (%s; %d archive source(s))", textutil.SanitizeTerminal(evidence.EvidenceKind), evidence.Source, len(evidence.SourceSupport))
		if detail := stringOrEmpty(evidence.Detail); detail != "" {
			out.WriteString(": " + textutil.SanitizeTerminal(detail))
		}
		out.WriteByte('\n')
	}
	if blocker := stringOrEmpty(c.Blocker); blocker != "" {
		out.WriteString("Blocker: " + textutil.SanitizeTerminal(blocker) + "\n")
	}
	if _, err := io.WriteString(w, out.String()); err != nil {
		return fmt.Errorf("write identity match detail: %w", err)
	}
	return nil
}

func writeIdentityMatchDecision(w io.Writer, c *generated.IdentityMatchCandidate, revision int64, cacheState string) error {
	next := "Inspect the resulting person and CardDAV publication."
	if c.ApplicationPending {
		next = "Read this match again after link recovery before checking the person."
	} else if c.State == "rejected" {
		next = "No identity link was created."
	}
	_, err := fmt.Fprintf(w, "Match %d: %s\nIdentity revision: %d\nCache: %s\nApplication pending: %t\nNext: %s\n",
		c.ID, c.State, revision, cacheState, c.ApplicationPending, next)
	if err != nil {
		return fmt.Errorf("write identity match decision: %w", err)
	}
	return nil
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
