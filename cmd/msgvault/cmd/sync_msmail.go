package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"go.kenn.io/msgvault/internal/identityops"
	"go.kenn.io/msgvault/internal/microsoft"
	"go.kenn.io/msgvault/internal/msmail"
	"go.kenn.io/msgvault/internal/store"
)

// msmailQPS is the Graph mail request rate. Microsoft documents 10,000
// requests per 10 minutes per mailbox; 15 per second stays under it.
const msmailQPS = 15

func newGraphMailManager(state *invocation, src *store.Source) (*microsoft.GraphManager, error) {
	app, dir, err := microsoftMailApp(state.cfg, sourceOAuthApp(src))
	if err != nil {
		return nil, err
	}
	return microsoft.NewGraphMailManager(app.ClientID, app.EffectiveTenantID(), app.EffectiveRedirectURI(), dir, state.logger), nil
}

func newGraphMailWriteManager(state *invocation, src *store.Source) (*microsoft.GraphManager, error) {
	app, dir, err := microsoftMailApp(state.cfg, sourceOAuthApp(src))
	if err != nil {
		return nil, err
	}
	return microsoft.NewGraphMailWriteManager(app.ClientID, app.EffectiveTenantID(), app.EffectiveRedirectURI(), dir, state.logger), nil
}

func graphMailClient(ctx context.Context, state *invocation, src *store.Source) (*msmail.Client, error) {
	mgr, err := newGraphMailManager(state, src)
	if err != nil {
		return nil, err
	}
	email := src.Identifier
	tokenFn, err := mgr.TokenSource(ctx, email)
	if err != nil {
		return nil, err
	}
	return msmail.NewClient(msmail.GraphBaseURL, tokenFn, msmailQPS), nil
}

// runMSMailSync syncs one Graph mail account. The first run downloads every
// folder; later runs fetch only the changes.
func runMSMailSync(ctx context.Context, s *store.Store, src *store.Source, progress func(string), state *invocation) (*msmail.Summary, error) {
	return importMSMail(ctx, s, src, progress, state, nil, graphMailClient)
}

type graphMailFactory func(context.Context, *invocation, *store.Source) (*msmail.Client, error)

func importMSMail(ctx context.Context, s *store.Store, src *store.Source, progress func(string), state *invocation, bound *msmail.BoundImport, factory graphMailFactory) (*msmail.Summary, error) {
	cfg := state.cfg
	client, err := factory(ctx, state, src)
	if err != nil {
		return nil, err
	}
	return msmail.Import(ctx, s, client, msmail.Options{
		Email:          src.Identifier,
		Bound:          bound,
		AttachmentsDir: cfg.AttachmentsDir(),
		RelayedSenders: cfg.RelayedSenders,
		Progress:       progress,
	}, state.logger)
}

// runScheduledMSMailSync is the daemon path. Like runScheduledTeamsSync, it
// seeds the "me" identity and runs pending migrations before the sync.
func runScheduledMSMailSync(ctx context.Context, src *store.Source, s *store.Store, state *invocation) error {
	_, err := scheduledMSMail(ctx, src, s, state, nil, graphMailClient)
	return err
}

func bindCronMSMail(ctx context.Context, src *store.Source, s *store.Store) (*emailPushBinding, error) {
	current, token, err := s.BindEmailPushSource(ctx, src.ID)
	if err != nil {
		return nil, err
	}
	if current.SourceType != sourceTypeMSMail || current.Identifier != src.Identifier {
		return nil, errEmailPushBinding
	}
	return &emailPushBinding{sourceID: src.ID, sourceType: sourceTypeMSMail, identifier: src.Identifier, token: token}, nil
}

func scheduledMSMail(ctx context.Context, src *store.Source, s *store.Store, state *invocation, binding *emailPushBinding, factory graphMailFactory) (sum *msmail.Summary, err error) {
	cron := binding == nil
	// Cron and wake imports share the mailbox budget with delta checks.
	// Wait before taking source ownership, so cancellation leaves no run.
	if gate := state.graphMailGates[src.ID]; gate != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if cron {
			// Pin the current incarnation across the wait, even after a listener retired.
			binding, err = bindCronMSMail(ctx, src, s)
			if err != nil {
				return nil, err
			}
		}

		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var bound *msmail.BoundImport
	if binding != nil {
		var execution *store.SyncExecution
		execution, err = s.AcquireEmailPushExecution(ctx, binding.sourceID, binding.token)
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, execution.Release()) }()
		src, err = binding.current(ctx, s)
		if err != nil {
			return nil, err
		}
		bound = &msmail.BoundImport{Execution: execution, Current: binding.current}
	}
	if cron {
		identityops.ConfirmDefaultIdentity(ctx, io.Discard, s, src.ID, src.Identifier, src.Identifier, "account-identifier", state.logger)
		if err := runPostSourceCreateMigrationsForInvocation(ctx, s, state); err != nil {
			return nil, fmt.Errorf("post-source-create migrations: %w", err)
		}
	}
	return importMSMail(ctx, s, src, nil, state, bound, factory)
}

func writeMSMailSyncSummary(out io.Writer, email string, sum *msmail.Summary) {
	_, _ = fmt.Fprintf(out, "\nMicrosoft Graph mail sync complete for %s\n", email)
	_, _ = fmt.Fprintf(out, "  Duration:        %s\n", sum.Duration.Round(time.Second))
	_, _ = fmt.Fprintf(out, "  Folders:         %d\n", sum.Folders)
	_, _ = fmt.Fprintf(out, "  Messages added:  %d\n", sum.Added)
	_, _ = fmt.Fprintf(out, "  Updated:         %d\n", sum.Updated)
	_, _ = fmt.Fprintf(out, "  Moved:           %d\n", sum.Moved)
	_, _ = fmt.Fprintf(out, "  Deleted:         %d\n", sum.Deleted)
	if sum.Errors > 0 {
		_, _ = fmt.Fprintf(out, "  Errors:          %d\n", sum.Errors)
	}
}
