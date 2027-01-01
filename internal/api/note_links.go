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
	if cfg, ok := s.currentConfig(); !ok || !cfg.People.Notes.LinkPreviews {
		return
	}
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
	titles := make(map[string]string)
	var missing []string
	urls := linktitles.Find(store.NoteTextWithoutMentions(body))
	for _, url := range urls[:min(5, len(urls))] {
		if title, found := saved[id][url]; found {
			titles[url] = title
		} else {
			missing = append(missing, url)
		}
	}
	if len(missing) > 0 {
		fetched := linktitles.Fetch(ctx, s.remoteImages, missing)
		if len(fetched) < len(missing) {
			s.logger.Debug("Some note link titles were unavailable")
		}
		maps.Copy(titles, fetched)
	}
	if maps.Equal(titles, saved[id]) {
		return
	}
	if err := st.SetDailyNoteLinkTitlesContext(ctx, id, body, titles); err != nil {
		s.logger.Warn("Could not save note link titles")
	}
}
