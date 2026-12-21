package mcp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
)

// The OAuth 2.1 authorization server in front of the endpoint: the code
// flow with PKCE (S256 only), RFC 8707 resource indicators, RFC 9207 iss
// in every authorization response, rotating refresh tokens and RFC 7009
// revocation. Pending requests and codes live in kv with a TTL and are
// consumed with Take, so each is used at most once across processes.

const (
	requestTTL = 10 * time.Minute
	codeTTL    = 5 * time.Minute
)

// SupportedScopes are the scopes the server grants.
var SupportedScopes = []string{Scope}

type pendingAuthorization struct {
	ClientID           string  `json:"clientId"`
	ClientName         string  `json:"clientName"`
	ClientURI          *string `json:"clientUri"`
	LogoURI            *string `json:"logoUri"`
	Kind               string  `json:"kind"`
	RedirectURI        string  `json:"redirectUri"`
	RedirectIsLoopback bool    `json:"redirectIsLoopback"`
	Scope              string  `json:"scope"`
	State              *string `json:"state,omitempty"`
	CodeChallenge      string  `json:"codeChallenge"`
	Resource           string  `json:"resource"`
}

type authorizationCode struct {
	ClientID      string `json:"clientId"`
	ClientName    string `json:"clientName"`
	RedirectURI   string `json:"redirectUri"`
	Scope         string `json:"scope"`
	CodeChallenge string `json:"codeChallenge"`
	Resource      string `json:"resource"`
	UserID        int64  `json:"userId"`
}

// clientRedirect is redirectURI with params (nil values skipped) and iss.
func (s *Service) clientRedirect(redirectURI string, params [][2]*string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI
	}
	q := u.Query()
	for _, p := range params {
		if p[1] != nil {
			q.Set(*p[0], *p[1])
		}
	}
	q.Set("iss", s.Issuer())
	u.RawQuery = q.Encode()
	return u.String()
}

func kvp(k string, v *string) [2]*string { return [2]*string{&k, v} }
func ptr(s string) *string               { return &s }

// consentError is the consent page showing an error that cannot be sent
// to the client.
func consentError(code, description string) string {
	return ConsentPath + "?" + url.Values{"error": {code}, "error_description": {description}}.Encode()
}

func parseScope(scope string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range strings.Split(scope, " ") {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{Scope}
	}
	return out
}

func supportedScope(s string) bool {
	for _, x := range SupportedScopes {
		if x == s {
			return true
		}
	}
	return false
}

// StartAuthorization is GET /oauth/authorize: it checks the request and
// parks it for the consent page, returning where to send the browser (the
// consent page, or the client's redirect_uri with an error). A request
// whose client or redirect URI cannot be trusted is never redirected to
// the client; the consent page shows the error instead. query holds the
// first value of each parameter that was sent.
func (s *Service) StartAuthorization(ctx context.Context, query map[string]string) (string, error) {
	clientID := query["client_id"]
	if clientID == "" {
		return consentError("invalid_request", "client_id is required"), nil
	}
	c, err := s.resolveClient(ctx, clientID)
	var oe *OAuthError
	if errors.As(err, &oe) {
		return consentError(oe.Code, oe.Description), nil
	}
	if err != nil {
		return "", err
	}

	redirectURI := query["redirect_uri"]
	if redirectURI == "" && len(c.RedirectURIs) == 1 {
		redirectURI = c.RedirectURIs[0]
	}
	if redirectURI == "" {
		return consentError("invalid_request", "redirect_uri is required"), nil
	}
	if !redirectURIMatches(c.RedirectURIs, redirectURI) {
		return consentError("invalid_request", "redirect_uri is not registered for this client"), nil
	}

	var state *string
	if v, ok := query["state"]; ok {
		state = &v
	}
	fail := func(code, description string) (string, error) {
		return s.clientRedirect(redirectURI, [][2]*string{
			kvp("error", &code), kvp("error_description", &description), kvp("state", state)}), nil
	}
	if query["response_type"] != "code" {
		return fail("unsupported_response_type", "Only response_type=code is supported")
	}
	challenge := query["code_challenge"]
	if challenge == "" {
		return fail("invalid_request", "code_challenge is required (PKCE)")
	}
	method, ok := query["code_challenge_method"]
	if !ok {
		method = "plain"
	}
	if method != "S256" {
		return fail("invalid_request", "code_challenge_method must be S256")
	}
	scopes := parseScope(query["scope"])
	for _, sc := range scopes {
		if !supportedScope(sc) {
			return fail("invalid_scope", "Unknown scope: "+sc)
		}
	}
	resource, ok := query["resource"]
	if !ok {
		resource = s.ResourceURL()
	}
	if !sameResource(resource, s.ResourceURL()) {
		return fail("invalid_target", "This server issues tokens only for "+s.ResourceURL())
	}

	loopback := true
	for _, uri := range c.RedirectURIs {
		u, err := url.Parse(uri)
		if err != nil || !isLoopbackHost(u.Hostname()) {
			loopback = false
		}
	}
	id := randomID()
	pending := pendingAuthorization{ClientID: c.ID, ClientName: c.Name, ClientURI: c.ClientURI, LogoURI: c.LogoURI,
		Kind: c.Kind, RedirectURI: redirectURI, RedirectIsLoopback: loopback, Scope: strings.Join(scopes, " "),
		State: state, CodeChallenge: challenge, Resource: s.ResourceURL()}
	if err := s.kv.Set(ctx, "request:"+id, pending, requestTTL); err != nil {
		return "", err
	}
	return ConsentPath + "?" + url.Values{"request": {id}}.Encode(), nil
}

