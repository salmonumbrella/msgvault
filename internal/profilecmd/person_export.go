package profilecmd

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/clioutput"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/fileutil"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (r Runtime) Export() *cobra.Command {
	var ids []string
	var all bool
	var output string
	cmd := &cobra.Command{
		Use:   "export (--id ID... | --all) [--output FILE]",
		Short: "Save people to a contact file (vCard 4.0)",
		Long: `Write saved people as vCard 4.0 cards to stdout or a file.

Details msgvault guessed and sensitive fields such as Notes stay out. Anyone
left without a name, employer, email address or phone number is skipped. The
counts are printed to stderr.`,
		Example: `  msgvault person export --id 7 --id 8 --output people.vcf
  msgvault person export --all --output everyone.vcf`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if all == (len(ids) > 0) {
				return r.UsageError(cmd, errors.New("choose either --id or --all"))
			}
			options := &generated.ExportPeopleVCardsRequestOptions{}
			if !all {
				seen := map[int64]bool{}
				for i, raw := range ids {
					id, err := r.PositiveID(cmd, raw, personValue)
					if err != nil {
						return err
					}
					if seen[id] || len(ids) > 500 {
						return r.UsageError(cmd, errors.New("provide up to 500 distinct person IDs"))
					}
					seen[id] = true
					ids[i] = strconv.FormatInt(id, 10)
				}
				options.Query = &generated.ExportPeopleVCardsQuery{Ids: new(strings.Join(ids, ","))}
			}
			client, err := r.Open(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()
			resp, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.ExportPeopleVCardsResp, error) {
				return api.ExportPeopleVCardsWithResponse(cmd.Context(), options)
			})
			if err != nil {
				return err
			}
			h := resp.Headers200
			var counts [3]int64
			for i, raw := range []string{h.XMsgvaultCardsWritten, h.XMsgvaultDetailsOmitted, h.XMsgvaultPeopleSkipped} {
				n, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || n < 0 {
					return errors.New("invalid vCard export counts")
				}
				counts[i] = n
			}
			written, omitted, skipped := counts[0], counts[1], counts[2]
			if written > 0 {
				if !cmd.Flags().Changed("output") {
					_, err = cmd.OutOrStdout().Write(resp.Body)
				} else {
					err = fileutil.SecureReplaceFile(output, resp.Body, 0600)
				}
				if err != nil {
					return err
				}
			}
			_, err = fmt.Fprintf(cmd.ErrOrStderr(), "%d %s written, %d %s left out, %d %s skipped.\n",
				written, clioutput.Plural(written, "card", "cards"),
				omitted, clioutput.Plural(omitted, "detail", "details"),
				skipped, clioutput.Plural(skipped, "person", "people"))
			if err != nil {
				return fmt.Errorf("write export counts: %w", err)
			}
			if written == 0 && output != "" {
				if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "No file was saved."); err != nil {
					return fmt.Errorf("write export notice: %w", err)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&ids, "id", nil, "ID of a saved person (repeat for up to 500 people)")
	cmd.Flags().BoolVar(&all, "all", false, "Export all saved people")
	cmd.Flags().StringVar(&output, "output", "", "Write to FILE instead of stdout, replacing an existing file")
	return cmd
}
