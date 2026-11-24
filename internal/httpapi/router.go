package httpapi

import (
	"log/slog"
	"net/http"

	"transportation-platform/internal/config"
)

func NewRouter(cfg config.Config, logger *slog.Logger) (http.Handler, error) {
	return NewRouterWithDependencies(cfg, logger, RouterDependencies{})
}

type RouterDependencies struct {
	Auth              OnlineAuthHTTPService
	Driver            DriverAuthHTTPService
	Admin             AdminService
	WebAuthn          WebAuthnHTTPService
	DriverInvitations DriverInvitationHTTPService
	DriverManagement  DriverManagementHTTPService
	Drayage           DrayageService
	Recovery          adminRecoveryConsumer
	RecoveryLimiter   adminRecoveryLimiter
	Candidate         companyCandidateHTTPService
}

func NewRouterWithDependencies(cfg config.Config, logger *slog.Logger, dependencies RouterDependencies) (http.Handler, error) {
	if logger == nil {
		return nil, errInvalidRouter("logger is required")
	}
	if cfg.WebDir == "" {
		return nil, errInvalidRouter("WEB_DIR is required")
	}

	mux := http.NewServeMux()
	mux.Handle("/healthz", onlyMethod(http.MethodGet, healthHandler{}))
	var authHandler http.Handler = ClosedAuthHandler()
	var authSecurity *AuthHandler
	if cfg.AuthOnlineEnabled && dependencies.Auth != nil {
		configured, err := NewAuthHandler(dependencies.Auth, cfg.AllowedOrigins, cfg.AuthCookieSecure)
		if err != nil {
			return nil, err
		}
		authHandler = configured
		authSecurity = configured
	}
	mux.Handle("/api/v1/auth/", authHandler)
	if cfg.AdminRecoveryEnabled {
		if !cfg.AuthOnlineEnabled || !cfg.AdminHTTPEnabled || !cfg.WebAuthnEnabled || authSecurity == nil || dependencies.Recovery == nil || dependencies.RecoveryLimiter == nil || dependencies.Candidate == nil {
			return nil, errInvalidRouter("administrative recovery requires authentication, WebAuthn, a recovery service and rate limiter")
		}
		if _, ok := dependencies.Auth.(adminRecoverySessionGate); !ok {
			return nil, errInvalidRouter("administrative recovery requires the recovered session gate")
		}
		mux.Handle("/api/v1/auth/admin-recovery/consume", adminRecoveryHandler{security: authSecurity, recovery: dependencies.Recovery, limiter: dependencies.RecoveryLimiter})
		mux.Handle("/api/v1/auth/company-candidates/consume", companyCandidateHandler{security: authSecurity, service: dependencies.Candidate, limiter: dependencies.RecoveryLimiter})
		mux.Handle("/api/v1/admin/company-candidates/invitations", companyCandidateHandler{security: authSecurity, service: dependencies.Candidate, limiter: dependencies.RecoveryLimiter, issue: true})
	}
	if cfg.AuthOnlineEnabled && dependencies.DriverManagement != nil && authSecurity != nil {
		mux.Handle("/api/v1/supervisor/drivers", DriverManagementHandler{Service: dependencies.DriverManagement, Security: authSecurity})
	} else {
		mux.Handle("/api/v1/supervisor/drivers", ClosedAdminHandler())
	}
	webauthnHandler := http.Handler(ClosedWebAuthnHandler())
	if cfg.WebAuthnEnabled && dependencies.Auth != nil && dependencies.WebAuthn != nil && authSecurity != nil {
		configured, err := NewWebAuthnHandler(dependencies.Auth, dependencies.WebAuthn, cfg.AllowedOrigins, cfg.AuthCookieSecure)
		if err != nil {
			return nil, err
		}
		webauthnHandler = configured
	}
	mux.Handle("/api/v1/auth/webauthn/", webauthnHandler)
	if cfg.WebAuthnEnabled && dependencies.DriverInvitations != nil && authSecurity != nil {
		configured, err := NewDriverInvitationHandler(dependencies.DriverInvitations, authSecurity, false)
		if err != nil {
			return nil, err
		}
		mux.Handle("/api/v1/auth/webauthn/driver-invitations/", configured)
		publicConfigured, err := NewDriverInvitationHandler(dependencies.DriverInvitations, authSecurity, true)
		if err != nil {
			return nil, err
		}
		mux.Handle("/api/v1/driver/invitations/", publicConfigured)
	} else {
		mux.Handle("/api/v1/driver/invitations/", ClosedWebAuthnHandler())
	}
	driverHandler := http.Handler(ClosedWebAuthnHandler())
	if cfg.WebAuthnEnabled && dependencies.Driver != nil && authSecurity != nil {
		configured, err := NewDriverAuthHandler(dependencies.Driver, authSecurity)
		if err != nil {
			return nil, err
		}
		driverHandler = configured
	}
	mux.Handle("/api/v1/driver/auth/", driverHandler)
	if cfg.WebAuthnEnabled && dependencies.Drayage != nil && authSecurity != nil {
		mux.Handle("/api/v1/driver/movements", drayageHandler{service: dependencies.Drayage, security: authSecurity})
	} else {
		mux.Handle("/api/v1/driver/movements", ClosedAuthHandler())
	}
	adminHandler := ClosedAdminHandler()
	if cfg.AdminHTTPEnabled && dependencies.Admin != nil && authSecurity != nil {
		resolver := SessionPrincipalResolver{Service: dependencies.Auth}
		configured, err := NewAdminHandler(dependencies.Admin, resolver)
		if err != nil {
			return nil, err
		}
		configured.FirstCompanyAdminEnabled = cfg.FirstCompanyAdminEnabled && cfg.WebAuthnEnabled
		adminHandler = protectAdministrativeMutations(configured, authSecurity)
	}
	// Administrative routes remain closed until both explicit configuration and
	// a real session resolver are present. Identity headers are never accepted.
	mux.Handle("/api/v1/admin/", adminHandler)
	mux.Handle("/api/", onlyMethod(http.MethodGet, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "not_found", "API endpoint not found.")
	})))
	mux.Handle("/", staticFiles(cfg.WebDir))

	var handler http.Handler = mux
	if cfg.AuthOnlineEnabled {
		if gate, ok := dependencies.Auth.(adminRecoverySessionGate); ok {
			handler = withAdminRecoveryGuard(handler, gate)
		}
	}
	return withRecovery(withRequestID(withLogging(handler, logger))), nil
}

type routerError string

func (e routerError) Error() string {
	return string(e)
}

func errInvalidRouter(message string) error {
	return routerError(message)
}

func onlyMethod(method string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type healthHandler struct{}

func (healthHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{`status`: `ok`})
}