func requestNotFound() *api.Error {
	return api.NewError(http.StatusNotFound, "AUTHORIZATION_REQUEST_NOT_FOUND",
		"This authorization request has expired or was already answered. Start connecting again from your MCP client.")
}

// AuthorizationRequestView is a pending request as the consent page shows it.
type AuthorizationRequestView struct {
	ID     string `json:"id"`
	Client struct {
		ID      string  `json:"id"`
		Name    string  `json:"name"`
		URI     *string `json:"uri"`
		LogoURI *string `json:"logoUri"`
		// metadata-document: identified by an HTTPS URL its publisher
		// controls (Host is its host). registered: its name is unverified.
		Kind string  `json:"kind"`
		Host *string `json:"host"`
	} `json:"client"`
	RedirectURI        string      `json:"redirectUri"`
	RedirectHost       string      `json:"redirectHost"`
	RedirectIsLoopback bool        `json:"redirectIsLoopback"`
	Scopes             []ScopeView `json:"scopes"`
}

// ScopeView is a scope and its consent-page wording.
type ScopeView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// AuthorizationRequest returns the pending request id (404
// AUTHORIZATION_REQUEST_NOT_FOUND when expired or answered).
func (s *Service) AuthorizationRequest(ctx context.Context, id string) (AuthorizationRequestView, error) {
	var v AuthorizationRequestView
	var p pendingAuthorization
	ok, err := s.kv.Get(ctx, "request:"+id, &p)
	if err != nil {
		return v, err
	}
	if !ok {
		return v, requestNotFound()
	}
	v.ID = id
	v.Client.ID, v.Client.Name, v.Client.URI, v.Client.LogoURI, v.Client.Kind =
		p.ClientID, p.ClientName, p.ClientURI, p.LogoURI, p.Kind
	if p.Kind == "metadata-document" {
		if u, err := url.Parse(p.ClientID); err == nil {
			v.Client.Host = ptr(strings.ToLower(u.Host))
		}
	}
	v.RedirectURI = p.RedirectURI
	if u, err := url.Parse(p.RedirectURI); err == nil {
		v.RedirectHost = strings.ToLower(u.Host)
		if v.RedirectHost == "" {
			v.RedirectHost = strings.ToLower(u.Scheme)
		}
	}
	v.RedirectIsLoopback = p.RedirectIsLoopback
	for _, name := range strings.Split(p.Scope, " ") {
		d, ok := scopeDescriptions[name]
		if !ok {
			d = name
		}
		v.Scopes = append(v.Scopes, ScopeView{Name: name, Description: d})
	}
	return v, nil
}

// DecideAuthorization is the signed-in user's answer to a pending
// request. It consumes the request either way and returns the client
// redirect: with a single-use code on approval, access_denied otherwise.
func (s *Service) DecideAuthorization(ctx context.Context, id string, userID int64, approve bool) (string, error) {
	var p pendingAuthorization
	ok, err := s.kv.Take(ctx, "request:"+id, &p)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", requestNotFound()
	}
	if !approve {
		return s.clientRedirect(p.RedirectURI, [][2]*string{kvp("error", ptr("access_denied")),
			kvp("error_description", ptr("The user denied the request")), kvp("state", p.State)}), nil
	}
	code := randomToken(PrefixAuthorizationCode)
	rec := authorizationCode{ClientID: p.ClientID, ClientName: p.ClientName, RedirectURI: p.RedirectURI,
		Scope: p.Scope, CodeChallenge: p.CodeChallenge, Resource: p.Resource, UserID: userID}
	if err := s.kv.Set(ctx, "code:"+HashToken(code), rec, codeTTL); err != nil {
		return "", err
	}
	return s.clientRedirect(p.RedirectURI, [][2]*string{kvp("code", &code), kvp("state", p.State)}), nil
}

