package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/store"
)

type personPaymentStore interface {
	ListPersonPayments(context.Context, int64) ([]store.PersonPaymentVersion, error)
	WritePersonPayment(context.Context, int64, int64, *store.PersonPaymentInput) (int64, error)
}

type PersonPaymentList struct {
	Versions []store.PersonPaymentVersion `json:"versions"`
}

type PersonPaymentResult struct {
	ID int64 `json:"id"`
}

func (s *Server) registerPersonPaymentRoutes(api huma.API) {
	const path = "/people/{id}/payments"
	for _, op := range []huma.Operation{
		rawAPIV1Operation("listPersonPayments", http.MethodGet, path, "Read current and historical payment instructions and record a receipt"),
		rawAPIV1Operation("addPersonPayment", http.MethodPost, path, "Confirm a payment method"),
		rawAPIV1Operation("editPersonPayment", http.MethodPut, path+"/{version_id}", "Replace a current payment version"),
		rawAPIV1Operation("retirePersonPayment", http.MethodDelete, path+"/{version_id}", "Retire a current payment version"),
	} {
		addPersonIDParameter(&op)
		if op.Method == http.MethodPut || op.Method == http.MethodDelete {
			op.Parameters = append(op.Parameters, &huma.Param{Name: "version_id", In: pathKey, Required: true, Description: "Current payment version ID", Schema: &huma.Schema{Type: huma.TypeInteger, Format: formatInt64}})
		}
		if op.Method == http.MethodPost || op.Method == http.MethodPut {
			op.RequestBody = jsonRequestBodyFor[store.PersonPaymentInput](api)
		}
		if op.Method == http.MethodGet {
			op.Responses = jsonResponsesFor[PersonPaymentList](api)
		} else {
			op.Responses = jsonResponsesFor[PersonPaymentResult](api)
			addErrorResponses(api, op.Responses, http.StatusConflict)
		}
		addErrorResponses(api, op.Responses, http.StatusNotFound, http.StatusServiceUnavailable)
		registerRawHumaRoute(api, op, s.handlePersonPayments)
	}
}

func (s *Server) handlePersonPayments(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	payments, ok := s.store.(personPaymentStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "payments_unavailable", "Payments unavailable")
		return
	}
	personID, ok := personProfileID(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		versions, err := payments.ListPersonPayments(r.Context(), personID)
		if err != nil {
			writePaymentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, PersonPaymentList{Versions: versions})
		return
	}
	var previousID int64
	if r.Method != http.MethodPost {
		id, err := strconv.ParseInt(r.PathValue("version_id"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_version", "Expected a positive version ID")
			return
		}
		previousID = id
	}
	var input *store.PersonPaymentInput
	if r.Method != http.MethodDelete {
		input = new(store.PersonPaymentInput)
		if err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), input, json.RejectUnknownMembers(true)); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_payment", "Invalid payment JSON")
			return
		}
	}
	id, err := payments.WritePersonPayment(r.Context(), personID, previousID, input)
	if err != nil {
		writePaymentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, PersonPaymentResult{ID: id})
}

func writePaymentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrPersonNotFound):
		writeError(w, http.StatusNotFound, "person_not_found", "Person not found")
	case errors.Is(err, store.ErrPaymentInput):
		writeError(w, http.StatusBadRequest, "invalid_payment", store.ErrPaymentInput.Error())
	case errors.Is(err, store.ErrPaymentConflict):
		writeError(w, http.StatusConflict, "payment_conflict", store.ErrPaymentConflict.Error())
	default:
		writeError(w, http.StatusInternalServerError, "payment_failed", "Payment operation failed")
	}
}
