package config

import (
	"strings"
	"testing"
	"time"
)

func TestDevelopmentDefaults(t *testing.T) {
	env, cfg, err := Load(MapEnv(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if env.Mode != "development" || env.Port != 3000 || env.Origin != "http://localhost:3000" ||
		env.DatabaseURL != "data/dev.db" || env.UploadsDir != "local/uploads" || env.RPID != "localhost" ||
		env.JWTSecret != DevJWTSecret || env.AdminAuthKey != DevAdminAuthKey {
		t.Fatalf("env = %+v", env)
	}
	if cfg.Auth.SessionTTL != 30*24*time.Hour || cfg.Storage.MaxUploadBytes != 100<<20 || cfg.MCP.Path != "/mcp" || !cfg.Jobs.Enabled {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestProductionRequiresSecrets(t *testing.T) {
	_, err := ParseEnv(MapEnv(map[string]string{"APP_ENV": "production"}))
	if err == nil || !strings.Contains(err.Error(), "JWT_SECRET_KEY, ADMIN_AUTH_KEY: required in production") {
		t.Fatalf("err = %v", err)
	}
	_, err = ParseEnv(MapEnv(map[string]string{"APP_ENV": "production", "JWT_SECRET_KEY": DevJWTSecret, "ADMIN_AUTH_KEY": "k"}))
	if err == nil || !strings.Contains(err.Error(), "the development defaults are refused in production") {
		t.Fatalf("dev secret in prod: %v", err)
	}
	env, err := ParseEnv(MapEnv(map[string]string{
		"APP_ENV": "production", "JWT_SECRET_KEY": strings.Repeat("x", 32), "ADMIN_AUTH_KEY": "k",
		"ORIGIN": "https://app.example.com/", "TRUSTED_PROXIES": "10.0.0.1, 192.168.0.0/16",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if env.DatabaseURL != "/data/prod.db" || env.UploadsDir != "/data/uploads" || env.Origin != "https://app.example.com" || env.RPID != "app.example.com" {
		t.Fatalf("prod env = %+v", env)
	}
	if len(env.TrustedProxies) != 2 || env.TrustedProxies[0].String() != "10.0.0.1/32" || env.TrustedProxies[1].String() != "192.168.0.0/16" {
		t.Fatalf("proxies = %v", env.TrustedProxies)
	}
}

func TestBadValuesAreListedTogether(t *testing.T) {
	_, err := ParseEnv(MapEnv(map[string]string{"PORT": "x", "JWT_SECRET_KEY": "short", "LOG_LEVEL": "loud", "TRUSTED_PROXIES": "nope"}))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"PORT: must be a port number", "JWT_SECRET_KEY: must be at least 32 characters", "LOG_LEVEL: must be", `TRUSTED_PROXIES: "nope" is not an IP address`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}
