// Package config is groot's env + config split in Go.
//
//   - Env holds secrets and runtime facts, read from environment variables
//     with the same names groot uses (ORIGIN, PORT, JWT_SECRET_KEY, ...).
//   - Config holds application settings: typed, in code, with defaults
//     derived from Env. An app overrides what it wants in a function it
//     passes to Load (app/config.go in the template).
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Development-only fallbacks. Load refuses them in production.
const (
	DevJWTSecret    = "dev-only-jwt-secret-change-me-before-you-ship-0000"
	DevAdminAuthKey = "dev-only-admin-key"
)

// PrivateNetworks are the proxies trusted by default (loopback and private
// ranges), as in groot.
var PrivateNetworks = []string{
	"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "169.254.0.0/16", "fe80::/10",
}

// Env is the validated environment.
type Env struct {
	// Mode is APP_ENV (or NODE_ENV): development, test or production.
	Mode            string
	DatabaseURL     string // DATABASE_URL: a file path (file: prefix allowed)
	UploadsDir      string // UPLOADS_DIR
	Port            int    // PORT
	JWTSecret       string // JWT_SECRET_KEY, at least 32 characters
	AdminAuthKey    string // ADMIN_AUTH_KEY: the X-Admin-Auth-Key header for /auth/users
	RPName          string // RP_NAME: the passkey relying party's name
	RPID            string // RP_ID: the passkey domain (default: ORIGIN's host)
	Origin          string // ORIGIN: the public URL
	CORSOrigins     []string
	TrustedProxies  []netip.Prefix
	LogLevel        string // LOG_LEVEL
	SentryDSN       string
	SentryRelease   string
	DefaultModel    string // DEFAULT_MODEL: provider/model for groot/ai
	OTLPEndpoint    string // OTEL_EXPORTER_OTLP_ENDPOINT
	OTLPLogsEndpt   string // OTEL_EXPORTER_OTLP_LOGS_ENDPOINT
	OTLPHeaders     string // OTEL_EXPORTER_OTLP_HEADERS
	OTLPLogsHeaders string // OTEL_EXPORTER_OTLP_LOGS_HEADERS
	OTELLogsExport  string // OTEL_LOGS_EXPORTER ("otlp" or "none")
	OTELServiceName string // OTEL_SERVICE_NAME
	PushoverUser    string // PUSHOVER_USER_KEY
	PushoverToken   string // PUSHOVER_API_TOKEN
}

// IsProduction, IsDevelopment and IsTest report the mode.
func (e Env) IsProduction() bool  { return e.Mode == "production" }
func (e Env) IsDevelopment() bool { return e.Mode == "development" }
func (e Env) IsTest() bool        { return e.Mode == "test" }

// DatabasePath returns DatabaseURL without a file: prefix.
func (e Env) DatabasePath() string { return strings.TrimPrefix(e.DatabaseURL, "file:") }

// Getenv reads one variable; os.Getenv in production, a map in tests.
type Getenv func(string) string

// MapEnv returns a Getenv over m.
func MapEnv(m map[string]string) Getenv { return func(k string) string { return m[k] } }

