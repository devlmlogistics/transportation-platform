package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"transportation-platform/internal/application/admin"
	applicationauth "transportation-platform/internal/application/auth"
	"transportation-platform/internal/application/drayage"
	"transportation-platform/internal/config"
	"transportation-platform/internal/httpapi"
	"transportation-platform/internal/httpserver"
	"transportation-platform/internal/platform/postgres"
)

func main() {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		slog.Error("configuration_invalid", "error", err)
		os.Exit(1)
	}

	logger := newLogger(cfg.AppEnv)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, logger); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server_stopped", "error", err)
		os.Exit(1)
	}
}

func newLogger(appEnv string) *slog.Logger {
	level := new(slog.LevelVar)
	level.Set(slog.LevelInfo)
	handlerOptions := &slog.HandlerOptions{Level: level}
	if appEnv == "production" {
		return slog.New(slog.NewJSONHandler(os.Stdout, handlerOptions))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, handlerOptions))
}

func run(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	dependencies := httpapi.RouterDependencies{}
	var pools *postgres.OnlinePools
	if cfg.AuthOnlineEnabled || cfg.AdminHTTPEnabled || cfg.WebAuthnEnabled {
		var err error
		pools, err = postgres.OpenOnlinePools(ctx, cfg.Database)
		if err != nil {
			return err
		}
		defer pools.Close()
		repository, err := postgres.NewOnlineAuthRepository(pools.Runtime, pools.Auth, pools.DriverAuth)
		if err != nil {
			return err
		}
		authService, err := applicationauth.NewOnlineAuthService(repository)
		if err != nil {
			return err
		}
		dependencies.Auth = authService
		dependencies.Drayage = drayage.Service{Store: postgres.DrayageStore{Pool: pools.Runtime}}
		if cfg.AdminRecoveryEnabled {
			recoveryPool, candidatePool, err := postgres.OpenRecoveryPools(ctx, cfg.Database)
			if err != nil {
				return err
			}
			defer recoveryPool.Close()
			defer candidatePool.Close()
			if err := repository.SetRecoveryPools(recoveryPool, candidatePool); err != nil {
				return err
			}
			recovery, err := applicationauth.NewAdminRecoveryService(repository)
			if err != nil {
				return err
			}
			dependencies.Recovery = recovery
			dependencies.RecoveryLimiter = authService
			candidates, err := applicationauth.NewCompanyCandidateService(repository)
			if err != nil {
				return err
			}
			dependencies.Candidate = candidates
		}
		invitationService, err := applicationauth.NewDriverEnrollmentInvitationService(repository)
		if err != nil {
			return err
		}
		dependencies.DriverInvitations = invitationService
		dependencies.DriverManagement = &applicationauth.DriverManagementService{Store: repository}
		if cfg.WebAuthnEnabled {
			webauthnService, err := applicationauth.NewWebAuthnService(repository, applicationauth.WebAuthnConfig{
				RPID: cfg.WebAuthnRPID, RPDisplayName: cfg.WebAuthnDisplayName, RPOrigins: cfg.WebAuthnOrigins,
			})
			if err != nil {
				return err
			}
			if cfg.AppEnv == "development" {
				webauthnService.Diagnostic = func(stage, errorType string) {
					logger.Warn("webauthn_stage_failed", "stage", stage, "error_type", errorType)
				}
			}
			dependencies.WebAuthn = webauthnService
			driverService, err := applicationauth.NewDriverMobileService(repository, webauthnService.Engine)
			if err != nil {
				return err
			}
			dependencies.Driver = &applicationauth.DriverAuthService{Activation: authService, Mobile: driverService}
		}
		if cfg.AdminHTTPEnabled {
			dependencies.Admin = admin.NewService(pools.Runtime)
		}
	}
	handler, err := httpapi.NewRouterWithDependencies(cfg, logger, dependencies)
	if err != nil {
		return err
	}

	server := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    1 << 20,
	}

	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	logger.Info("http_server_listening", "addr", server.Addr, "app_env", cfg.AppEnv)

	return httpserver.Run(ctx, server, listener, func(server *http.Server, listener net.Listener) error {
		return server.Serve(listener)
	}, cfg.ShutdownTimeout)
}
