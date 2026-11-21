package config

import "testing"

func TestLoadDefaultsWithoutDatabase(t *testing.T) {
	config, err := Load(func(key string) string {
		return map[string]string{`APP_ENV`: `test`}[key]
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.Port != "8080" || config.WebDir != "web/dist" || config.ListenHost != "0.0.0.0" || config.ListenAddr() != "0.0.0.0:8080" {
		t.Fatalf("defaults = %#v", config)
	}
	if config.Database.Host != "" {
		t.Fatalf("database should be optional in Phase 1A")
	}
}

func TestAdminRecoveryRequiresAuthenticationAndWebAuthn(t *testing.T) {
	_, err := Load(func(key string) string {
		if key == "ADMIN_RECOVERY_ENABLED" {
			return "true"
		}
		return ""
	})
	if err == nil {
		t.Fatal("recovery must not be enabled without authentication and WebAuthn")
	}
}

func TestLoadConfiguresListenHost(t *testing.T) {
	config, err := Load(func(key string) string {
		if key == "LISTEN_HOST" {
			return "192.0.2.10"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.ListenAddr() != "192.0.2.10:8080" {
		t.Fatalf("listen address = %q", config.ListenAddr())
	}
}

func TestLoadRejectsInvalidPort(t *testing.T) {
	_, err := Load(func(key string) string {
		if key == "PORT" {
			return "not-a-port"
		}
		return ""
	})
	if err == nil {
		t.Fatal("Load() error = nil, want invalid port error")
	}
}

func TestLoadRejectsInvalidDuration(t *testing.T) {
	_, err := Load(func(key string) string {
		if key == "READ_TIMEOUT" {
			return "0s"
		}
		return ""
	})
	if err == nil {
		t.Fatal("Load() error = nil, want invalid duration error")
	}
}

func TestRecoveryRequiresDedicatedTemporaryIdentities(t *testing.T) {
	values := map[string]string{
		"APP_ENV": "test", "ADMIN_RECOVERY_ENABLED": "true", "ADMIN_HTTP_ENABLED": "true", "AUTH_ONLINE_ENABLED": "true", "WEBAUTHN_ENABLED": "true",
		"DATABASE_HOST": "localhost", "DATABASE_PORT": "5432", "DATABASE_NAME": "test", "DATABASE_RUNTIME_USER": "tp_runtime", "DATABASE_RUNTIME_PASSWORD": "a", "DATABASE_AUTH_PASSWORD": "b", "DATABASE_DRIVER_AUTH_PASSWORD": "c",
		"AUTH_ALLOWED_ORIGINS": "http://localhost", "WEBAUTHN_RP_ID": "localhost", "WEBAUTHN_ORIGINS": "http://localhost",
		"DATABASE_RECOVERY_USER": "tp_recovery_app_0123456789abcdef", "DATABASE_RECOVERY_PASSWORD": "d", "DATABASE_CANDIDATE_USER": "tp_candidate_app_0123456789abcdef", "DATABASE_CANDIDATE_PASSWORD": "e",
	}
	load := func() error { _, err := Load(func(k string) string { return values[k] }); return err }
	if err := load(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"DATABASE_RECOVERY_USER", "DATABASE_RECOVERY_PASSWORD", "DATABASE_CANDIDATE_USER", "DATABASE_CANDIDATE_PASSWORD"} {
		old := values[key]
		values[key] = ""
		if err := load(); err == nil {
			t.Fatalf("missing %s accepted", key)
		}
		values[key] = old
	}
	values["DATABASE_RECOVERY_USER"] = "tp_auth_runtime"
	if err := load(); err == nil {
		t.Fatal("shared login accepted")
	}
}
