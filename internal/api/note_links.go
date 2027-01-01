package api

import (
	"context"
	"maps"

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
	ctx = context.WithoutCancel(ctx)
	saved, err := st.DailyNoteLinkTitlesContext(ctx, []int64{id})
	if err != nil {
		s.logger.Warn("Could not read saved note link titles")
		return
	}
	titles := make(map[string]string)
	urls := linktitles.Find(store.NoteTextWithoutMentions(body))
	urls = urls[:min(5, len(urls))]
	for _, url := range urls {
		if title, found := saved[id][url]; found {
			titles[url] = title
		}
	}
	save := func() {
		if err := st.SetDailyNoteLinkTitlesContext(ctx, id, body, titles); err != nil {
			s.logger.Warn("Could not save note link titles")
		}
	}
	if len(titles) < len(saved[id]) {
		save()
	}
	if len(urls) == 0 {
		return
	}
	if cfg, ok := s.currentConfig(); !ok || !cfg.People.Notes.LinkPreviews {
		return
	}
	releaseOperationGate(ctx)
	fetched := linktitles.Fetch(ctx, s.remoteImages, urls)
	if len(fetched) == 0 {
		return
	}
	release, err := s.beginMutation("note link titles")(ctx)
	if err != nil {
		s.logger.Warn("Could not acquire write gate for note link titles", "error", err)
		return
	}
	defer release()
	maps.Copy(titles, fetched)
	save()
}