// ── Token endpoint ───────────────────────────────────────────────────

// TokenResponse is /oauth/token's answer.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"` // Bearer
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

type minted struct {
	access, refresh               string
	accessExpires, refreshExpires int64
	accessHash, refreshHash       string
}

func (s *Service) mint() minted {
	now := s.now()
	m := minted{access: randomToken(PrefixAccessToken), refresh: randomToken(PrefixRefreshToken),
		accessExpires:  now.Add(s.cfg.MCP.AccessTokenTTL).UnixMilli(),
		refreshExpires: now.Add(s.cfg.MCP.RefreshTokenTTL).UnixMilli()}
	m.accessHash, m.refreshHash = HashToken(m.access), HashToken(m.refresh)
	return m
}

func (s *Service) tokenResponse(m minted, scope string) TokenResponse {
	return TokenResponse{AccessToken: m.access, TokenType: "Bearer",
		ExpiresIn: int64(s.cfg.MCP.AccessTokenTTL / time.Second), RefreshToken: m.refresh, Scope: scope}
}

func (s *Service) exchangeCode(ctx context.Context, form map[string]string, clientID string) (TokenResponse, error) {
	if form["code"] == "" {
		return TokenResponse{}, oauthFail("invalid_request", "code is required")
	}
	if form["code_verifier"] == "" {
		return TokenResponse{}, oauthFail("invalid_request", "code_verifier is required")
	}
	var code authorizationCode
	ok, err := s.kv.Take(ctx, "code:"+HashToken(form["code"]), &code)
	if err != nil {
		return TokenResponse{}, err
	}
	if !ok || code.ClientID != clientID {
		return TokenResponse{}, oauthFail("invalid_grant", "The authorization code is invalid or expired")
	}
	if uri, sent := form["redirect_uri"]; sent && uri != code.RedirectURI {
		return TokenResponse{}, oauthFail("invalid_grant", "redirect_uri does not match the authorization request")
	}
	if S256Challenge(form["code_verifier"]) != code.CodeChallenge {
		return TokenResponse{}, oauthFail("invalid_grant", "code_verifier does not match the code_challenge")
	}
	if res, sent := form["resource"]; sent && !sameResource(res, code.Resource) {
		return TokenResponse{}, oauthFail("invalid_target", "resource does not match the authorization request")
	}
	m := s.mint()
	now := s.now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO oauth_grants (user_id, client_id, client_name, scope, resource,
		access_token_hash, access_token_expires_at, refresh_token_hash, refresh_token_expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, code.UserID, code.ClientID, code.ClientName, code.Scope, code.Resource,
		m.accessHash, m.accessExpires, m.refreshHash, m.refreshExpires, now, now); err != nil {
		return TokenResponse{}, err
	}
	return s.tokenResponse(m, code.Scope), nil
}

