package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/macoscalls"
	"go.kenn.io/msgvault/internal/sqliteutil"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func init() {
	calls := &cobra.Command{Use: "calls", Short: "Import call history"}
	calls.AddCommand(newImportMacOSCallsCmd())
	rootCmd.AddCommand(calls)
}

func newImportMacOSCallsCmd() *cobra.Command {
	var path, email string
	cmd := &cobra.Command{
		Use:   "import-macos",
		Short: "Import local macOS Phone and FaceTime history",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			account, err := apiimport.NormalizeEmail("account-email", email)
			if err != nil {
				return validationErr(cmd, err)
			}
			dbPath := path
			if dbPath == "" {
				if cmd.Flags().Changed("db-path") {
					return validationErr(cmd, errors.New("--db-path must not be empty"))
				}
				home, err := os.UserHomeDir()
				if err != nil {
					return err
				}
				dbPath = filepath.Join(home, "Library", "Application Support", "CallHistoryDB", "CallHistory.storedata")
			}
			client, _, err := OpenHTTPStore(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()
			client.SetBusyNotifier(func(string) {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Daemon is busy. Waiting to retry (Ctrl+C to cancel).")
			})
			return importMacOSCalls(cmd.Context(), client, dbPath, account, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&email, "account-email", "", "Your account email for this call history")
	cmd.Flags().StringVar(&path, "db-path", "", "Path to CallHistory.storedata (defaults to the local macOS call database)")
	_ = cmd.MarkFlagRequired("account-email")
	return cmd
}

func importMacOSCalls(ctx context.Context, client *daemonclient.Client, path, email string, out, stderr io.Writer) error {
	skipped := 0
	requests, err := macoscalls.Read(ctx, path, email, func(n int, field string) {
		skipped++
		_, _ = fmt.Fprintf(stderr, "Skipping row %d: invalid %s\n", n, field)
	})
	if err != nil {
		if errors.Is(err, os.ErrPermission) || sqliteutil.IsSQLitePermissionError(err) {
			return &cliError{
				Kind:     cliUnavailableKind,
				Code:     "permission_denied",
				ExitCode: apiExitCodes["permission_denied"],
				Message:  fmt.Sprintf("grant your terminal Full Disk Access in macOS System Settings and restart it: %v", err),
				Err:      err,
			}
		}
		return inputNotFoundErr(path, err)
	}
	created, existing := 0, 0
	defer func() {
		_, _ = fmt.Fprintf(out, "%d created, %d already archived\n", created, existing)
	}()
	_, _ = fmt.Fprintf(stderr, "Importing %d calls...\n", len(requests))
	for _, req := range requests {
		result, err := client.ImportMessage(ctx, req)
		if err != nil {
			return err
		}
		if result.Status == generated.MessageImportResponseStatusCreated {
			created++
		} else {
			existing++
		}
	}
	if skipped > 0 {
		return fmt.Errorf("skipped %d invalid call records", skipped)
	}
	return nil
}
