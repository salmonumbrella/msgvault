package cmd

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
)

func init() { personCmd.AddCommand(newPersonImportCommand()) }

func newPersonImportCommand() *cobra.Command {
	var format string
	var yes, jsonOutput bool
	cmd := &cobra.Command{Use: "import <file>", Short: "Save people from a contacts export", Args: cobra.ExactArgs(1)}
	cmd.Flags().StringVar(&format, "format", "", "Contact file format (vcard, google-csv, linkedin-csv, facebook-json)")
	cmd.Flags().BoolVar(&yes, "yes", false, "Save after preview without prompting")
	cmd.Flags().BoolVar(&jsonOutput, flagJSON, false, "Print the preview as JSON, or the saved report with --yes")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		switch format {
		case "vcard", "google-csv", "linkedin-csv", "facebook-json":
		default:
			return usageErr(cmd, errors.New("--format must be vcard, google-csv, linkedin-csv or facebook-json"))
		}
		file, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("expected a regular contact file")
		}
		if info.Size() > contactfile.MaxImportBytes {
			return contactfile.ErrTooLarge
		}
		client, _, err := OpenHTTPStore(cmd.Context())
		if err != nil {
			return err
		}
		defer func() { _ = client.Close() }()
		upload := func(preview bool, token string) (*store.PersonImport, error) {
			return client.ImportPeopleFile(cmd.Context(), strings.ReplaceAll(format, "-", "_"), filepath.Base(args[0]), preview, token, file, info.Size())
		}
		r, err := upload(true, "")
		if err != nil {
			return err
		}
		if !jsonOutput {
			if err := writePersonImport(cmd, r); err != nil {
				return err
			}
			if !yes {
				if _, err := fmt.Fprint(cmd.OutOrStdout(), "Save these contacts? [y/N] "); err != nil {
					return fmt.Errorf("write confirmation: %w", err)
				}
				scanner := bufio.NewScanner(cmd.InOrStdin())
				if !scanner.Scan() {
					if err := scanner.Err(); err != nil {
						return fmt.Errorf("read confirmation: %w", err)
					}
					return errors.New("no confirmation input (stdin closed), use --yes to save")
				}
				if !isYesAnswer(strings.ToLower(strings.TrimSpace(scanner.Text()))) {
					cmd.Println("Nothing saved.")
					return nil
				}
			}
		}
		if yes || !jsonOutput {
			r, err = upload(false, r.PreviewToken)
			if err != nil {
				return err
			}
		}
		if jsonOutput {
			return json.MarshalEncode(jsontext.NewEncoder(cmd.OutOrStdout()), r)
		}
		return writePersonImport(cmd, r)
	}
	return cmd
}

func writePersonImport(cmd *cobra.Command, r *store.PersonImport) error {
	var out strings.Builder
	if r.Status == "preview" {
		out.WriteString("Preview (nothing saved)\n")
		if r.Format == "facebook_json" {
			out.WriteString("A newer Facebook export adds every friend again.\n")
		}
	} else {
		fmt.Fprintf(&out, "Import %d (%s)\n", r.ID, r.Status)
	}
	c := r.Counts
	fmt.Fprintf(&out, "New                  %d\nNew with history     %d\nMatched              %d\nTo review            %d\nFailed               %d\nSkipped              %d\n", c.Created, c.WithHistory, c.Matched, c.Review, c.Failed, c.Skipped)
	for _, item := range r.LeftOut {
		fmt.Fprintf(&out, "Left out %q (%s): %d\n", item.Kind, item.Reason, item.Count)
	}
	for _, e := range r.Entries {
		fmt.Fprintf(&out, "#%d", e.Ordinal)
		if e.Name != "" {
			fmt.Fprintf(&out, " %q", e.Name)
		}
		fmt.Fprintf(&out, ": %s", e.Outcome)
		if e.Error != "" {
			fmt.Fprintf(&out, " (%q)", e.Error)
		}
		out.WriteByte('\n')
	}
	if c.Review > 0 {
		if r.Status == "preview" {
			out.WriteString("Entries to review can create separate profiles.\n")
		} else {
			out.WriteString("Review matches in Possible duplicates or run msgvault identity matches list.\n")
		}
	}
	if _, err := fmt.Fprint(cmd.OutOrStdout(), out.String()); err != nil {
		return fmt.Errorf("write import report: %w", err)
	}
	return nil
}
