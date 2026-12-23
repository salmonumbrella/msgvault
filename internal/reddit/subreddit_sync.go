package reddit

import (
	"context"
	"errors"
	"fmt"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/store"
	"slices"
	"time"
)

const maxPages = 10

type SubredditResult struct {
	Name                  string
	Items, Added, Skipped int
	Truncated             bool
	Err                   error
}
type Summary struct {
	Subreddits []SubredditResult
}

func (s Summary) Added() int {
	n := 0
	for _, r := range s.Subreddits {
		n += r.Added
	}
	return n
}
func (s Summary) Failed() int {
	n := 0
	for _, r := range s.Subreddits {
		if r.Err != nil {
			n++
		}
	}
	return n
}
func (s Summary) SourceErr() error {
	if len(s.Subreddits) > 0 && s.Failed() == len(s.Subreddits) {
		return ErrEverySubredditFailed
	}
	return nil
}

type SubredditSyncer struct {
	store  *store.Store
	client *Client
}

func NewSubredditSyncer(st *store.Store, client *Client) *SubredditSyncer {
	return &SubredditSyncer{st, client}
}

type subredditRun struct {
	syncer     *SubredditSyncer
	source     *store.Source
	scoped     *store.Store
	syncID     int64
	writer     *messageimport.Writer
	checkpoint *store.Checkpoint
	summary    Summary
}

func (s *SubredditSyncer) Follow(ctx context.Context, names []string) (Summary, error) {
	return s.scan(ctx, names, true)
}
func (s *SubredditSyncer) Sync(ctx context.Context, names []string) (Summary, error) {
	return s.scan(ctx, names, false)
}
func (s *SubredditSyncer) scan(ctx context.Context, names []string, follow bool) (Summary, error) {
	registry := NewSubredditRegistry(s.store)
	states, err := registry.List(ctx)
	if err != nil {
		return Summary{}, err
	}
	selected := []SubredditState{}
	if len(names) == 0 && !follow {
		for _, state := range states {
			if state.Followed() {
				selected = append(selected, state)
			}
		}
	}
	for _, raw := range names {
		name, err := NormalizeSubreddit(raw)
		if err != nil {
			return Summary{}, err
		}
		state := SubredditState{Name: name}
		index := slices.IndexFunc(states, func(s SubredditState) bool { return s.Name == name })
		if index >= 0 {
			state = states[index]
		}
		if !follow && (index < 0 || !state.Followed()) {
			return Summary{}, fmt.Errorf("%s is not followed", name)
		}
		selected = append(selected, state)
	}
	return s.run(ctx, registry, !follow, func(ctx context.Context, r *subredditRun) {
		for _, state := range selected {
			if ctx.Err() != nil {
				return
			}
			result := r.subreddit(ctx, registry, state, follow)
			if ctx.Err() != nil {
				return
			}
			r.summary.Subreddits = append(r.summary.Subreddits, result)
			if result.Err != nil {
				r.checkpoint.ErrorsCount++
				_ = r.scoped.RecordSyncRunItemContext(ctx, store.SyncRunItem{SyncRunID: r.syncID, SourceMessageID: state.Name, Phase: "fetch", Status: store.SyncRunItemStatusError, ErrorKind: "subreddit_failed", ErrorMessage: result.Err.Error()})
			}
		}
	})
}
func (s *SubredditSyncer) run(
	ctx context.Context, registry *SubredditRegistry, outages bool, body func(context.Context, *subredditRun),
) (summary Summary, retErr error) {
	source, err := registry.Source(ctx)
	if err != nil {
		return Summary{}, err
	}
	syncID, err := s.store.StartSyncContext(ctx, source.ID, SourceType)
	if err != nil {
		return Summary{}, fmt.Errorf("start subreddit sync: %w", err)
	}
	scoped := s.store.ScopedToSync(source.ID, syncID)
	run := &subredditRun{
		syncer:     s,
		source:     source,
		scoped:     scoped,
		syncID:     syncID,
		writer:     messageimport.NewWriter(scoped, source),
		checkpoint: &store.Checkpoint{},
	}
	defer func() {
		summary = run.summary
		// The run's outcome must be recorded even when the sync was canceled.
		cleanup := context.WithoutCancel(ctx)
		if ctx.Err() != nil {
			if retErr == nil {
				retErr = ctx.Err()
			}
			retErr = errors.Join(retErr, scoped.InterruptSyncWithCheckpoint(ctx, syncID, retErr, run.checkpoint))
			return
		}
		if retErr != nil {
			retErr = errors.Join(retErr, scoped.FailSyncWithCheckpointContext(cleanup, syncID, retErr.Error(), run.checkpoint))
			return
		}
		if err := scoped.UpdateSyncCheckpointContext(cleanup, syncID, run.checkpoint); err != nil {
			retErr = fmt.Errorf("checkpoint subreddit sync: %w", err)
			retErr = errors.Join(retErr, scoped.FailSyncWithCheckpointContext(cleanup, syncID, retErr.Error(), run.checkpoint))
			return
		}
		// Each subreddit keeps its own overlap, so the source has no cursor to
		// publish; completing through the source records when it last synced.
		if err := scoped.CompleteSyncAndPreserveSourceCursorContext(cleanup, syncID, source.ID, ""); err != nil {
			retErr = fmt.Errorf("complete subreddit sync: %w", err)
		}
	}()
	body(ctx, run)
	if outages && ctx.Err() == nil {
		return run.summary, run.summary.SourceErr()
	}
	return run.summary, nil
}