func (s *Service) refresh(ctx context.Context, form map[string]string, clientID string) (TokenResponse, error) {
	if form["refresh_token"] == "" {
		return TokenResponse{}, oauthFail("invalid_request", "refresh_token is required")
	}
	presented := HashToken(form["refresh_token"])
	invalid := oauthFail("invalid_grant", "The refresh token is invalid or expired")
	var id, expires int64
	var grantClient, grantScope, resource string
	err := s.db.QueryRowContext(ctx, `SELECT id, client_id, scope, resource, refresh_token_expires_at
		FROM oauth_grants WHERE refresh_token_hash = ?`, presented).Scan(&id, &grantClient, &grantScope, &resource, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenResponse{}, invalid
	}
	if err != nil {
		return TokenResponse{}, err
	}
	if grantClient != clientID || expires <= s.now().UnixMilli() {
		return TokenResponse{}, invalid
	}
	if res, sent := form["resource"]; sent && !sameResource(res, resource) {
		return TokenResponse{}, oauthFail("invalid_target", "resource does not match the grant")
	}
	granted := map[string]bool{}
	for _, sc := range strings.Split(grantScope, " ") {
		granted[sc] = true
	}
	scopes := strings.Split(grantScope, " ")
	if form["scope"] != "" {
		scopes = parseScope(form["scope"])
	}
	for _, sc := range scopes {
		if !granted[sc] {
			return TokenResponse{}, oauthFail("invalid_scope", "A refresh cannot widen the granted scope")
		}
	}
	// Rotate in one compare-and-set: of two refreshes racing with one
	// token, only the first finds its hash still in place.
	m := s.mint()
	scope := strings.Join(scopes, " ")
	res, err := s.db.ExecContext(ctx, `UPDATE oauth_grants SET access_token_hash = ?, access_token_expires_at = ?,
		refresh_token_hash = ?, refresh_token_expires_at = ?, scope = ?, updated_at = ?
		WHERE id = ? AND refresh_token_hash = ?`, m.accessHash, m.accessExpires, m.refreshHash, m.refreshExpires,
		scope, s.now().UnixMilli(), id, presented)
	if err != nil {
		return TokenResponse{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return TokenResponse{}, invalid
	}
	return s.tokenResponse(m, scope), nil
}

// ExchangeToken is POST /oauth/token: the authorization_code and
// refresh_token grants. Errors are *OAuthError (or unexpected).
func (s *Service) ExchangeToken(ctx context.Context, form map[string]string, authorization string) (TokenResponse, error) {
	grant := form["grant_type"]
	if grant != "authorization_code" && grant != "refresh_token" {
		msg := "grant_type is required"
		if grant != "" {
			msg = "grant_type " + grant + " is not supported"
		}
		return TokenResponse{}, oauthFail("unsupported_grant_type", msg)
	}
	clientID, err := s.authenticateClient(ctx, form, authorization)
	if err != nil {
		return TokenResponse{}, err
	}
	if grant == "authorization_code" {
		return s.exchangeCode(ctx, form, clientID)
	}
	return s.refresh(ctx, form, clientID)
}

// RevokeToken is POST /oauth/revoke (RFC 7009): it ends the grant a token
// of the client belongs to. An unknown token is not an error.
func (s *Service) RevokeToken(ctx context.Context, form map[string]string, authorization string) error {
	clientID, err := s.authenticateClient(ctx, form, authorization)
	if err != nil {
		return err
	}
	if form["token"] == "" {
		return oauthFail("invalid_request", "token is required")
	}
	hash := HashToken(form["token"])
	_, err = s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE client_id = ?
		AND (access_token_hash = ? OR refresh_token_hash = ?)`, clientID, hash, hash)
	return err
}

// ── Resource server ──────────────────────────────────────────────────

type verifiedAccess struct {
	User     auth.User
	GrantID  int64
	ClientID string
	Scopes   []string
	Resource string
}

// verifyAccessToken returns the grant an access token belongs to; ok is
// false for an unknown or expired one. It records the use, at most once
// a minute.
func (s *Service) verifyAccessToken(ctx context.Context, token string) (v verifiedAccess, ok bool, err error) {
	if !strings.HasPrefix(token, PrefixAccessToken) {
		return v, false, nil
	}
	var scope string
	var expires int64
	var name sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT g.id, g.client_id, g.scope, g.resource, g.access_token_expires_at,
		u.id, u.email, u.name, u.is_admin, u.created_at
		FROM oauth_grants g JOIN users u ON u.id = g.user_id WHERE g.access_token_hash = ?`, HashToken(token)).
		Scan(&v.GrantID, &v.ClientID, &scope, &v.Resource, &expires,
			&v.User.ID, &v.User.Email, &name, &v.User.IsAdmin, &v.User.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if name.Valid {
		v.User.Name = &name.String
	}
	now := s.now().UnixMilli()
	if expires <= now {
		return v, false, nil
	}
	v.Scopes = strings.Split(scope, " ")
	_, err = s.db.ExecContext(ctx, `UPDATE oauth_grants SET last_used_at = ?
		WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)`, now, v.GrantID, now-touchInterval.Milliseconds())
	return v, err == nil, err
}

// ── Connected apps ───────────────────────────────────────────────────

// Connection is an app the user connected through OAuth.
type Connection struct {
	ID         int64    `json:"id"`
	ClientID   string   `json:"clientId"`
	ClientName string   `json:"clientName"`
	Scopes     []string `json:"scopes"`
	LastUsedAt *string  `json:"lastUsedAt"`
	CreatedAt  string   `json:"createdAt"`
}

// ListConnections returns userID's connected apps, newest first.
func (s *Service) ListConnections(ctx context.Context, userID int64) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, client_id, client_name, scope, last_used_at, created_at
		FROM oauth_grants WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		var c Connection
		var scope string
		var used sql.NullInt64
		var created int64
		if err := rows.Scan(&c.ID, &c.ClientID, &c.ClientName, &scope, &used, &created); err != nil {
			return nil, err
		}
		c.Scopes, c.LastUsedAt, c.CreatedAt = strings.Split(scope, " "), isoTimePtr(nullPtr(used)), isoTime(created)
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteConnection disconnects an app: its access and refresh tokens
// stop working at once (404 when userID has no such connection).
func (s *Service) DeleteConnection(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return api.NotFound("Connection not found")
	}
	return nil
}
