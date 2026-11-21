package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"transportation-platform/internal/config"
)

type recoveryGuardStub struct {
	allow bool
	err   error
	calls int
}

type guardedOnlineAuth struct {
	*fakeOnlineAuth
	recoveryGuardStub
}

func TestAdminRecoveryGuardInstalledInRouter(t *testing.T) {
	fake := &guardedOnlineAuth{fakeOnlineAuth: &fakeOnlineAuth{}}
	router, err := NewRouterWithDependencies(config.Config{WebDir: t.TempDir(), AuthOnlineEnabled: true, AllowedOrigins: []string{"http://localhost"}}, slog.New(slog.NewTextHandler(io.Discard, nil)), RouterDependencies{Auth: fake})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/api/v1/auth/context", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "recovery_step_up_required") || fake.calls != 1 {
		t.Fatalf("router recovery guard: status=%d body=%s calls=%d", response.Code, response.Body.String(), fake.calls)
	}
}

func (s *recoveryGuardStub) RecoverySessionAllowed(_ context.Context, token []byte) (bool, error) {
	s.calls++
	if len(token) != 32 {
		return false, errors.New("invalid token")
	}
	return s.allow, s.err
}

func TestAdminRecoverySessionGuard(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		allow              bool
		err                error
		status             int
		calls              int
	}{
		{"sensitive mutation denied", "POST", "/api/v1/admin/companies", false, nil, 403, 1},
		{"sensitive read denied", "GET", "/api/v1/admin/companies/abc", false, nil, 403, 1},
		{"registration allowed", "POST", "/api/v1/auth/webauthn/registration/options", false, nil, 204, 0},
		{"step-up allowed", "POST", "/api/v1/auth/webauthn/step-up/finish", false, nil, 204, 0},
		{"other method not exempt", "GET", "/api/v1/auth/webauthn/registration/options", false, nil, 403, 1},
		{"active step-up permitted", "POST", "/api/v1/admin/companies", true, nil, 204, 1},
		{"store failure closes", "POST", "/api/v1/admin/companies", false, errors.New("unavailable"), 403, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &recoveryGuardStub{allow: tc.allow, err: tc.err}
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))})
			response := httptest.NewRecorder()
			withAdminRecoveryGuard(next, stub).ServeHTTP(response, req)
			if response.Code != tc.status || stub.calls != tc.calls {
				t.Fatalf("status=%d calls=%d", response.Code, stub.calls)
			}
		})
	}
}