// ParseEnv validates the environment and returns every problem at once.
func ParseEnv(get Getenv) (Env, error) {
	if get == nil {
		get = os.Getenv
	}
	v := func(k string) string { return strings.TrimSpace(get(k)) }
	var problems []string
	bad := func(k, msg string) { problems = append(problems, fmt.Sprintf("  %s: %s", k, msg)) }

	e := Env{Mode: v("APP_ENV")}
	if e.Mode == "" {
		e.Mode = v("NODE_ENV")
	}
	if e.Mode == "" {
		e.Mode = "development"
	}
	if e.Mode != "development" && e.Mode != "test" && e.Mode != "production" {
		bad("APP_ENV", "must be development, test or production")
	}

	e.Port = 3000
	if p := v("PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			bad("PORT", "must be a port number")
		}
		e.Port = n
	}
	e.Origin = v("ORIGIN")
	if e.Origin == "" {
		e.Origin = fmt.Sprintf("http://localhost:%d", e.Port)
	}
	originURL, err := url.Parse(e.Origin)
	if err != nil || (originURL.Scheme != "http" && originURL.Scheme != "https") || originURL.Host == "" {
		bad("ORIGIN", "must be an http(s) URL")
	} else {
		e.Origin = strings.TrimSuffix(e.Origin, "/")
	}

	e.DatabaseURL = v("DATABASE_URL")
	if e.DatabaseURL == "" {
		if e.IsProduction() {
			e.DatabaseURL = "/data/prod.db"
		} else {
			e.DatabaseURL = "data/dev.db"
		}
	}
	e.UploadsDir = v("UPLOADS_DIR")
	if e.UploadsDir == "" {
		if e.IsProduction() {
			e.UploadsDir = filepath.Join(filepath.Dir(e.DatabasePath()), "uploads")
		} else {
			e.UploadsDir = "local/uploads"
		}
	}

	var missing []string
	e.JWTSecret = v("JWT_SECRET_KEY")
	switch {
	case e.JWTSecret == "" && e.IsProduction():
		missing = append(missing, "JWT_SECRET_KEY")
	case e.JWTSecret == "":
		e.JWTSecret = DevJWTSecret
	case len(e.JWTSecret) < 32:
		bad("JWT_SECRET_KEY", "must be at least 32 characters")
	}
	e.AdminAuthKey = v("ADMIN_AUTH_KEY")
	switch {
	case e.AdminAuthKey == "" && e.IsProduction():
		missing = append(missing, "ADMIN_AUTH_KEY")
	case e.AdminAuthKey == "":
		e.AdminAuthKey = DevAdminAuthKey
	}
	if e.IsProduction() && (e.JWTSecret == DevJWTSecret || e.AdminAuthKey == DevAdminAuthKey) {
		bad("JWT_SECRET_KEY/ADMIN_AUTH_KEY", "the development defaults are refused in production")
	}
	if len(missing) > 0 {
		bad(strings.Join(missing, ", "), "required in production (openssl rand -base64 48)")
	}

	e.RPName = v("RP_NAME")
	if e.RPName == "" {
		e.RPName = "Groot"
	}
	e.RPID = v("RP_ID")
	if e.RPID == "" && originURL != nil {
		e.RPID = originURL.Hostname()
	}
	for _, o := range strings.Split(v("CORS_ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			e.CORSOrigins = append(e.CORSOrigins, strings.TrimSuffix(o, "/"))
		}
	}

	proxies := PrivateNetworks
	if tp := v("TRUSTED_PROXIES"); strings.EqualFold(tp, "none") {
		proxies = nil
	} else if tp != "" {
		proxies = strings.Split(tp, ",")
	}
	for _, p := range proxies {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !strings.Contains(p, "/") {
			if a, err := netip.ParseAddr(p); err == nil {
				e.TrustedProxies = append(e.TrustedProxies, netip.PrefixFrom(a, a.BitLen()))
				continue
			}
		}
		pf, err := netip.ParsePrefix(p)
		if err != nil {
			bad("TRUSTED_PROXIES", fmt.Sprintf("%q is not an IP address or CIDR range", p))
			continue
		}
		e.TrustedProxies = append(e.TrustedProxies, pf.Masked())
	}

	e.LogLevel = strings.ToLower(v("LOG_LEVEL"))
	switch e.LogLevel {
	case "", "trace", "debug", "info", "warn", "error", "fatal", "silent":
	default:
		bad("LOG_LEVEL", "must be trace, debug, info, warn, error, fatal or silent")
	}
	e.SentryDSN, e.SentryRelease = v("SENTRY_DSN"), v("SENTRY_RELEASE")
	e.DefaultModel = v("DEFAULT_MODEL")
	e.OTLPEndpoint, e.OTLPLogsEndpt = v("OTEL_EXPORTER_OTLP_ENDPOINT"), v("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")
	e.OTLPHeaders, e.OTLPLogsHeaders = v("OTEL_EXPORTER_OTLP_HEADERS"), v("OTEL_EXPORTER_OTLP_LOGS_HEADERS")
	e.OTELLogsExport, e.OTELServiceName = v("OTEL_LOGS_EXPORTER"), v("OTEL_SERVICE_NAME")
	e.PushoverUser, e.PushoverToken = v("PUSHOVER_USER_KEY"), v("PUSHOVER_API_TOKEN")

	if len(problems) > 0 {
		return e, errors.New("invalid environment variables:\n" + strings.Join(problems, "\n"))
	}
	return e, nil
}

