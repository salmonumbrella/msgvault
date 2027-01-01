package directory

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/fileutil"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcardmap"
)

type peopleVCardStore interface {
	ExportPeopleVCardsContext(ctx context.Context, ids []int64, visit func(store.PersonVCardExport) error) error
}

func (resolve Routes) registerPeopleVCards(api huma.API) {
	op := apiwire.NewOperation("exportPeopleVCards", http.MethodGet, "/people/vcards", "Download saved people as vCard 4.0 (owner only)")
	op.Parameters = []*huma.Param{apiwire.QueryStringParam("ids", "Up to 500 unique person IDs, comma-separated in export order. Omit for all saved people.", false)}
	op.Responses = apiwire.BinaryResponsesFor(api, "text/vcard", http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable)
	op.Responses["200"].Headers = map[string]*huma.Param{
		apiprotocol.VCardsWrittenHeader:       {Description: "Cards written", Schema: &huma.Schema{Type: huma.TypeInteger}},
		apiprotocol.VCardDetailsOmittedHeader: {Description: "Inferred or sensitive details left out", Schema: &huma.Schema{Type: huma.TypeInteger}},
		apiprotocol.VCardPeopleSkippedHeader:  {Description: "People skipped for lack of a usable name", Schema: &huma.Schema{Type: huma.TypeInteger}},
	}
	apiwire.RegisterRawRoute(api, op, resolve.bind((*Handler).handleExportPeopleVCards))
}

func exportPersonIDs(raw string) ([]int64, bool) {
	// URL.Query silently discards malformed values, which could export everyone.
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	if !q.Has("ids") {
		return nil, len(q) == 0
	}
	if len(q["ids"]) != 1 {
		return nil, false
	}
	seen := map[int64]bool{}
	var ids []int64
	for part := range strings.SplitSeq(q.Get("ids"), ",") {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 || strings.HasPrefix(part, "+") || seen[id] || len(ids) >= 500 {
			return nil, false
		}
		ids = append(ids, id)
		seen[id] = true
	}
	return ids, true
}

func (s *Handler) handleExportPeopleVCards(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ids, ok := exportPersonIDs(r.URL.RawQuery)
	if !ok {
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_ids", "Expected one list of up to 500 distinct positive person IDs")
		return
	}
	st, ok := s.Store.(peopleVCardStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "persons_unavailable", "Person profiles are unavailable")
		return
	}
	f, err := os.CreateTemp("", "msgvault-people-*.vcf")
	if err != nil {
		s.writeExportError(w, err)
		return
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	if err := fileutil.SecureChmod(f.Name(), 0600); err != nil {
		s.writeExportError(w, err)
		return
	}
	counts, err := writePeopleVCards(r.Context(), st, ids, f)
	if err != nil {
		s.writeExportError(w, err)
		return
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		s.writeExportError(w, err)
		return
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		s.writeExportError(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Type", "text/vcard; charset=utf-8")
	h.Set("Content-Disposition", apiwire.ContentDisposition("msgvault-people-"+s.ClockNow().Format(time.DateOnly)+".vcf"))
	h.Set(apiprotocol.VCardsWrittenHeader, strconv.Itoa(counts.written))
	h.Set(apiprotocol.VCardDetailsOmittedHeader, strconv.Itoa(counts.omitted))
	h.Set(apiprotocol.VCardPeopleSkippedHeader, strconv.Itoa(counts.skipped))
	if _, err := io.Copy(w, f); err != nil {
		s.Logger.Warn("Sending people export failed")
	}
}

func (s *Handler) writeExportError(w http.ResponseWriter, err error) {
	if apiwire.WriteIfContextError(w, err) {
		return
	}
	if errors.Is(err, store.ErrPersonNotFound) {
		apiwire.WriteError(w, http.StatusNotFound, "person_not_found", "Person not found")
		return
	}
	s.Logger.Error("people export failed", "error", err)
	apiwire.WriteError(w, http.StatusInternalServerError, "export_failed", "Could not export people")
}

type exportCounts struct{ written, omitted, skipped int }

func writePeopleVCards(ctx context.Context, st peopleVCardStore, ids []int64, w io.Writer) (exportCounts, error) {
	var counts exportCounts
	err := st.ExportPeopleVCardsContext(ctx, ids, func(source store.PersonVCardExport) error {
		body, omitted, err := vcardmap.RenderPersonVCard(source)
		if err != nil {
			return err
		}
		counts.omitted += omitted
		if len(body) == 0 {
			counts.skipped++
			return nil
		}
		if _, err := w.Write(body); err != nil {
			return err
		}
		counts.written++
		return nil
	})
	return counts, err
}
