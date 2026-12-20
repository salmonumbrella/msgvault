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
		scan, cancel := context.WithTimeout(ctx, graphCheckInterval)
		changed, err := check(scan)
		cancel()
		if ctx.Err() != nil || errors.Is(err, errEmailPushBinding) {
			return
		}
		delay = graphCheckInterval
		if err != nil {
			if throttle, ok := errors.AsType[*msgraph.ThrottledError](err); ok {
				delay = max(delay, throttle.RetryAfter)
			}
			state.logger.Warn("Graph mail delta check failed; polling fallback retained", "source_id", b.sourceID)
			continue
		}
		if changed {
			if _, err := sched.WakeAccount(b.identifier); err != nil {
				return
			}
		}
	}
}

func checkMSMail(ctx context.Context, b emailPushBinding, st *store.Store, state *invocation, factory graphMailFactory) (bool, error) {
	// A busy mailbox is already catching up. Don't queue a redundant scan.
	gate := state.graphMailGates[b.sourceID]
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	default:
		return false, nil
	}
	src, err := b.current(ctx, st)
	if err != nil {
		return false, err
	}
	client, err := factory(ctx, state, src)
	if err != nil {
		return false, err
	}
	changed, err := client.Changed(ctx, st, b.sourceID)
	if err != nil || !changed {
		return false, err
	}
	_, err = b.current(ctx, st)
	return err == nil, err
}
