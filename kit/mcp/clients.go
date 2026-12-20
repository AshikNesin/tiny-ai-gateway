package mcp

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// OAuthError is an OAuth error response ({error, error_description}).
type OAuthError struct {
	Code        string // error
	Description string // error_description
	Status      int    // 400 or 401
}

func (e *OAuthError) Error() string { return e.Code + ": " + e.Description }

func oauthFail(code, description string) *OAuthError {
	return &OAuthError{Code: code, Description: description, Status: http.StatusBadRequest}
}

func oauthFail401(code, description string) *OAuthError {
	return &OAuthError{Code: code, Description: description, Status: http.StatusUnauthorized}
}

// client is who an OAuth request comes from: a registered client (a row
// in oauth_clients) or one identified by a Client ID Metadata Document URL.
type client struct {
	ID           string
	Name         string
	RedirectURIs []string
	AuthMethod   string // none | client_secret_basic | client_secret_post
	SecretHash   *string
	ClientURI    *string
	LogoURI      *string
	Kind         string // metadata-document | registered
}

var blockedSchemes = map[string]bool{"javascript": true, "data": true, "file": true, "vbscript": true, "blob": true, "about": true}

func isLoopbackHost(hostname string) bool {
	switch strings.ToLower(strings.Trim(hostname, "[]")) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// redirectURIProblem says why a redirect URI cannot be registered, or ""
// when it can: an absolute URI with no fragment that is HTTPS, HTTP on a
// loopback host, or a native app's private-use scheme (cursor://…).
func redirectURIProblem(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" {
		return value + " is not an absolute URI"
	}
	if u.Fragment != "" {
		return value + " has a fragment"
	}
	scheme := strings.ToLower(u.Scheme)
	if blockedSchemes[scheme] {
		return value + " uses a forbidden scheme"
	}
	if scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return value + " must use HTTPS (plain HTTP is allowed only for localhost)"
	}
	return ""
}

// redirectURIMatches reports whether requested is one of registered: an
// exact match, except that a loopback redirect may use any port (RFC 8252
// §7.3), since a native app picks a free one each run.
func redirectURIMatches(registered []string, requested string) bool {
	for _, r := range registered {
		if r == requested {
			return true
		}
	}
	want, err := url.Parse(requested)
	if err != nil || strings.ToLower(want.Scheme) != "http" || !isLoopbackHost(want.Hostname()) {
		return false
	}
	for _, r := range registered {
		have, err := url.Parse(r)
		if err != nil {
			continue
		}
		if strings.ToLower(have.Scheme) == "http" && strings.EqualFold(have.Hostname(), want.Hostname()) &&
			pathOrSlash(have) == pathOrSlash(want) && have.RawQuery == want.RawQuery {
			return true
		}
	}
	return false
}

func pathOrSlash(u *url.URL) string {
	if u.EscapedPath() == "" {
		return "/"
	}
	return u.EscapedPath()
}

// optionalURL keeps an HTTPS URL (normalized), else nil.
func optionalURL(v *string) *string {
	if v == nil {
		return nil
	}
	u, err := url.Parse(*v)
	if err != nil || strings.ToLower(u.Scheme) != "https" || u.Host == "" {
		return nil
	}
	u.Scheme, u.Host = "https", strings.ToLower(u.Host)
	if u.Path == "" {
		u.Path = "/"
	}
	s := u.String()
	return &s
}

// ── Dynamic client registration (RFC 7591) ───────────────────────────

// registration is the RFC 7591 request body, after defaults.
type registration struct {
	RedirectURIs            []string
	ClientName              *string
	ClientURI, LogoURI      *string
	TokenEndpointAuthMethod string
	GrantTypes              []string
	ResponseTypes           []string
	Scope                   *string
	ApplicationType         *string
}

