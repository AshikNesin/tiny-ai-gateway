package mcp

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ashiknesin/tiny-ai-gateway/kit/api"
	"github.com/ashiknesin/tiny-ai-gateway/kit/auth"
	"github.com/ashiknesin/tiny-ai-gateway/kit/ratelimit"
)

// Register adds the account routes to rt (usually /api/v1) behind
// RequireSession, and the public endpoint, discovery and OAuth routes
// at the root of rt's mux.
func (s *Service) Register(rt *api.Router) {
	s.registerAccount(rt.Group("/mcp", s.opt.Auth.RequireSession))
	s.registerPublic(api.NewRouter(rt.Mux()))
}

// ── Public surface ───────────────────────────────────────────────────

func (s *Service) oauthLimit() []api.Middleware {
	if s.opt.Limits == nil || s.opt.Limits.OAuth == nil {
		return nil
	}
	return []api.Middleware{(*ratelimit.Limiter).Middleware(s.opt.Limits.OAuth)}
}

func (s *Service) authorizationServerMetadata() map[string]any {
	iss := s.Issuer()
	m := map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/oauth/authorize",
		"token_endpoint":                                 iss + "/oauth/token",
		"revocation_endpoint":                            iss + "/oauth/revoke",
		"scopes_supported":                               SupportedScopes,
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_basic", "client_secret_post"},
		"revocation_endpoint_auth_methods_supported":     []string{"none", "client_secret_basic", "client_secret_post"},
		"client_id_metadata_document_supported":          !s.opt.DisableClientIDMetadataDocuments,
		"authorization_response_iss_parameter_supported": true,
	}
	if s.cfg.MCP.DynamicClientRegistration {
		m["registration_endpoint"] = iss + "/oauth/register"
	}
	return m
}

func (s *Service) protectedResourceMetadata() map[string]any {
	return map[string]any{
		"resource":                 s.ResourceURL(),
		"authorization_servers":    []string{s.Issuer()},
		"scopes_supported":         SupportedScopes,
		"bearer_methods_supported": []string{"header"},
		"resource_name":            s.cfg.App.Name,
	}
}

// writeOAuthError writes {error, error_description}.
func writeOAuthError(w http.ResponseWriter, e *OAuthError) {
	if e.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
	}
	api.Raw(w, e.Status, map[string]string{"error": e.Code, "error_description": e.Description})
}

// oauthResult writes err as an OAuth error when it is one, else returns
// it for the envelope.
func oauthResult(w http.ResponseWriter, err error) error {
	var oe *OAuthError
	if errors.As(err, &oe) {
		writeOAuthError(w, oe)
		return nil
	}
	return err
}

// readForm returns an OAuth POST's fields: urlencoded per RFC 6749, JSON
// tolerated; only string values; the first of repeated fields.
func readForm(r *http.Request) map[string]string {
	form := map[string]string{}
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, api.MaxBodyBytes))
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		for k, v := range m {
			if s, ok := v.(string); ok {
				form[k] = s
			}
		}
		return form
	}
	r.Body = http.MaxBytesReader(nil, r.Body, api.MaxBodyBytes)
	if err := r.ParseForm(); err != nil {
		return form
	}
	for k, v := range r.PostForm {
		if len(v) > 0 {
			form[k] = v[0]
		}
	}
	return form
}

func (s *Service) registerPublic(root *api.Router) {
	limit := s.oauthLimit()
	resourceMetadata := func(w http.ResponseWriter, r *http.Request) error {
		api.Raw(w, http.StatusOK, s.protectedResourceMetadata())
		return nil
	}
	root.Get("/.well-known/oauth-protected-resource", resourceMetadata)
	if p := s.resourcePath(); p != "/" {
		root.Get("/.well-known/oauth-protected-resource"+p, resourceMetadata)
	}
	root.Get("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) error {
		api.Raw(w, http.StatusOK, s.authorizationServerMetadata())
		return nil
	})

	root.Get("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) error {
		query := map[string]string{}
		for k, v := range r.URL.Query() {
			if len(v) > 0 {
				query[k] = v[0]
			}
		}
		to, err := s.StartAuthorization(r.Context(), query)
		if err != nil {
			return err
		}
		w.Header().Set("Location", to)
		w.WriteHeader(http.StatusFound)
		return nil
	}, limit...)

	root.Post("/oauth/token", func(w http.ResponseWriter, r *http.Request) error {
		tokens, err := s.ExchangeToken(r.Context(), readForm(r), r.Header.Get("Authorization"))
		if err != nil {
			return oauthResult(w, err)
		}
		api.Raw(w, http.StatusOK, tokens)
		return nil
	}, limit...)

	root.Post("/oauth/revoke", func(w http.ResponseWriter, r *http.Request) error {
		if err := s.RevokeToken(r.Context(), readForm(r), r.Header.Get("Authorization")); err != nil {
			return oauthResult(w, err)
		}
		w.WriteHeader(http.StatusOK)
		return nil
	}, limit...)

	root.Post("/oauth/register", func(w http.ResponseWriter, r *http.Request) error {
		if !s.cfg.MCP.DynamicClientRegistration {
			writeOAuthError(w, oauthFail("invalid_request", "Dynamic client registration is disabled"))
			return nil
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, api.MaxBodyBytes))
		out, err := s.RegisterClient(r.Context(), raw)
		if err != nil {
			return oauthResult(w, err)
		}
		api.Raw(w, http.StatusCreated, out)
		return nil
	}, limit...)

	root.Handle(s.cfg.MCP.Path, s.serveEndpoint)
}

