package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

type arrivalStore interface {
	SourceStatusStore
	ChangeFeedWake() <-chan struct{}
	MessageArrivalHead(ctx context.Context) (int64, time.Time, error)
	ListMessageArrivals(ctx context.Context, after, through, floor int64, replies bool, limit int) (store.ChangedMessagePage, error)
	ConversationSourceIDs(ctx context.Context, ids []int64) ([]int64, error)
}

type arrivalScan struct {
	store             arrivalStore
	position          changesPosition
	replies           bool
	head              int64
	result            *ChangesResponse
	availabilityKnown bool
	notLive           bool
	notLiveIDs        []int64
}

func (s *Server) handleArrivals(w http.ResponseWriter, r *http.Request, position changesPosition, startNow bool, filter changesFilter, limit, wait int) {
	st, ok := s.store.(arrivalStore)
	if !ok {
		writeError(w, 503, "feature_unavailable", "Message arrivals are unavailable")
		return
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	scan := arrivalScan{store: st, position: position, replies: filter.ReplyToMessageID > 0}
	var lastPage *ChangesResponse
	for {
		// Subscribe before opening the snapshot. A commit racing with the scan
		// either appears in that snapshot or closes this channel.
		wake := st.ChangeFeedWake()
		scan.result = nil
		req := r.WithContext(r.Context())
		if wait > 0 {
			var release func()
			if lastPage != nil && s.changesSlots != nil {
				waitLimit := s.routeSlotWait
				if waitLimit <= 0 {
					waitLimit = defaultRouteSlotWait
				}
				ctx, cancel := context.WithTimeout(req.Context(), waitLimit)
				err := s.changesSlots.Acquire(ctx, 1)
				cancel()
				if err != nil {
					if req.Context().Err() == nil && s.refreshArrivalGrant(w, req) {
						writeJSON(w, http.StatusOK, lastPage)
					}
					return
				}
				release = func() { s.changesSlots.Release(1) }
			} else {
				var ok bool
				release, ok = s.acquireRouteSlot(w, req, s.changesSlots, "", "")
				if !ok {
					return
				}
			}
			if s.refreshArrivalGrant(w, req) {
				s.readChangesPage(w, req, scan.position, startNow, filter, limit, &scan)
			}
			release()
		} else {
			s.readChangesPage(w, req, scan.position, startNow, filter, limit, &scan)
		}
		page := scan.result
		if page == nil {
			return
		}
		lastPage = page
		startNow = false
		if wait == 0 || page.Count > 0 || !time.Now().Before(deadline) || page.NotLive && !page.HasMore {
			writeJSON(w, http.StatusOK, page)
			return
		}
		if page.HasMore {
			continue
		}
		// No transaction or route slot survives the scan. Always scan once
		// more at the deadline, including for writers outside this daemon.
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (s *Server) refreshArrivalGrant(w http.ResponseWriter, r *http.Request) bool {
	if s.requestAuthentication(r).Grant == nil {
		return true
	}
	auth := s.classifyAPIRequestDirect(r)
	if auth.Grant == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Invalid or missing API key")
		return false
	}
	if _, err := agentReadPermission("listChangedMessages", auth.Grant); err != nil {
		writeAPIHTTPError(w, err)
		return false
	}
	security, _ := securityFromRequest(r)
	security.auth = auth
	*r = *r.WithContext(context.WithValue(r.Context(), requestSecurityContextKey{}, security))
	return true
}

func (a *arrivalScan) read(ctx context.Context, startNow bool, budget int) (store.ChangedMessagePage, error) {
	head, now, err := a.store.MessageArrivalHead(ctx)
	if err != nil {
		return store.ChangedMessagePage{}, err
	}
	a.head = head
	if startNow {
		a.position.arrivalFloor = head
	}
	if startNow || a.position.arrivalPos >= head {
		return store.ChangedMessagePage{ServerTime: now}, nil
	}
	page, err := a.store.ListMessageArrivals(ctx, a.position.arrivalPos, head, a.position.arrivalFloor, a.replies, budget+1)
	page.ServerTime = now
	return page, err
}

func (a *arrivalScan) finish(s *Server, w http.ResponseWriter, r *http.Request, f changesFilter, limit int, page store.ChangedMessagePage, archive, digest string) {
	next := changesPosition{archive: archive, filter: digest, present: true, arrivalPos: max(a.head, a.position.arrivalPos), arrivalFloor: a.position.arrivalFloor}
	var matches []store.ChangedMessage
	more := false
	for i, m := range page.Messages {
		if f.matches(m) {
			matches = append(matches, m)
		}
		if len(matches) == limit || i+1 == s.changeFeedScanBudget() {
			more = i+1 < len(page.Messages)
			if more {
				next.arrivalPos = m.ArrivalPos
			}
			break
		}
	}
	messages, ok := s.changesJSON(w, r, matches)
	if !ok {
		return
	}
	resp := &ChangesResponse{
		Messages: messages, Count: len(messages), HasMore: more,
		NextCursor: encodeArrivalCursor(next), ServerTime: page.ServerTime.UTC().Format(changesTimeLayout),
		NotLive: true,
	}
	if a.availabilityKnown {
		resp.NotLive, resp.NotLiveSourceIDs = a.notLive, a.notLiveIDs
		a.position, a.result = next, resp
		return
	}
	sources, err := a.store.ListSourcesContext(r.Context(), "")
	if err != nil {
		writeChangesError(w, s.changeFeedQueryError(r, err))
		return
	}
	var conversationSources []int64
	if len(f.ConversationIDs) > 0 {
		conversationSources, err = a.store.ConversationSourceIDs(r.Context(), f.ConversationIDs)
		if err != nil {
			writeChangesError(w, s.changeFeedQueryError(r, err))
			return
		}
	}

	var parentSource int64
	if f.ReplyToMessageID != 0 {
		lookup, ok := a.store.(interface {
			MessageSourceID(ctx context.Context, id int64) (int64, error)
		})
		if !ok {
			writeError(w, 503, "feature_unavailable", "Reply source lookup is unavailable")
			return
		}
		parentSource, err = lookup.MessageSourceID(r.Context(), f.ReplyToMessageID)
		if err != nil {
			writeChangesError(w, s.changeFeedQueryError(r, err))
			return
		}
	}
	statuses, ok := s.sourceStatuses(w, r, a.store, sources, func(id int64) bool {
		return (len(f.SourceIDs) == 0 || slices.Contains(f.SourceIDs, id)) && (len(f.ConversationIDs) == 0 || slices.Contains(conversationSources, id)) && (f.ReplyToMessageID == 0 || id == parentSource)
	})
	if !ok {
		return
	}
	for _, status := range statuses {
		live, slow := arrivalSourceAvailability(status, time.Now())
		if live {
			resp.NotLive = false
		}
		if slow {
			resp.NotLiveSourceIDs = append(resp.NotLiveSourceIDs, status.ID)
		}
	}
	a.availabilityKnown, a.notLive, a.notLiveIDs = true, resp.NotLive, resp.NotLiveSourceIDs
	a.position = next
	a.result = resp
}

// Scheduled sources still wait, but a distant or unknown next run is reported.
func arrivalSourceAvailability(status SourceStatus, now time.Time) (live, slow bool) {
	running := status.ActiveSync != nil || status.SchedulerQueued || status.SchedulerPending || status.SchedulerStartedAt != nil
	soon := false
	if status.NextSyncAt != nil {
		at, err := time.Parse(time.RFC3339, *status.NextSyncAt)
		soon = err == nil && !at.After(now.Add(60*time.Second))
	}
	return running || status.Scheduled, !running && !soon
}
