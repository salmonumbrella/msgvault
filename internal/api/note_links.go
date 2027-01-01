package api

import (
	"context"

	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/linktitles"
	"go.kenn.io/msgvault/internal/store"
)

func (s *Server) saveNoteLinkTitles(ctx context.Context, id int64, body string) {
	st, ok := s.store.(directory.ActivityStore)
	if !ok {
		return
	}
	if cfg, ok := s.currentConfig(); !ok || !cfg.People.Notes.LinkPreviews {
		return
	}
	releaseOperationGate(ctx)
	urls := linktitles.Find(store.NoteTextWithoutMentions(body))
	if len(urls) == 0 {
		return
	}
	// The note has committed. Closing the tab shouldn't lose titles until the next edit.
	ctx = context.WithoutCancel(ctx)
	fetched := linktitles.Fetch(ctx, s.remoteImages, urls[:min(5, len(urls))])
	if len(fetched) == 0 {
		return
	}
	release, err := s.beginMutation("note link titles")(ctx)
	if err != nil {
		s.logger.Warn("Could not acquire write gate for note link titles", "error", err)
		return
	}
	defer release()
	if err := st.SetDailyNoteLinkTitlesContext(ctx, id, body, fetched); err != nil {
		s.logger.Warn("Could not save note link titles")
	}
}
