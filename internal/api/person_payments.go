package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/store"
)

const maxPersonPaymentRequestBytes = 64 << 10

type personPaymentStore interface {
	ListPersonPaymentsContext(ctx context.Context, personID int64) ([]store.PersonPaymentVersion, error)
	WritePersonPaymentContext(ctx context.Context, personID, previousID int64, input *store.PersonPaymentInput) (int64, error)
}

// Payment routes are owner-only (zero OperationPolicy). Errors use fixed
// text and never echo the request body.
func (s *Server) registerPersonPaymentRoutes(api huma.API) {
	list := rawAPIV1Operation("listPersonPayments", http.MethodGet, "/people/{id}/payments", "List a person's confirmed payment instructions")
	list.Description = "Owner only. Returns current versions first, then history. Each read records a receipt (person, time, actor, count) in the same transaction; if the receipt cannot be written, no data is returned."
	addPersonIDParameter(&list)
	list.Responses = jsonResponsesFor[store.PersonPaymentList](api)
	addErrorResponses(api, list.Responses, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable)
	registerRawHumaRoute(api, list, s.handleListPersonPayments)

	add := rawAPIV1Operation("addPersonPayment", http.MethodPost, "/people/{id}/payments", "Add confirmed payment instructions")
	add.Description = "Owner only. Cites the archived message the instructions came from; its sender and time are saved with the version."
	addPersonIDParameter(&add)
	add.RequestBody = jsonRequestBodyFor[store.PersonPaymentInput](api)
	add.Responses = jsonResponsesFor[store.PersonPaymentWriteResult](api, http.StatusCreated)
	addErrorResponses(api, add.Responses, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable)
	registerRawHumaRoute(api, add, s.handleWritePersonPayment)

	edit := rawAPIV1Operation("editPersonPayment", http.MethodPut, "/people/{id}/payments/{version_id}", "Replace a current payment version")
	edit.Description = "Owner only. Adds a new version and marks the replaced one retired and superseded by it."
	addPersonIDParameter(&edit)
	addPositiveInt64PathParameter(&edit, "version_id", "Current payment version ID")
	edit.RequestBody = jsonRequestBodyFor[store.PersonPaymentInput](api)
	edit.Responses = jsonResponsesFor[store.PersonPaymentWriteResult](api)
	addErrorResponses(api, edit.Responses, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable)
	registerRawHumaRoute(api, edit, s.handleWritePersonPayment)

	retire := rawAPIV1Operation("retirePersonPayment", http.MethodDelete, "/people/{id}/payments/{version_id}", "Retire a current payment version")
	retire.Description = "Owner only. Keeps the version on record with a retired time."
	addPersonIDParameter(&retire)
	addPositiveInt64PathParameter(&retire, "version_id", "Current payment version ID")
	retire.Responses = jsonResponsesFor[store.PersonPaymentWriteResult](api)
	addErrorResponses(api, retire.Responses, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable)
	registerRawHumaRoute(api, retire, s.handleWritePersonPayment)
}

func (s *Server) personPayments(w http.ResponseWriter) (personPaymentStore, bool) {
	payments, ok := s.store.(personPaymentStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "payments_unavailable", "Payment records are unavailable")
	}
	return payments, ok
}

func (s *Server) handleListPersonPayments(w http.ResponseWriter, r *http.Request) {
	personID, ok := personProfileID(w, r)
	if !ok {
		return
	}
	payments, ok := s.personPayments(w)
	if !ok {
		return
	}
	// The middleware gates only writes; this read writes its receipt, so it
	// takes the gate itself, as handleSearchChats does.
	if s.archiveUpgradePending() {
		writeOperationGateBusy(w, r, s.operationGate)
		return
	}
	if s.operationGate != nil {
		done, ok := beginGateWorkBounded(r.Context(), s.operationGate, "payment read receipt")
		if !ok {
			writeOperationGateBusy(w, r, s.operationGate)
			return
		}
		defer done()
	}
	versions, err := payments.ListPersonPaymentsContext(r.Context(), personID)
	if err != nil {
		s.writePersonPaymentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, store.PersonPaymentList{Versions: versions})
}

// handleWritePersonPayment serves add (POST), replace (PUT) and retire
// (DELETE).
func (s *Server) handleWritePersonPayment(w http.ResponseWriter, r *http.Request) {
	personID, ok := personProfileID(w, r)
	if !ok {
		return
	}
	var previousID int64
	if r.Method != http.MethodPost {
		id, err := strconv.ParseInt(r.PathValue("version_id"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_payment_id", "Payment version ID must be a positive integer")
			return
		}
		previousID = id
	}
	payments, ok := s.personPayments(w)
	if !ok {
		return
	}
	var input *store.PersonPaymentInput
	if r.Method != http.MethodDelete {
		input = &store.PersonPaymentInput{}
		if !decodeBoundedRequest(w, r, input, "Invalid payment request", maxPersonPaymentRequestBytes) {
			return
		}
	}
	id, err := payments.WritePersonPaymentContext(r.Context(), personID, previousID, input)
	if err != nil {
		s.writePersonPaymentError(w, err)
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	writeJSON(w, status, store.PersonPaymentWriteResult{ID: id})
}

func (s *Server) writePersonPaymentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrPersonNotFound):
		writeError(w, http.StatusNotFound, "person_profile_not_found", "Person profile not found")
	case errors.Is(err, store.ErrPaymentConflict):
		writeError(w, http.StatusConflict, "payment_conflict", "Payment version is not a current version of this person")
	case errors.Is(err, store.ErrPaymentInput):
		// Store input errors are fixed text and carry no submitted value.
		writeError(w, http.StatusBadRequest, "invalid_payment", err.Error())
	default:
		if s.writeIfContextError(w, err) {
			return
		}
		s.logger.Error("person payment operation failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Payment records are unavailable")
	}
}
