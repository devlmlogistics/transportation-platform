package httpapi

import (
	"context"
	"encoding/base64"
	"net/http"

	"github.com/google/uuid"
	applicationauth "transportation-platform/internal/application/auth"
)

type adminRecoveryConsumer interface {
	Consume(context.Context, []byte, string) (uuid.UUID, uuid.UUID, error)
}
type adminRecoveryLimiter interface {
	AllowAdminRecoveryAttempt(context.Context, string) (bool, error)
}

type companyCandidateHTTPService interface {
	Issue(context.Context, []byte, applicationauth.AuthenticatedSession, uuid.UUID, string, string, int) (applicationauth.IssuedCompanyCandidate, error)
	Consume(context.Context, []byte, string) (uuid.UUID, uuid.UUID, error)
}

type companyCandidateHandler struct {
	security *AuthHandler
	service  companyCandidateHTTPService
	limiter  adminRecoveryLimiter
	issue    bool
}

func (h companyCandidateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
		return
	}
	if h.issue {
		token, session, ok := h.security.requireMutationSession(w, r)
		if !ok {
			return
		}
		var input struct {
			CompanyID      uuid.UUID `json:"company_id"`
			Identifier     string    `json:"identifier"`
			LegalName      string    `json:"legal_name"`
			ExpiresSeconds int       `json:"expires_seconds"`
		}
		if decodeJSON(w, r, &input) != nil {
			return
		}
		issued, err := h.service.Issue(r.Context(), token, session, input.CompanyID, input.Identifier, input.LegalName, input.ExpiresSeconds)
		if err != nil {
			writeError(w, r, http.StatusForbidden, "candidate_invitation_rejected", "Candidate invitation was rejected.")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"invitation_id": issued.ID, "token": base64.RawURLEncoding.EncodeToString(issued.Token)})
		return
	}
	if !h.security.checkOrigin(w, r) {
		return
	}
	allowed, err := h.limiter.AllowAdminRecoveryAttempt(r.Context(), r.RemoteAddr)
	if err != nil || !allowed {
		writeError(w, r, http.StatusTooManyRequests, "candidate_unavailable", "Candidate invitation is unavailable.")
		return
	}
	var input struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if decodeJSON(w, r, &input) != nil {
		return
	}
	token, err := base64.RawURLEncoding.DecodeString(input.Token)
	if err != nil || len(token) != 32 {
		writeError(w, r, http.StatusUnprocessableEntity, "candidate_invalid", "Candidate invitation is invalid or expired.")
		return
	}
	if _, _, err := h.service.Consume(r.Context(), token, input.Password); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "candidate_invalid", "Candidate invitation is invalid or expired.")
		return
	}
	writeNoContent(w)
}

type adminRecoveryHandler struct {
	security *AuthHandler
	recovery adminRecoveryConsumer
	limiter  adminRecoveryLimiter
}

func (h adminRecoveryHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
		return
	}
	if !h.security.checkOrigin(w, r) {
		return
	}
	allowed, err := h.limiter.AllowAdminRecoveryAttempt(r.Context(), r.RemoteAddr)
	if err != nil || !allowed {
		writeError(w, r, http.StatusTooManyRequests, "recovery_unavailable", "Recovery is unavailable.")
		return
	}
	var input struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if decodeJSON(w, r, &input) != nil {
		return
	}
	token, err := base64.RawURLEncoding.DecodeString(input.Token)
	if err != nil || len(token) != 32 {
		writeError(w, r, http.StatusUnprocessableEntity, "recovery_invalid", "Recovery is invalid or expired.")
		return
	}
	if _, _, err := h.recovery.Consume(r.Context(), token, input.Password); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "recovery_invalid", "Recovery is invalid or expired.")
		return
	}
	writeNoContent(w)
}
