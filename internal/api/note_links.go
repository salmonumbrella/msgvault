package api

import (
	"context"
	"maps"
	"time"

	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/linktitles"
	"go.kenn.io/msgvault/internal/store"
)

func (s *Server) saveNoteLinkTitles(ctx context.Context, id int64, body string) {
	st, ok := s.store.(directory.ActivityStore)
	if !ok {
		return
	}
	// The note has committed. Closing the tab shouldn't lose titles until the next edit.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	saved, err := st.DailyNoteLinkTitlesContext(ctx, []int64{id})
	if err != nil {
		s.logger.Warn("Could not read saved note link titles")
		return
	}
	cfg, ok := s.currentConfig()
	enabled := ok && cfg.People.Notes.LinkPreviews
	if !enabled && len(saved[id]) == 0 {
		return
	}
	titles := make(map[string]string)
	var missing []string
	for _, url := range linktitles.Find(store.NoteTextWithoutMentions(body)) {
		if title, found := saved[id][url]; found {
			titles[url] = title
		} else if enabled {
			missing = append(missing, url)
		}
	}
	if len(missing) > 0 {
		releaseOperationGate(ctx)
		fetched := linktitles.Fetch(ctx, s.remoteImages, missing)
		if len(fetched) < len(missing) {
			s.logger.Debug("Some note link titles were unavailable")
		}
		maps.Copy(titles, fetched)
	}
	if maps.Equal(titles, saved[id]) {
		return
	}
	if len(missing) > 0 {
		done, err := s.beginMutation("save note link titles")(ctx)
		if err != nil {
			s.logger.Warn("Could not acquire write gate for note link titles")
			return
		}
		defer done()
	}
	if err := st.SetDailyNoteLinkTitlesContext(ctx, id, body, titles); err != nil {
		s.logger.Warn("Could not save note link titles")
	}
}
