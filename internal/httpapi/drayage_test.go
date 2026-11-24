package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"transportation-platform/internal/application/auth"
	"transportation-platform/internal/application/drayage"
)

type fakeMovements struct{ calls int }

func (f *fakeMovements) Execute(context.Context, []byte, string, drayage.Input) ([]byte, error) {
	f.calls++
	return []byte(`{"status":"OK","movements":[]}`), nil
}

func TestMovementBoundary(t *testing.T) {
	token := []byte("driver-session-token-01234567890")
	csrf := []byte("01234567890123456789012345678901")
	hash := sha256.Sum256(csrf)
	company, operation := uuid.New(), uuid.New()
	fake := &fakeOnlineAuth{token: token, session: auth.AuthenticatedSession{SessionPolicy: auth.DriverSession, ActiveCompanyID: &company, ActiveOperationID: &operation, CSRFSecretHash: hash[:]}}
	security, err := NewAuthHandler(fake, []string{"https://example.test"}, false)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeMovements{}
	h := drayageHandler{service: store, security: security}
	request := func(method, body string, origin, includeCSRF bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/driver/movements", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: base64.RawURLEncoding.EncodeToString(token)})
		if origin {
			r.Header.Set("Origin", "https://example.test")
		}
		if includeCSRF {
			value := base64.RawURLEncoding.EncodeToString(csrf)
			r.AddCookie(&http.Cookie{Name: csrfCookieName, Value: value})
			r.Header.Set(csrfHeaderName, value)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if got := request("POST", `{}`, false, false).Code; got != 403 {
		t.Fatalf("origin=%d", got)
	}
	if got := request("POST", `{}`, true, false).Code; got != 403 {
		t.Fatalf("csrf=%d", got)
	}
	fake.session.SessionPolicy = auth.DriverActivationSession
	if got := request("GET", "", false, false).Code; got != 403 {
		t.Fatalf("activation=%d", got)
	}
	fake.session.SessionPolicy = auth.DriverSession
	if got := request("POST", `{"company_id":"`+company.String()+`"}`, true, true).Code; got != 422 {
		t.Fatalf("identity input=%d", got)
	}
	if store.calls != 0 {
		t.Fatalf("unauthorized store calls=%d", store.calls)
	}
	if got := request("GET", "", false, false).Code; got != 200 || store.calls != 1 {
		t.Fatalf("driver status=%d calls=%d", got, store.calls)
	}
}
