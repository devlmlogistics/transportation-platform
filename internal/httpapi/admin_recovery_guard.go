package httpapi

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
)

type adminRecoverySessionGate interface {
	RecoverySessionAllowed(context.Context, []byte) (bool, error)
}

// withAdminRecoveryGuard protects every authenticated API route, not just
// the administrative router. Only the minimal enrolment, step-up and logout
// paths are available to a recovered account without fresh WebAuthn proof.
func withAdminRecoveryGuard(next http.Handler, gate adminRecoverySessionGate) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || recoveryExempt(r) {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(sessionCookieName)
		if err == http.ErrNoCookie {
			next.ServeHTTP(w, r)
			return
		}
		if err != nil || gate == nil {
			writeError(w, r, http.StatusForbidden, "recovery_step_up_required", "A WebAuthn step-up is required.")
			return
		}
		token, err := base64.RawURLEncoding.DecodeString(cookie.Value)
		if err != nil || len(token) != 32 {
			writeError(w, r, http.StatusForbidden, "recovery_step_up_required", "A WebAuthn step-up is required.")
			return
		}
		allowed, err := gate.RecoverySessionAllowed(r.Context(), token)
		if err != nil || !allowed {
			writeError(w, r, http.StatusForbidden, "recovery_step_up_required", "A WebAuthn step-up is required.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func recoveryExempt(r *http.Request) bool {
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me" {
		return true
	}
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/auth/login", "/api/v1/auth/logout",
		"/api/v1/auth/webauthn/registration/options", "/api/v1/auth/webauthn/registration/finish",
		"/api/v1/auth/webauthn/step-up/options", "/api/v1/auth/webauthn/step-up/finish":
		return true
	default:
		return false
	}
}