// originAllowed: the app's own origin, CORS_ALLOWED_ORIGINS and
// cfg.MCP.AllowedOrigins; a request with no Origin (not a browser) passes.
func (s *Service) originAllowed(origin string) bool {
	return origin == "" || origin == s.Issuer() || slices.Contains(s.opt.Env.CORSOrigins, origin) ||
		slices.Contains(s.cfg.MCP.AllowedOrigins, origin)
}

func (s *Service) challenge(code, description string) string {
	parts := []string{`resource_metadata="` + s.ResourceMetadataURL() + `"`, `scope="` + Scope + `"`}
	if code != "" {
		parts = append(parts, `error="`+code+`"`, `error_description="`+description+`"`)
	}
	return "Bearer " + strings.Join(parts, ", ")
}

// unauthorized is the 401 with the RFC 9728 challenge; description ""
// means no credential was sent.
func (s *Service) unauthorized(w http.ResponseWriter, description string) {
	if description == "" {
		w.Header().Set("WWW-Authenticate", s.challenge("", ""))
		api.Raw(w, http.StatusUnauthorized, map[string]string{"error": "invalid_request", "error_description": "Authorization required"})
		return
	}
	w.Header().Set("WWW-Authenticate", s.challenge("invalid_token", description))
	api.Raw(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token", "error_description": description})
}

// authenticate returns the caller a bearer credential (an access token
// or an API key) signs in; ok is false once the refusal is written.
func (s *Service) authenticate(w http.ResponseWriter, r *http.Request) (Caller, bool, error) {
	header := r.Header.Get("Authorization")
	if len(header) < 7 || !strings.EqualFold(header[:7], "bearer ") {
		s.unauthorized(w, "")
		return Caller{}, false, nil
	}
	token := strings.TrimSpace(header[7:])
	if strings.HasPrefix(token, PrefixAPIKey) {
		id, user, ok, err := s.VerifyAPIKey(r.Context(), token)
		if err != nil {
			return Caller{}, false, err
		}
		if !ok {
			s.unauthorized(w, "The API key is invalid, deleted or expired")
			return Caller{}, false, nil
		}
		return Caller{User: user, Scopes: []string{Scope}, Via: "api_key", ClientID: "api_key:" + strconv.FormatInt(id, 10)}, true, nil
	}
	access, ok, err := s.verifyAccessToken(r.Context(), token)
	if err != nil {
		return Caller{}, false, err
	}
	if !ok {
		s.unauthorized(w, "The access token is invalid or expired")
		return Caller{}, false, nil
	}
	// RFC 8707 audience check: a token is good only for its resource.
	if !sameResource(access.Resource, s.ResourceURL()) {
		s.unauthorized(w, "The access token was issued for another resource")
		return Caller{}, false, nil
	}
	if !slices.Contains(access.Scopes, Scope) {
		msg := "The " + Scope + " scope is required"
		w.Header().Set("WWW-Authenticate", s.challenge("insufficient_scope", msg))
		api.Raw(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope", "error_description": msg})
		return Caller{}, false, nil
	}
	return Caller{User: access.User, Scopes: access.Scopes, Via: "oauth", ClientID: access.ClientID}, true, nil
}

func (s *Service) serveEndpoint(w http.ResponseWriter, r *http.Request) error {
	// Let a browser-based client read the challenge.
	w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, MCP-Protocol-Version")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	if !s.originAllowed(r.Header.Get("Origin")) {
		api.Raw(w, http.StatusForbidden, map[string]string{"error": "forbidden", "error_description": "Origin not allowed"})
		return nil
	}
	caller, ok, err := s.authenticate(w, r)
	if err != nil || !ok {
		return err
	}
	if r.Method != http.MethodPost {
		// Stateless: no standalone SSE stream (GET) and no session to end (DELETE).
		w.Header().Set("Allow", "POST, OPTIONS")
		rpcFail(w, http.StatusMethodNotAllowed, -32000, "Method not allowed.")
		return nil
	}
	s.serveRPC(w, r, caller)
	return nil
}

// ── Account routes ───────────────────────────────────────────────────

// ServerInfo is GET /mcp/server: where clients connect.
type ServerInfo struct {
	URL    string `json:"url"`
	Issuer string `json:"issuer"`
}

// CreateAPIKeyInput is POST /mcp/keys' body.
type CreateAPIKeyInput struct {
	Name *string `json:"name"`
	// Days until the key stops working; omitted or null: never.
	ExpiresInDays *float64 `json:"expiresInDays"`
}

// Validate applies groot's createApiKeySchema (and trims the name).
func (in *CreateAPIKeyInput) Validate() error {
	f := api.Fields{}
	switch {
	case in.Name == nil:
		f.Add("name", "Invalid input: expected string, received undefined")
	default:
		*in.Name = strings.TrimSpace(*in.Name)
		if *in.Name == "" {
			f.Add("name", "Name is required")
		} else if utf8.RuneCountInString(*in.Name) > 100 {
			f.Add("name", "Name is too long")
		}
	}
	if d := in.ExpiresInDays; d != nil {
		switch {
		case *d != math.Trunc(*d):
			f.Add("expiresInDays", "Invalid input: expected int, received number")
		case *d <= 0:
			f.Add("expiresInDays", "Too small: expected number to be >0")
		case *d > 3650:
			f.Add("expiresInDays", "Too big: expected number to be <=3650")
		}
	}
	return f.Err()
}

// AuthorizationDecisionInput is POST /mcp/authorizations/{id}'s body.
type AuthorizationDecisionInput struct {
	Approve *bool `json:"approve"`
}

// Validate requires approve.
func (in *AuthorizationDecisionInput) Validate() error {
	if in.Approve == nil {
		return api.Invalid("approve", "Invalid input: expected boolean, received undefined")
	}
	return nil
}

var digits = regexp.MustCompile(`^\d+$`)

// parseID is groot's parseId: a positive integer path parameter.
func parseID(r *http.Request) (int64, error) {
	v := r.PathValue("id")
	if v == "" {
		return 0, api.BadRequest("Missing id parameter")
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if !digits.MatchString(v) || err != nil || id < 1 {
		return 0, api.BadRequest("Invalid id format")
	}
	return id, nil
}

func (s *Service) registerAccount(g *api.Router) {
	g.Get("/server", func(w http.ResponseWriter, r *http.Request) error {
		return api.Send(w, ServerInfo{URL: s.ResourceURL(), Issuer: s.Issuer()})
	})

	g.Get("/keys", func(w http.ResponseWriter, r *http.Request) error {
		keys, err := s.ListAPIKeys(r.Context(), auth.MustUser(r).ID)
		if err != nil {
			return err
		}
		return api.Send(w, keys)
	})
	g.Post("/keys", func(w http.ResponseWriter, r *http.Request) error {
		var in CreateAPIKeyInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		var days *int
		if in.ExpiresInDays != nil {
			d := int(*in.ExpiresInDays)
			days = &d
		}
		created, err := s.CreateAPIKey(r.Context(), auth.MustUser(r).ID, *in.Name, days)
		if err != nil {
			return err
		}
		return api.Created(w, created)
	})
	g.Delete("/keys/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, err := parseID(r)
		if err != nil {
			return err
		}
		if err := s.DeleteAPIKey(r.Context(), auth.MustUser(r).ID, id); err != nil {
			return err
		}
		return api.NoContent(w)
	})

	g.Get("/connections", func(w http.ResponseWriter, r *http.Request) error {
		conns, err := s.ListConnections(r.Context(), auth.MustUser(r).ID)
		if err != nil {
			return err
		}
		return api.Send(w, conns)
	})
	g.Delete("/connections/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, err := parseID(r)
		if err != nil {
			return err
		}
		if err := s.DeleteConnection(r.Context(), auth.MustUser(r).ID, id); err != nil {
			return err
		}
		return api.NoContent(w)
	})

	g.Get("/authorizations/{id}", func(w http.ResponseWriter, r *http.Request) error {
		view, err := s.AuthorizationRequest(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		return api.Send(w, view)
	})
	g.Post("/authorizations/{id}", func(w http.ResponseWriter, r *http.Request) error {
		var in AuthorizationDecisionInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		to, err := s.DecideAuthorization(r.Context(), r.PathValue("id"), auth.MustUser(r).ID, *in.Approve)
		if err != nil {
			return err
		}
		return api.Send(w, map[string]string{"redirectTo": to})
	})
}
