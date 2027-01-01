package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/store/sweep"
)

func registerSettingsModelUsage(api huma.API) {
	op := rawAPIV1Operation("getSettingsModelUsage", http.MethodGet, "/settings/model-usage", "Show daily model and lookup usage and the 50 most recent calls")
	op.Parameters = []*huma.Param{apiwire.QueryIntegerParam("days", "UTC days including today, 1-366; default 30")}
	op.Responses = apiwire.JSONResponsesFor[sweep.ModelUsageReport](api)
	apiwire.AddErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, op, withServer((*Server).handleSettingsModelUsage))
}

type modelUsageReader interface {
	ModelUsage(ctx context.Context, since time.Time) (sweep.ModelUsageReport, error)
}

func (s *Server) handleSettingsModelUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	days, ok, err := apiwire.QueryInt(r, "days")
	if err != nil {
		apiwire.RejectBadParam(w, err)
		return
	}
	if !ok && !r.URL.Query().Has("days") {
		days = 30
	}
	if days < 1 || days > 366 {
		apiwire.RejectBadParam(w, apiwire.NewParamError("days", "days must be between 1 and 366"))
		return
	}
	reader, ok := s.store.(modelUsageReader)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "model_usage_unavailable", "Model usage is unavailable")
		return
	}
	since := s.clockNow().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-days)
	report, err := reader.ModelUsage(r.Context(), since)
	if err != nil {
		if apiwire.WriteIfContextError(w, err) {
			return
		}
		s.logger.Error("read model usage", "error", err)
		apiwire.WriteError(w, http.StatusInternalServerError, "model_usage_failed", "Failed to read model usage")
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, report)
}
