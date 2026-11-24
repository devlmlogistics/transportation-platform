package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"transportation-platform/internal/application/auth"
	"transportation-platform/internal/application/drayage"
)

type DrayageService interface {
	Execute(context.Context, []byte, string, drayage.Input) ([]byte, error)
}

type drayageHandler struct {
	service  DrayageService
	security *AuthHandler
}

func (h drayageHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
		return
	}
	var token []byte
	var session auth.AuthenticatedSession
	var ok bool
	if r.Method == http.MethodPost {
		token, session, ok = h.security.requireMutationSession(w, r)
	} else {
		token, session, ok = h.security.session(w, r)
	}
	if !ok {
		return
	}
	if session.SessionPolicy != auth.DriverSession || session.ActiveCompanyID == nil || session.ActiveOperationID == nil {
		writeError(w, r, http.StatusForbidden, "forbidden", "Driver access is required.")
		return
	}
	action := "list"
	var input drayage.Input
	if r.Method == http.MethodPost {
		action = "create"
		if decodeJSON(w, r, &input) != nil {
			return
		}
	}
	data, err := h.service.Execute(r.Context(), token, action, input)
	if errors.Is(err, drayage.ErrInvalid) {
		writeError(w, r, 422, "invalid_input", "Check the movement fields.")
		return
	}
	if err != nil {
		writeError(w, r, 503, "movements_unavailable", "Movements are unavailable.")
		return
	}
	var response map[string]json.RawMessage
	if json.Unmarshal(data, &response) != nil {
		writeError(w, r, 503, "movements_unavailable", "Movements are unavailable.")
		return
	}
	var status string
	if json.Unmarshal(response["status"], &status) != nil {
		writeError(w, r, 503, "movements_unavailable", "Movements are unavailable.")
		return
	}
	switch status {
	case "OK":
		writeJSON(w, 200, response)
	case "CREATED":
		writeJSON(w, 201, response)
	case "FORBIDDEN":
		writeError(w, r, 403, "forbidden", "Movement access is not authorized.")
	case "INVALID":
		writeError(w, r, 422, "invalid_input", "Check the movement fields.")
	case "CONFLICT":
		writeError(w, r, 409, "idempotency_conflict", "The idempotency key was used for a different movement.")
	default:
		writeError(w, r, 503, "movements_unavailable", "Movements are unavailable.")
	}
}
