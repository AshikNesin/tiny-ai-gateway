// Package mcp makes the app a remote Model Context Protocol server, with
// the OAuth 2.1 authorization server and API keys clients sign in with
// (groot: packages/core/src/mcp, docs/features/mcp.md).
//
// RegisterPublic serves, at the app's root:
//
//	POST {cfg.MCP.Path}                                 Streamable HTTP, JSON-RPC 2.0 (Bearer access token or API key); other methods 405
//	GET  /.well-known/oauth-protected-resource[{path}]  RFC 9728 protected-resource metadata
//	GET  /.well-known/oauth-authorization-server        RFC 8414 authorization-server metadata
//	GET  /oauth/authorize                               authorization code + PKCE S256 → 302 /connect?request=… (rate limited)
//	POST /oauth/token                                   authorization_code, refresh_token (rotating) (rate limited)
//	POST /oauth/register                                RFC 7591 dynamic client registration (rate limited)
//	POST /oauth/revoke                                  RFC 7009 revocation (rate limited)
//
// Register serves the signed-in user's side, behind RequireSession
// (usually at /api/v1):
//
//	GET    {prefix}/mcp/server             {url, issuer}
//	GET    {prefix}/mcp/keys               the user's API keys
//	POST   {prefix}/mcp/keys               {name, expiresInDays?} → 201 {apiKey, secret}
//	DELETE {prefix}/mcp/keys/{id}          → 204
//	GET    {prefix}/mcp/connections        apps connected through OAuth
//	DELETE {prefix}/mcp/connections/{id}   disconnect: its tokens stop at once → 204
//	GET    {prefix}/mcp/authorizations/{id} a pending request, for the consent page
//	POST   {prefix}/mcp/authorizations/{id} {approve} → {redirectTo}
//
// The endpoint answers on the wire as groot's does: groot serves it with
// createMcpHandler from @modelcontextprotocol/server 2.4.0, and this
// package ports what that handler does (transport.go, classify.go,
// server.go). It speaks the 2026-07-28 revision (server/discover,
// subscriptions/listen, the protocol version in each request's _meta;
// JSON answers, or SSE once a tool sends a notification) and, unless
// Options.RejectLegacyClients, 2025-era clients statelessly (initialize;
// every request answered over SSE). Apps add tools with Service.AddTool,
// tell listening clients of a change with Service.NotifyToolsChanged, and
// send progress from a tool with Notify.
package mcp

import (
	"database/sql"
	"net/http"
	"net/url"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/kv"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/ratelimit"
)

// Options configures the MCP service. Zero values of the bool fields are
// groot's defaults.
type Options struct {
	DB     *sql.DB
	Env    config.Env     // CORSOrigins are allowed browser origins for /mcp
	Config *config.Config // App.Name, Passkey.Origin (ORIGIN), MCP.*
	Auth   *auth.Service  // RequireSession for the account routes
	Limits *ratelimit.Set // OAuth limits the /oauth/* endpoints; nil: none
	Now    func() time.Time

	// ServerName and ServerVersion are the serverInfo clients see
	// (default "groot", "1.0.0"); Instructions is sent with it.
	ServerName, ServerVersion, Instructions string

	// RejectLegacyClients serves only the 2026-07-28 revision
	// (groot: config.mcp.legacyClients = false).
	RejectLegacyClients bool
	// DisableClientIDMetadataDocuments refuses HTTPS-URL client ids
	// (groot: config.mcp.clientIdMetadataDocuments = false).
	DisableClientIDMetadataDocuments bool
	// HTTPClient fetches Client ID Metadata Documents. Nil: a client with
	// a 5 s timeout. Redirects are always refused.
	HTTPClient *http.Client
}

// Service is the MCP server, its OAuth authorization server and API keys.
type Service struct {
	opt   Options
	db    *sql.DB
	cfg   *config.Config
	kv    *kv.Store
	now   func() time.Time
	http  *http.Client
	tools []Tool
	bus   listenBus // subscriptions/listen streams
}

// New returns the MCP service.
func New(opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.ServerName == "" {
		opt.ServerName = "groot"
	}
	if opt.ServerVersion == "" {
		opt.ServerVersion = "1.0.0"
	}
	client := &http.Client{Timeout: metadataDocumentTimeout}
	if opt.HTTPClient != nil {
		c := *opt.HTTPClient
		client = &c
		if client.Timeout == 0 || client.Timeout > metadataDocumentTimeout {
			client.Timeout = metadataDocumentTimeout
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	return &Service{
		opt:  opt,
		db:   opt.DB,
		cfg:  opt.Config,
		kv:   kv.New(opt.DB, opt.Now).Namespace("oauth"),
		now:  opt.Now,
		http: client,
	}
}

// Issuer is the OAuth issuer: the app's public origin (ORIGIN).
func (s *Service) Issuer() string { return originOf(s.cfg.Passkey.Origin) }

// ResourceURL is the MCP endpoint's URL, the RFC 8707 resource its
// tokens are for.
func (s *Service) ResourceURL() string {
	base, _ := url.Parse(s.Issuer() + "/")
	ref, err := url.Parse(s.cfg.MCP.Path)
	if err != nil || base == nil {
		return s.Issuer() + s.cfg.MCP.Path
	}
	return base.ResolveReference(ref).String()
}

// ResourceMetadataURL is the RFC 9728 (path-aware) metadata URL.
func (s *Service) ResourceMetadataURL() string {
	path := s.resourcePath()
	if path == "/" {
		path = ""
	}
	return s.Issuer() + "/.well-known/oauth-protected-resource" + path
}

func (s *Service) resourcePath() string {
	u, err := url.Parse(s.ResourceURL())
	if err != nil || u.Path == "" {
		return "/"
	}
	return u.Path
}

// OpenCORSPaths are the paths a browser-based MCP client calls
// cross-origin; the app's CORS middleware should allow any origin on
// them (groot: MCP_OPEN_CORS_PATHS). A trailing * is a prefix match.
var OpenCORSPaths = []string{
	"/mcp",
	"/.well-known/oauth-protected-resource*",
	"/.well-known/oauth-authorization-server",
	"/oauth/token",
	"/oauth/register",
	"/oauth/revoke",
}