func (r *subredditRun) subreddit(ctx context.Context, registry *SubredditRegistry, state SubredditState, follow bool) (result SubredditResult) {
	result.Name = state.Name
	var recent []string
	defer func() {
		if ctx.Err() != nil || state.AddedAt == nil {
			return
		}
		_, err := (&SubredditRegistry{r.scoped}).update(ctx, r.source, state.Name, func(current *SubredditState) {
			now := time.Now().UTC()
			current.CheckedAt = &now
			current.LastError = ""
			if result.Err != nil {
				current.LastError = result.Err.Error()
			} else if len(recent) > 0 {
				// An empty listing keeps the last posts to meet on the next scan.
				current.Recent = recent
			}
		})
		result.Err = errors.Join(result.Err, err)
	}()
	after := ""
	overlap := false
	for pageNo := range maxPages {
		page, err := r.syncer.client.page(ctx, state.Name, after)
		if err != nil {
			result.Err = err
			return result
		}
		if follow && pageNo == 0 {
			state, err = registry.Add(ctx, state.Name)
			if err != nil {
				result.Err = err
				return result
			}
		}
		for i, child := range page.Data.Children {
			post := child.Data
			if pageNo == 0 && i < 5 {
				recent = append(recent, post.Name)
			}
			if slices.Contains(state.Recent, post.Name) {
				overlap = true
			}
			result.Items++
			r.checkpoint.MessagesProcessed++
			if post.removed() {
				result.Skipped++
				continue
			}
			wrote, err := r.writer.Write(ctx, post.message(state.Name))
			// One post the archive can't store must not block every later scan.
			if errors.Is(err, messageimport.ErrValidation) {
				result.Skipped++
				_ = r.scoped.RecordSyncRunItemContext(ctx, store.SyncRunItem{
					SyncRunID: r.syncID, SourceMessageID: post.Name, Phase: "ingest",
					Status: store.SyncRunItemStatusSkipped, ErrorKind: "subreddit_post_invalid", ErrorMessage: err.Error(),
				})
				continue
			}
			if err != nil {
				result.Err = err
				return result
			}
			if wrote.Created {
				result.Added++
				r.checkpoint.MessagesAdded++
			}
		}
		// With no earlier posts to meet, the newest page is the whole scan; after a check it may miss posts.
		if len(state.Recent) == 0 || overlap {
			result.Truncated = len(state.Recent) == 0 && state.CheckedAt != nil && page.Data.After != ""
			return result
		}
		if page.Data.After == "" {
			break
		}
		after = page.Data.After
	}
	// The listing or the page budget ended before the last scan's posts.
	result.Truncated = true
	return result
}