// parseRegistration checks the body the way groot's clientRegistrationSchema
// does; the error names the first bad field.
func parseRegistration(raw []byte) (registration, error) {
	reg := registration{TokenEndpointAuthMethod: "client_secret_basic",
		GrantTypes: []string{"authorization_code"}, ResponseTypes: []string{"code"}}
	bad := func(field, msg string) error { return oauthFail("invalid_client_metadata", field+": "+msg) }
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return reg, bad("body", "Invalid input: expected object")
	}
	str := func(field string) (*string, error) {
		v, ok := body[field]
		if !ok {
			return nil, nil
		}
		var s *string
		if err := json.Unmarshal(v, &s); err != nil || s == nil {
			return nil, bad(field, "Invalid input: expected string")
		}
		return s, nil
	}
	strs := func(field string, def []string) ([]string, error) {
		v, ok := body[field]
		if !ok {
			return def, nil
		}
		var out []string
		if err := json.Unmarshal(v, &out); err != nil || out == nil {
			return nil, bad(field, "Invalid input: expected array")
		}
		return out, nil
	}
	var err error
	if _, ok := body["redirect_uris"]; !ok {
		return reg, bad("redirect_uris", "Invalid input: expected array, received undefined")
	}
	if reg.RedirectURIs, err = strs("redirect_uris", nil); err != nil {
		return reg, err
	}
	if len(reg.RedirectURIs) == 0 {
		return reg, bad("redirect_uris", "redirect_uris is required")
	}
	if reg.ClientName, err = str("client_name"); err != nil {
		return reg, err
	}
	if reg.ClientName != nil {
		name := strings.TrimSpace(*reg.ClientName)
		if name == "" {
			return reg, bad("client_name", "Too small: expected string to have >=1 characters")
		}
		if len([]rune(name)) > 200 {
			return reg, bad("client_name", "Too big: expected string to have <=200 characters")
		}
		reg.ClientName = &name
	}
	if reg.ClientURI, err = str("client_uri"); err != nil {
		return reg, err
	}
	if reg.LogoURI, err = str("logo_uri"); err != nil {
		return reg, err
	}
	method, err := str("token_endpoint_auth_method")
	if err != nil {
		return reg, err
	}
	if method != nil {
		switch *method {
		case "none", "client_secret_basic", "client_secret_post":
			reg.TokenEndpointAuthMethod = *method
		default:
			return reg, bad("token_endpoint_auth_method", `Invalid option: expected one of "none"|"client_secret_basic"|"client_secret_post"`)
		}
	}
	if reg.GrantTypes, err = strs("grant_types", reg.GrantTypes); err != nil {
		return reg, err
	}
	if reg.ResponseTypes, err = strs("response_types", reg.ResponseTypes); err != nil {
		return reg, err
	}
	if reg.Scope, err = str("scope"); err != nil {
		return reg, err
	}
	if reg.ApplicationType, err = str("application_type"); err != nil {
		return reg, err
	}
	if reg.ApplicationType != nil && *reg.ApplicationType != "web" && *reg.ApplicationType != "native" {
		return reg, bad("application_type", `Invalid option: expected one of "web"|"native"`)
	}
	for _, f := range []string{"software_id", "software_version"} {
		if _, err := str(f); err != nil {
			return reg, err
		}
	}
	return reg, nil
}

