package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/reddit"
	"go.kenn.io/msgvault/internal/store"
)

func init() {
	registerMetaSourceProvider("reddit", "Follow public subreddits",
		addManualSyncCacheFlags(&cobra.Command{Use: "add r/name", Short: "Follow a public subreddit and archive its recent posts", Args: cobra.ExactArgs(1), RunE: runReddit}),
		&cobra.Command{Use: "list", Short: "List followed subreddits and their status", Args: cobra.NoArgs, RunE: runReddit},
		&cobra.Command{Use: "remove r/name", Short: "Stop following a subreddit and keep archived posts", Args: cobra.ExactArgs(1), RunE: runReddit},
		addManualSyncCacheFlags(&cobra.Command{Use: "sync [r/name]", Short: "Archive new posts from one or all followed subreddits", Args: cobra.MaximumNArgs(1), RunE: runReddit}))
}

func redditSyncer(st *store.Store, state *invocation) reddit.Syncer {
	cfg := state.cfg.Reddit
	cfg.ClientSecretFile = state.cfg.ResolveCredentialPath(cfg.ClientSecretFile)
	return reddit.Syncer{Store: st, Config: cfg, Version: Version}
}

func runReddit(cmd *cobra.Command, args []string) error {
	if !isDaemonCLISubprocess() {
		return runDaemonCLICommandHTTPFromCobra(cmd, args)
	}
	state := invocationFromCommand(cmd)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	out := cmd.OutOrStdout()
	if cmd.Name() == "list" {
		st, cleanup, err := openReadOnlyStoreForInvocation(cmd.Context(), state)
		if err != nil {
			return err
		}
		defer cleanup()
		subs, err := reddit.List(cmd.Context(), st)
		if err != nil {
			return err
		}
		return printSubreddits(out, subs)
	}
	st, cleanup, err := openWritableStoreAndInitForIngestInvocation(cmd.Context(), state)
	if err != nil {
		return err
	}
	defer cleanup()
	var name string
	if len(args) > 0 {
		name = args[0]
		if name == "" {
			return errors.New("expected r/name")
		}
	}
	if cmd.Name() == "remove" {
		if err := reddit.Remove(cmd.Context(), st, name); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Stopped following %s. Archived posts remain searchable.\n", name)
		if err != nil {
			return fmt.Errorf("write removal confirmation: %w", err)
		}
		return nil
	}
	ctx, stop := withInterruptCancel(cmd, "\nInterrupted. Saving Reddit progress...")
	defer stop()
	syncer := redditSyncer(st, state)
	var results []reddit.Result
	if cmd.Name() == "add" {
		results, err = syncer.Follow(ctx, name)
		err = errors.Join(err, runPostSourceCreateMigrationsForInvocation(ctx, st, state))
	} else {
		results, err = syncer.Sync(ctx, name)
		err = recordSyncAttempt(ctx, reddit.PublicSourceType, reddit.PublicIdentifier, err)
	}
	if err == nil && len(results) == 0 {
		return printSubreddits(out, nil)
	}
	failed := 0
	for _, r := range results {
		if r.Err != nil {
			failed++
			_, _ = fmt.Fprintf(out, "%s failed: %v\n", r.Name, r.Err)
			continue
		}
		_, _ = fmt.Fprintf(out, "%s: %d new %s\n", r.Name, r.Added, plural(int64(r.Added), "post", "posts"))
		if r.Gap {
			_, _ = fmt.Fprintln(out, "Warning: possible gap in archived posts.")
		}
	}
	if failed > 0 && err == nil {
		err = fmt.Errorf("%d of %d subreddits failed", failed, len(results))
	}
	return err
}

func printSubreddits(out io.Writer, subs []reddit.Subscription) error {
	if len(subs) == 0 {
		_, err := fmt.Fprintln(out, "No subreddits followed. Add one with msgvault source reddit add r/name.")
		if err != nil {
			return fmt.Errorf("write empty subreddit list: %w", err)
		}
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SUBREDDIT\tLAST CHECK\tSTATUS")
	for _, sub := range subs {
		status := "OK"
		if sub.LastError != "" {
			status = sub.LastError
		} else if sub.Gap {
			status = "Possible gap in archived posts"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", sub.Name, sub.CheckedAt.Format(time.RFC3339), status)
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("write subreddit list: %w", err)
	}
	return nil
}

func shouldScheduleReddit(cfg config.RedditConfig, logger *slog.Logger) bool {
	if cfg.Enabled && cfg.Schedule == "" {
		logger.Warn("Reddit is enabled but has no schedule; set [reddit].schedule to sync automatically")
	}
	return cfg.Enabled && cfg.Schedule != ""
}

func runConfiguredRedditSync(ctx context.Context, st *store.Store) error {
	state := invocationFromContext(ctx)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	syncer := redditSyncer(st, state)
	results, err := syncer.Sync(ctx, "")
	for _, result := range results {
		if result.Err != nil {
			state.logger.WarnContext(ctx, "subreddit sync failed", "subreddit", result.Name, "error", result.Err)
		} else if result.Gap {
			state.logger.WarnContext(ctx, "possible gap in archived posts", "subreddit", result.Name)
		}
	}
	err = recordSyncAttempt(ctx, reddit.PublicSourceType, reddit.PublicIdentifier, err)
	// Refresh the cache for posts already written even after cancellation.
	return errors.Join(err, rebuildCacheAfterScheduledSync(context.WithoutCancel(ctx), reddit.PublicSourceType))
}