// RateLimitWindow allows Max requests per Window per client address.
type RateLimitWindow struct {
	Window time.Duration
	Max    int
}

// Config is the application's settings. Defaults (Default) follow groot's
// config.ts; docs/groot/config.md lists them.
type Config struct {
	App struct {
		Name string
	}
	Auth struct {
		SessionTTL         time.Duration // groot: auth.jwtExpiresIn ("30d")
		PasswordIterations int
	}
	Jobs struct {
		Enabled           bool
		PollInterval      time.Duration
		BatchSize         int
		RetryLimit        int
		RetryDelay        time.Duration
		ActiveTimeout     time.Duration
		KeepCompletedDays int
		RunInline         bool
	}
	Logging struct {
		Level string // debug | info | warn | error | silent
	}
	Passkey struct {
		RPName string
		RPID   string
		Origin string
	}
	RateLimits struct {
		Auth, Admin, Storage, Upload, OAuth RateLimitWindow
	}
	MCP struct {
		Path                      string
		AllowedOrigins            []string
		DynamicClientRegistration bool
		AccessTokenTTL            time.Duration
		RefreshTokenTTL           time.Duration
	}
	Storage struct {
		MaxUploadBytes int64
	}
	Sentry struct {
		DSN, Release string
	}
}

// Default derives the default Config from env.
func Default(env Env) Config {
	var c Config
	c.App.Name = "Groot"
	c.Auth.SessionTTL = 30 * 24 * time.Hour
	c.Auth.PasswordIterations = 100_000
	c.Jobs.Enabled = !env.IsTest()
	c.Jobs.PollInterval = 5 * time.Second
	c.Jobs.BatchSize = 10
	c.Jobs.RetryLimit = 3
	c.Jobs.RetryDelay = 60 * time.Second
	c.Jobs.ActiveTimeout = 300 * time.Second
	c.Jobs.KeepCompletedDays = 7
	c.Jobs.RunInline = true
	switch {
	case env.LogLevel != "":
		c.Logging.Level = env.LogLevel
	case env.IsTest():
		c.Logging.Level = "silent"
	case env.IsProduction():
		c.Logging.Level = "info"
	default:
		c.Logging.Level = "debug"
	}
	c.Passkey.RPName, c.Passkey.RPID, c.Passkey.Origin = env.RPName, env.RPID, env.Origin
	c.RateLimits.Auth = RateLimitWindow{Window: 15 * time.Minute, Max: 20}
	c.RateLimits.Admin = RateLimitWindow{Window: 15 * time.Minute, Max: 20}
	c.RateLimits.Storage = RateLimitWindow{Window: 15 * time.Minute, Max: 100}
	c.RateLimits.Upload = RateLimitWindow{Window: 15 * time.Minute, Max: 50}
	c.RateLimits.OAuth = RateLimitWindow{Window: 15 * time.Minute, Max: 60}
	c.MCP.Path = "/mcp"
	c.MCP.DynamicClientRegistration = true
	c.MCP.AccessTokenTTL = time.Hour
	c.MCP.RefreshTokenTTL = 30 * 24 * time.Hour
	c.Storage.MaxUploadBytes = 100 << 20 // groot: MAX_UPLOAD_BYTES in storage.routes.ts
	c.Sentry.DSN, c.Sentry.Release = env.SentryDSN, env.SentryRelease
	return c
}

// Load parses the environment and builds the Config, applying override
// (may be nil) to the defaults.
func Load(get Getenv, override func(env Env, c *Config)) (Env, Config, error) {
	env, err := ParseEnv(get)
	if err != nil {
		return env, Config{}, err
	}
	c := Default(env)
	if override != nil {
		override(env, &c)
	}
	return env, c, nil
}