// RegisterClient is RFC 7591 registration of the JSON body raw; the
// answer carries the client's secret when it is confidential.
func (s *Service) RegisterClient(ctx context.Context, raw []byte) (map[string]any, error) {
	reg, err := parseRegistration(raw)
	if err != nil {
		return nil, err
	}
	for _, uri := range reg.RedirectURIs {
		if p := redirectURIProblem(uri); p != "" {
			return nil, oauthFail("invalid_redirect_uri", p)
		}
	}
	for _, g := range reg.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			return nil, oauthFail("invalid_client_metadata", "grant_type "+g+" is not supported")
		}
	}
	for _, t := range reg.ResponseTypes {
		if t != "code" {
			return nil, oauthFail("invalid_client_metadata", "Only the code response type is supported")
		}
	}

	id := randomID()
	var secret string
	var secretHash any
	if reg.TokenEndpointAuthMethod != "none" {
		secret = randomToken(PrefixClientSecret)
		secretHash = HashToken(secret)
	}
	name := "Unnamed MCP client"
	if reg.ClientName != nil {
		name = *reg.ClientName
	}
	uris, _ := json.Marshal(reg.RedirectURIs)
	clientURI, logoURI := optionalURL(reg.ClientURI), optionalURL(reg.LogoURI)
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO oauth_clients
		(id, name, redirect_uris, token_endpoint_auth_method, secret_hash, client_uri, logo_uri, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, name, string(uris), reg.TokenEndpointAuthMethod,
		secretHash, clientURI, logoURI, now.UnixMilli(), now.UnixMilli()); err != nil {
		return nil, err
	}
	out := map[string]any{
		"client_id":                  id,
		"client_id_issued_at":        now.Unix(),
		"client_name":                name,
		"redirect_uris":              reg.RedirectURIs,
		"token_endpoint_auth_method": reg.TokenEndpointAuthMethod,
		"grant_types":                reg.GrantTypes,
		"response_types":             reg.ResponseTypes,
	}
	if secret != "" {
		out["client_secret"] = secret
		out["client_secret_expires_at"] = 0
	}
	if clientURI != nil {
		out["client_uri"] = *clientURI
	}
	if logoURI != nil {
		out["logo_uri"] = *logoURI
	}
	if reg.Scope != nil && *reg.Scope != "" {
		out["scope"] = *reg.Scope
	}
	if reg.ApplicationType != nil {
		out["application_type"] = *reg.ApplicationType
	}
	return out, nil
}

// ── Client ID Metadata Documents ─────────────────────────────────────

const (
	metadataDocumentMaxBytes = 64 * 1024
	metadataDocumentTimeout  = 5 * time.Second
)

var errRedirect = errors.New("redirects are not followed")

// isMetadataDocumentClientID: a client_id that is an HTTPS URL with a path.
func isMetadataDocumentClientID(id string) bool {
	u, err := url.Parse(id)
	return err == nil && strings.ToLower(u.Scheme) == "https" && u.Host != "" && u.Path != "" && u.Path != "/"
}

var dottedQuad = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}$`)

// isInternalHost: loopback, private and link-local hosts written as a
// name or a literal. Names that resolve inward are not caught (groot does
// no DNS either); the fetch refuses redirects, so a public host cannot
// bounce it inward.
func isInternalHost(hostname string) bool {
	host := strings.ToLower(hostname)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return true
	}
	if strings.Contains(host, ":") || strings.HasPrefix(host, "[") { // IPv6 literal
		return true
	}
	if dottedQuad.MatchString(host) {
		var a, b, c, d int
		_, _ = fmt.Sscanf(host, "%d.%d.%d.%d", &a, &b, &c, &d)
		return a == 0 || a == 10 || a == 127 || (a == 100 && b >= 64 && b <= 127) ||
			(a == 169 && b == 254) || (a == 172 && b >= 16 && b <= 31) || (a == 192 && b == 168)
	}
	return false
}

type metadataDocument struct {
	ClientID                *string  `json:"client_id"`
	ClientName              *string  `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	ClientURI               *string  `json:"client_uri"`
	LogoURI                 *string  `json:"logo_uri"`
	TokenEndpointAuthMethod *string  `json:"token_endpoint_auth_method"`
}

func (s *Service) fetchMetadataDocument(ctx context.Context, clientID string) (client, error) {
	u, _ := url.Parse(clientID)
	if isInternalHost(u.Hostname()) {
		return client{}, oauthFail("invalid_client", "The client metadata document is on an internal host")
	}
	raw, err := s.fetchCapped(ctx, clientID)
	if err != nil {
		slog.WarnContext(ctx, "Client metadata document fetch failed", "clientId", clientID, "err", err)
		return client{}, oauthFail("invalid_client", "The client metadata document could not be fetched")
	}
	invalid := oauthFail("invalid_client", "The client metadata document is not valid")
	var doc metadataDocument
	if json.Unmarshal(raw, &doc) != nil || doc.ClientID == nil || doc.ClientName == nil || len(doc.RedirectURIs) == 0 {
		return client{}, invalid
	}
	name := strings.TrimSpace(*doc.ClientName)
	if name == "" || len([]rune(name)) > 200 {
		return client{}, invalid
	}
	if *doc.ClientID != clientID {
		return client{}, oauthFail("invalid_client", "The client metadata document names another client_id")
	}
	if m := doc.TokenEndpointAuthMethod; m != nil && *m != "" && *m != "none" {
		return client{}, oauthFail("invalid_client", "token_endpoint_auth_method "+*m+" is not supported for metadata-document clients")
	}
	for _, uri := range doc.RedirectURIs {
		if p := redirectURIProblem(uri); p != "" {
			return client{}, oauthFail("invalid_client", p)
		}
	}
	return client{ID: clientID, Name: name, RedirectURIs: doc.RedirectURIs, AuthMethod: "none",
		ClientURI: optionalURL(doc.ClientURI), LogoURI: optionalURL(doc.LogoURI), Kind: "metadata-document"}, nil
}

