package httpapi

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	applicationauth "transportation-platform/internal/application/auth"
	"transportation-platform/internal/config"
)

type recoveryHTTPStub struct{ called int }

func (s *recoveryHTTPStub) Consume(_ context.Context, token []byte, password string) (uuid.UUID, uuid.UUID, error) {
	s.called++
	if len(token) != 32 || password != "holder selected password" {
		return uuid.Nil, uuid.Nil, io.ErrUnexpectedEOF
	}
	return uuid.New(), uuid.New(), nil
}

type recoveryLimiterStub struct{ allow bool }

func (s recoveryLimiterStub) AllowAdminRecoveryAttempt(context.Context, string) (bool, error) {
	return s.allow, nil
}

type candidateHTTPStub struct{ consumed int }

func (s *candidateHTTPStub) Issue(context.Context, []byte, applicationauth.AuthenticatedSession, uuid.UUID, string, string, int) (applicationauth.IssuedCompanyCandidate, error) {
	return applicationauth.IssuedCompanyCandidate{ID: uuid.New(), Token: []byte(strings.Repeat("t", 32))}, nil
}
func (s *candidateHTTPStub) Consume(context.Context, []byte, string) (uuid.UUID, uuid.UUID, error) {
	s.consumed++
	return uuid.New(), uuid.New(), nil
}

func TestCandidateEndpointRequiresOriginAndRateLimit(t *testing.T) {
	fake := &guardedOnlineAuth{fakeOnlineAuth: &fakeOnlineAuth{}}
	candidate := &candidateHTTPStub{}
	cfg := config.Config{WebDir: t.TempDir(), AuthOnlineEnabled: true, AdminHTTPEnabled: true, WebAuthnEnabled: true, AdminRecoveryEnabled: true, AllowedOrigins: []string{"http://localhost"}}
	deps := RouterDependencies{Auth: fake, Recovery: &recoveryHTTPStub{}, RecoveryLimiter: recoveryLimiterStub{true}, Candidate: candidate}
	router, err := NewRouterWithDependencies(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), deps)
	if err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("t", 32)))
	request := httptest.NewRequest("POST", "/api/v1/auth/company-candidates/consume", strings.NewReader(`{"token":"`+token+`","password":"candidate chosen password"}`))
	request.Header.Set("Origin", "http://localhost")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || candidate.consumed != 1 {
		t.Fatalf("candidate consume status=%d body=%s calls=%d", response.Code, response.Body.String(), candidate.consumed)
	}
}

func TestAdminRecoveryEndpointRequiresExplicitEnableAndOrigin(t *testing.T) {
	service := &recoveryHTTPStub{}
	auth := &guardedOnlineAuth{fakeOnlineAuth: &fakeOnlineAuth{}}
	cfg := config.Config{WebDir: t.TempDir(), AuthOnlineEnabled: true, AdminHTTPEnabled: true, WebAuthnEnabled: true, AllowedOrigins: []string{"http://localhost"}}
	deps := RouterDependencies{Auth: auth, Recovery: service, RecoveryLimiter: recoveryLimiterStub{true}, Candidate: &candidateHTTPStub{}}
	makeRequest := func(origin string) *http.Request {
		token := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("t", 32)))
		r := httptest.NewRequest("POST", "/api/v1/auth/admin-recovery/consume", strings.NewReader(`{"token":"`+token+`","password":"holder selected password"}`))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	closed, err := NewRouterWithDependencies(cfg, logger, deps)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	closed.ServeHTTP(r, makeRequest("http://localhost"))
	if r.Code == http.StatusNoContent || service.called != 0 {
		t.Fatalf("disabled endpoint status=%d calls=%d", r.Code, service.called)
	}
	cfg.AdminRecoveryEnabled = true
	open, err := NewRouterWithDependencies(cfg, logger, deps)
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRecorder()
	open.ServeHTTP(r, makeRequest(""))
	if r.Code != http.StatusForbidden || service.called != 0 {
		t.Fatalf("missing origin status=%d calls=%d", r.Code, service.called)
	}
	r = httptest.NewRecorder()
	open.ServeHTTP(r, makeRequest("http://localhost"))
	if r.Code != http.StatusNoContent || service.called != 1 {
		t.Fatalf("consume status=%d body=%s calls=%d", r.Code, r.Body.String(), service.called)
	}
}
