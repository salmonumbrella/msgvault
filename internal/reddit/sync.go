package reddit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/store"
)

const maxListingPages = 10

var ErrAllFailed = errors.New("every subreddit failed")

type Result struct {
	Name  string
	Added int
	Gap   bool
	Err   error
}

type Syncer struct {
	Store     *store.Store
	Config    config.RedditConfig
	Version   string
	transport http.RoundTripper
}

func (s Syncer) Follow(ctx context.Context, raw string) ([]Result, error) {
	name, err := normalizeName(raw)
	if err != nil {
		return nil, err
	}
	return s.run(ctx, name, true)
}

// Sync checks one followed subreddit or, with an empty name, all of them.
func (s Syncer) Sync(ctx context.Context, raw string) ([]Result, error) {
	var err error
	if raw != "" {
		raw, err = normalizeName(raw)
		if err != nil {
			return nil, err
		}
	}
	return s.run(ctx, raw, false)
}

type run struct {
	client     *client
	st         *store.Store
	sourceID   int64
	writer     *messageimport.Writer
	checkpoint store.Checkpoint
}

func (s Syncer) run(ctx context.Context, name string, follow bool) (results []Result, retErr error) {
	var subs []Subscription
	if name == "" {
		var err error
		subs, err = List(ctx, s.Store)
		if err != nil {
			return nil, err
		}
	} else {
		_, sub, err := lookup(ctx, s.Store, name)
		if err != nil {
			return nil, err
		}
		if sub == nil {
			if !follow {
				return nil, fmt.Errorf("%s is not followed", name)
			}
			sub = &Subscription{Name: name}
		}
		subs = []Subscription{*sub}
	}
	if len(subs) == 0 {
		return nil, nil
	}
	slices.SortStableFunc(subs, func(a, b Subscription) int { return a.CheckedAt.Compare(b.CheckedAt) })
	base := s.transport
	if base == nil {
		base = http.DefaultTransport
	}
	c, err := newClient(ctx, s.Config, s.Version, base)
	if err != nil {
		return nil, err
	}
	source, err := s.Store.GetOrCreateSourceContext(ctx, PublicSourceType, PublicIdentifier)
	if err != nil {
		return nil, err
	}
	if !source.DisplayName.Valid || strings.TrimSpace(source.DisplayName.String) == "" {
		if err := s.Store.UpdateSourceDisplayNameContext(ctx, source.ID, "Reddit subreddits"); err != nil &&
			!errors.Is(err, store.ErrSourceSettingsInvalid) {
			return nil, fmt.Errorf("name Reddit source: %w", err)
		}
	}
	id, err := s.Store.StartSyncContext(ctx, source.ID, PublicSourceType)
	if err != nil {
		return nil, err
	}
	st := s.Store.ScopedToSync(source.ID, id)
	r := run{client: c, st: st, sourceID: source.ID, writer: messageimport.NewWriter(st, source)}
	cp := &r.checkpoint
	defer func() {
		// Finish recording the run even if the request was cancelled.
		cleanup := context.WithoutCancel(ctx)
		if ctx.Err() != nil {
			retErr = errors.Join(ctx.Err(), st.InterruptSyncWithCheckpoint(ctx, id, ctx.Err(), cp))
			return
		}
		if retErr == nil {
			retErr = st.UpdateSyncCheckpointContext(cleanup, id, cp)
		}
		if retErr != nil {
			retErr = errors.Join(retErr, st.FailSyncWithCheckpointContext(cleanup, id, retErr.Error(), cp))
			return
		}
		retErr = st.CompleteSyncAndPreserveSourceCursorContext(cleanup, id, source.ID, "")
	}()
	for _, sub := range subs {
		before := cp.MessagesAdded
		next, err := r.scan(ctx, sub)
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		if err == nil {
			sub = next
			sub.LastError = ""
		} else {
			sub.LastError = err.Error()
		}
		// Failed adds must not create a subscription.
		if err == nil || !sub.CheckedAt.IsZero() {
			sub.CheckedAt = time.Now().UTC()
			err = errors.Join(err, save(ctx, st, source.ID, sub.Name, &sub))
		}
		if err != nil {
			cp.ErrorsCount++
			_ = st.RecordSyncRunItemContext(ctx, store.SyncRunItem{
				SyncRunID: id, SourceMessageID: sub.Name, Phase: "fetch", Status: store.SyncRunItemStatusError,
				ErrorKind: "subreddit_unavailable", ErrorMessage: err.Error(),
			})
		}
		results = append(results, Result{Name: sub.Name, Added: int(cp.MessagesAdded - before), Gap: sub.Gap, Err: err})
	}
	if !follow && len(results) > 0 && int(cp.ErrorsCount) == len(results) {
		return results, ErrAllFailed
	}
	return results, nil
}

// A page of known IDs tolerates deletions at the top of /new. Never publish
// the next page of IDs until the whole scan has been written successfully.
func (r *run) scan(ctx context.Context, sub Subscription) (Subscription, error) {
	var after string
	seen := map[string]bool{}
	var newest []string
	for number := 1; ; number++ {
		page, err := r.client.page(ctx, sub.Name, after)
		if err != nil {
			return sub, err
		}
		ids := make([]string, 0, len(page.Children))
		overlap := false
		for _, ch := range page.Children {
			ids = append(ids, ch.Data.FullID)
			overlap = overlap || slices.Contains(sub.Recent, ch.Data.FullID)
		}
		if after == "" {
			newest = ids
		}
		if err := r.archive(ctx, sub.Name, page, ids); err != nil {
			return sub, err
		}
		more := !sub.CheckedAt.IsZero() && !overlap && page.After != ""
		if more && (seen[page.After] || len(ids) == 0) {
			return sub, errors.New("subreddit pagination stalled")
		}
		if !more || number == maxListingPages {
			if len(newest) > 0 {
				sub.Gap = sub.Gap || more || (len(sub.Recent) > 0 && !overlap)
				sub.Recent = newest
			}
			return sub, nil
		}
		after = page.After
		seen[after] = true
	}
}

func (r *run) archive(ctx context.Context, name string, page listing, ids []string) error {
	exists, err := r.st.MessageExistsBatchContext(ctx, r.sourceID, ids)
	if err != nil {
		return err
	}
	for _, ch := range page.Children {
		p := ch.Data
		r.checkpoint.MessagesProcessed++
		if _, ok := exists[p.FullID]; ok || p.removed() {
			continue
		}
		m, err := p.message(name)
		if err != nil {
			return err
		}
		write, err := r.writer.Write(ctx, m)
		// Stats refresh can fail after the post has committed.
		if write.Created {
			r.checkpoint.MessagesAdded++
		}
		if err != nil {
			return fmt.Errorf("archive %s: %w", p.FullID, err)
		}
		exists[p.FullID] = write.MessageID
	}
	return nil
}