func (s *Service) fetchCapped(ctx context.Context, target string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, metadataDocumentTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("answered %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, metadataDocumentMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > metadataDocumentMaxBytes {
		return nil, errors.New("document is larger than 64 KB")
	}
	return bytes.TrimSpace(raw), nil
}

// resolveClient returns the client a client_id names; invalid_client
// when there is none.
func (s *Service) resolveClient(ctx context.Context, clientID string) (client, error) {
	if isMetadataDocumentClientID(clientID) {
		if s.opt.DisableClientIDMetadataDocuments {
			return client{}, oauthFail("invalid_client", "Client ID metadata documents are not accepted")
		}
		return s.fetchMetadataDocument(ctx, clientID)
	}
	c, err := s.registeredClient(ctx, clientID)
	if errors.Is(err, sql.ErrNoRows) {
		return client{}, oauthFail401("invalid_client", "Unknown client_id")
	}
	return c, err
}

func (s *Service) registeredClient(ctx context.Context, id string) (client, error) {
	c := client{Kind: "registered"}
	var uris string
	var secret, curi, luri sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT id, name, redirect_uris, token_endpoint_auth_method, secret_hash, client_uri, logo_uri
		FROM oauth_clients WHERE id = ?`, id).Scan(&c.ID, &c.Name, &uris, &c.AuthMethod, &secret, &curi, &luri)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return c, err
	}
	c.SecretHash, c.ClientURI, c.LogoURI = strPtr(secret), strPtr(curi), strPtr(luri)
	return c, nil
}

func strPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	return &n.String
}

// authenticateClient is the token endpoint's client authentication: the
// client_id (from the form or HTTP Basic) and, for a confidential
// client, its secret.
func (s *Service) authenticateClient(ctx context.Context, form map[string]string, authorization string) (string, error) {
	clientID := form["client_id"]
	secret := form["client_secret"]
	via := "none"
	if secret != "" {
		via = "client_secret_post"
	}
	if len(authorization) >= 6 && strings.EqualFold(authorization[:6], "basic ") {
		malformed := oauthFail401("invalid_client", "Malformed Basic credentials")
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(authorization[6:]))
		if err != nil {
			return "", malformed
		}
		id, sec, ok := strings.Cut(string(decoded), ":")
		if !ok {
			return "", malformed
		}
		if clientID, err = url.PathUnescape(id); err != nil {
			return "", malformed
		}
		if secret, err = url.PathUnescape(sec); err != nil {
			return "", malformed
		}
		via = "client_secret_basic"
	}
	if clientID == "" {
		return "", oauthFail401("invalid_client", "client_id is required")
	}
	// A metadata-document client is public: nothing to check beyond its id,
	// which the code or refresh token it presents is bound to.
	if isMetadataDocumentClientID(clientID) {
		return clientID, nil
	}
	c, err := s.registeredClient(ctx, clientID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", oauthFail401("invalid_client", "Unknown client_id")
	}
	if err != nil {
		return "", err
	}
	if c.AuthMethod == "none" {
		return clientID, nil
	}
	failed := oauthFail401("invalid_client", "Client authentication failed")
	if secret == "" || c.SecretHash == nil ||
		subtle.ConstantTimeCompare([]byte(HashToken(secret)), []byte(*c.SecretHash)) != 1 || via == "none" {
		return "", failed
	}
	return clientID, nil
}
