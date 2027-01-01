package cmd

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
)

func init() { personCmd.AddCommand(newPersonImportCommand()) }

func newPersonImportCommand() *cobra.Command {
	var format string
	var preview, jsonOutput bool
	cmd := &cobra.Command{Use: "import <file>", Short: "Save people from a contacts export", Args: cobra.ExactArgs(1)}
	cmd.Flags().StringVar(&format, "format", "", "Contact file format (vcard, google-csv, linkedin-csv, facebook-json)")
	cmd.Flags().BoolVar(&preview, "dry-run", false, "Preview the report without saving changes")
	cmd.Flags().BoolVar(&jsonOutput, flagJSON, false, "Print the import report as JSON")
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
		r, err := client.ImportPeopleFile(cmd.Context(), strings.ReplaceAll(format, "-", "_"), filepath.Base(args[0]), preview, file, info.Size())
		if err != nil {
			return err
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
	} else {
		fmt.Fprintf(&out, "Import %d (%s)\n", r.ID, r.Status)
	}
	c := r.Counts
	fmt.Fprintf(&out, "New                  %d\nNew with history     %d\nMatched              %d\nTo review            %d\nFailed               %d\nSkipped              %d\n", c.Created, c.WithHistory, c.Matched, c.Review, c.Failed, c.Skipped)
	for _, k := range slices.Sorted(maps.Keys(r.Omitted)) {
		fmt.Fprintf(&out, "Left out %q: %d\n", k, r.Omitted[k])
	}
	for _, e := range r.Entries {
		fmt.Fprintf(&out, "#%d %q: %s", e.Ordinal, e.Name, e.Outcome)
		if e.Error != "" {
			fmt.Fprintf(&out, " (%q)", e.Error)
		}
		if len(e.Unapplied) > 0 {
			fmt.Fprintf(&out, " unapplied %q", e.Unapplied)
		}
		out.WriteByte('\n')
	}
	if _, err := fmt.Fprint(cmd.OutOrStdout(), out.String()); err != nil {
		return fmt.Errorf("write import report: %w", err)
	}
	return nil
}
