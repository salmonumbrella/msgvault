package cmd

import (
	"context"
	"errors"
	"time"

	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/store"
)

const graphCheckInterval = time.Minute

func runMSMailPushListener(ctx context.Context, b emailPushBinding, sched *scheduler.Scheduler, state *invocation, check func(context.Context) (bool, error)) {
	delay := graphCheckInterval
	for waitEmailPushRetry(ctx, delay) {
		changed, err := check(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errEmailPushBinding) {
			state.logger.Info("email push source unavailable; polling fallback retained", "source_id", b.sourceID)
			return
		}
		delay = graphCheckInterval
		if err != nil {
			reason := "delta request failed"
			if throttle, ok := errors.AsType[*msgraph.ThrottledError](err); ok {
				reason = "Graph throttled the request"
				delay = max(delay, throttle.RetryAfter)
			} else if errors.Is(err, msgraph.ErrUnauthorized) || errors.Is(err, msgraph.ErrForbidden) {
				reason = "authentication or configuration failure"
			}
			state.logger.Warn("Graph mail delta check failed; polling fallback retained", "source_id", b.sourceID, "reason", reason)
			continue
		}
		if changed {
			if _, err := sched.WakeAccount(b.identifier); err != nil {
				return
			}
		}
	}
}

func checkMSMail(ctx context.Context, b emailPushBinding, st *store.Store, state *invocation) (bool, error) {
	src, err := b.current(ctx, st)
	if err != nil {
		return false, err
	}
	client, err := graphMailClient(ctx, state, src)
	if err != nil {
		return false, msgraph.ErrUnauthorized
	}
	return client.Changed(ctx, st, b.sourceID)
}
