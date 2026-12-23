package cmd

import (
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/reddit"
	"strings"
	"text/tabwriter"
)

// redditSyncAction names the subreddit sync subcommand.
const redditSyncAction = "sync"

func newSubredditCmd(action string) *cobra.Command {
	use := action
	switch action {
	case "add", "remove":
		use += " <r/name>..."
	case redditSyncAction:
		use += " [r/name]..."
	}
	command := &cobra.Command{Use: use, Short: map[string]string{
		"add":            "Follow public subreddits and archive recent posts",
		cmdUseList:       "List followed subreddits and their status",
		"remove":         "Stop following subreddits; keep archived posts",
		redditSyncAction: "Archive new posts from followed subreddits",
	}[action]}
	if action == "add" || action == "remove" {
		command.Args = cobra.MinimumNArgs(1)
	}
	if action == cmdUseList {
		command.Args = cobra.NoArgs
		command.Flags().Bool("all", false, "include removed subreddits")
	}
	command.RunE = func(cmd *cobra.Command, args []string) error {
		if !isDaemonCLISubprocess() {
			return runDaemonCLICommandHTTPFromCobra(cmd, args)
		}
		state := invocationFromCommand(cmd)
		if state == nil || state.cfg == nil {
			return errors.New("configuration is unavailable")
		}
		var client *reddit.Client
		if action == "add" || action == redditSyncAction {
			credentials := state.cfg.Reddit
			if strings.TrimSpace(credentials.ClientID) == "" || strings.TrimSpace(credentials.Contact) == "" {
				return errors.New("set [reddit] client_id, contact and client_secret_file or client_secret_env")
			}
			secret, err := state.cfg.RedditClientSecret()
			if err != nil {
				return err
			}
			client = reddit.NewClient(credentials.ClientID, secret, "server:msgvault:"+Version+" (by "+credentials.Contact+")")
		}
		s, cleanup, err := openWritableStoreAndInitForIngestInvocation(cmd.Context(), state)
		if err != nil {
			return err
		}
		defer cleanup()
		registry := reddit.NewSubredditRegistry(s)
		if action == cmdUseList {
			list, err := registry.List(cmd.Context())
			if err != nil {
				return err
			}
			all, err := cmd.Flags().GetBool("all")
			if err != nil {
				return fmt.Errorf("read --all flag: %w", err)
			}
			shown := []reddit.SubredditState{}
			for _, entry := range list {
				if all || entry.Followed() {
					shown = append(shown, entry)
				}
			}
			if len(shown) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No subreddits followed. Add one with msgvault source reddit add r/<name>.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "SUBREDDIT\tLAST CHECK\tSTATUS")
			for _, entry := range shown {
				checked, status := "never", "ok"
				if entry.CheckedAt != nil {
					checked = entry.CheckedAt.Local().Format("2006-01-02 15:04")
				}
				switch {
				case !entry.Followed():
					status = "removed"
				case entry.LastError != "":
					status = "error: " + entry.LastError
				case entry.CheckedAt == nil:
					status = "waiting for sync"
				}
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", entry.Name, checked, status)
			}
			return w.Flush()
		}
		if action == "remove" {
			var failures []error
			for _, name := range args {
				entry, err := registry.Remove(cmd.Context(), name)
				if err != nil {
					failures = append(failures, err)
					continue
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Stopped following %s; its archived posts stay.\n", entry.Name)
			}
			return errors.Join(failures...)
		}
		ctx, stop := withInterruptCancel(cmd, "\nInterrupted. Saving subreddit progress...")
		defer stop()
		syncer := reddit.NewSubredditSyncer(s, client)
		var summary reddit.Summary
		if action == "add" {
			summary, err = syncer.Follow(ctx, args)
			err = errors.Join(err, runPostSourceCreateMigrationsForInvocation(ctx, s, state))
		} else {
			summary, err = syncer.Sync(ctx, args)
			err = recordSyncAttempt(ctx, reddit.SourceType, reddit.SourceIdentifier, err)
		}
		for _, result := range summary.Subreddits {
			if result.Err != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: failed: %v\n", result.Name, result.Err)
				continue
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: %d new of %d posts", result.Name, result.Added, result.Items)
			if result.Skipped > 0 {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), ", %d skipped", result.Skipped)
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
			if result.Truncated {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: may have missed posts\n", result.Name)
			}
		}
		if len(summary.Subreddits) > 1 {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%d subreddits, %d new posts\n", len(summary.Subreddits), summary.Added())
		}
		if summary.Failed() > 0 && !errors.Is(err, reddit.ErrEverySubredditFailed) {
			err = errors.Join(err, fmt.Errorf("%d subreddits failed", summary.Failed()))
		}
		return errors.Join(err, rebuildCacheAfterManualSync(state.cfg.DatabaseDSN(), state))
	}
	if action == "add" || action == redditSyncAction {
		return addManualSyncCacheFlags(command)
	}
	return command
}
func init() {
	registerMetaSourceProvider("reddit", "Follow public subreddits", newSubredditCmd("add"), newSubredditCmd(cmdUseList), newSubredditCmd("remove"), newSubredditCmd(redditSyncAction))
}
