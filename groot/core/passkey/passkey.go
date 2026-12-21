// Package passkey is groot's passkey (WebAuthn) sign-in
// (packages/core/src/passkey) in Go, with the WebAuthn checks written on
// the standard library:
//
//	POST   {prefix}/passkey/register/options  (session) creation options; stores the challenge
//	POST   {prefix}/passkey/register/verify   (session) {response, credentialName?} → the passkey
//	POST   {prefix}/passkey/login/options     {email?} request options (rate limited)
//	POST   {prefix}/passkey/login/verify      {response} → {token, user} + cookie (rate limited)
//	GET    {prefix}/passkey/list              (session) the user's passkeys, newest first
//	PATCH  {prefix}/passkey/{id}              (session) {credentialName} → the passkey
//	DELETE {prefix}/passkey/{id}              (session) 204; never the user's last passkey
//
// Challenges live in the kv table under "passkey:challenge:" for five
// minutes and are taken once (kv.Take), so two verifications of one
// challenge cannot both pass. A challenge issued for sign-in never
// verifies a registration, and a registration challenge verifies only for
// the user it was issued to. Passkey sign-in starts the session through
// auth.Service.StartSession, so it answers exactly as password login does.
//
// Registration accepts "none" and "packed" attestation (the options ask
// for "none", which browsers honour) and keys in ES256/384/512, EdDSA
// (Ed25519), RS256/384/512 and PS256/384/512. User presence and user
// verification are required, and a signature counter that does not
// advance is refused (synced passkeys report 0 throughout and pass).
package passkey

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/kv"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/ratelimit"
)

// ChallengeTTL is how long an issued challenge can be verified.
const ChallengeTTL = 5 * time.Minute

// Kind says which authenticator holds a passkey; the client picks the icon.
type Kind string

const (
	KindSecurityKey Kind = "security-key"
	KindSynced      Kind = "synced"
	KindDevice      Kind = "device"
)

// Summary is a passkey as the API returns it (groot's PasskeySummary): no
// key material, no credential id, dates as ISO strings.
type Summary struct {
	ID             int64   `json:"id"`
	CredentialName *string `json:"credentialName"`
	Kind           Kind    `json:"kind"`
	Label          string  `json:"label"`
	BackedUp       bool    `json:"backedUp"`
	CanDelete      bool    `json:"canDelete"`
	LastUsedAt     *string `json:"lastUsedAt"`
	CreatedAt      string  `json:"createdAt"`
}

// Options configures the service.
type Options struct {
	RPName string // relying party name shown by the browser (config.Passkey.RPName)
	RPID   string // the bare domain passkeys are bound to (config.Passkey.RPID)
	Origin string // the full origin the browser shows (config.Passkey.Origin)
}

// OptionsFrom reads Options from cfg.Passkey.
func OptionsFrom(cfg *config.Config) Options {
	return Options{RPName: cfg.Passkey.RPName, RPID: cfg.Passkey.RPID, Origin: cfg.Passkey.Origin}
}

// Service owns passkeys.
type Service struct {
	db         *sql.DB
	auth       *auth.Service
	challenges *kv.Store
	limits     *ratelimit.Set
	rp         relyingParty
	now        func() time.Time
}

// New returns the passkey service. limits may be nil (no rate limiting);
// now may be nil (time.Now).
func New(db *sql.DB, authSvc *auth.Service, opts Options, limits *ratelimit.Set, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{
		db: db, auth: authSvc, limits: limits, now: now,
		challenges: kv.New(db, now).Namespace("passkey:challenge"),
		rp:         relyingParty{name: opts.RPName, id: opts.RPID, origin: opts.Origin},
	}
}

// challengeIssue is what a challenge was issued for: {"purpose":
// "authenticate"} or {"purpose": "register", "userId": n}.
type challengeIssue struct {
	Purpose string `json:"purpose"`
	UserID  int64  `json:"userId,omitempty"`
}

func (s *Service) storeChallenge(ctx context.Context, challenge string, issue challengeIssue) error {
	return s.challenges.Set(ctx, challenge, issue, ChallengeTTL)
}

// consumeChallenge takes the challenge (whatever it was issued for) and
// reports whether it was issued for want.
func (s *Service) consumeChallenge(ctx context.Context, challenge string, want challengeIssue) (bool, error) {
	var got challengeIssue
	ok, err := s.challenges.Take(ctx, challenge, &got)
	if err != nil || !ok {
		var syntax *json.SyntaxError
		var typ *json.UnmarshalTypeError
		if errors.As(err, &syntax) || errors.As(err, &typ) {
			return false, nil
		}
		return false, err
	}
	if got.Purpose == "register" && want.Purpose == "register" {
		return got.UserID == want.UserID, nil
	}
	return got.Purpose == want.Purpose, nil
}

var errChallenge = api.BadRequest("Challenge not found or expired")

// takeChallenge reads the response's challenge and consumes it.
func (s *Service) takeChallenge(ctx context.Context, response json.RawMessage, want challengeIssue) (string, error) {
	challenge, err := challengeOf(response)
	if err != nil {
		return "", api.BadRequest(err.Error())
	}
	ok, err := s.consumeChallenge(ctx, challenge, want)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errChallenge
	}
	return challenge, nil
}

type row struct {
	id             int64
	userID         int64
	credentialID   string
	publicKey      []byte
	counter        int64
	deviceType     sql.NullString
	backedUp       bool
	transports     []string
	credentialName sql.NullString
	lastUsedAt     sql.NullInt64
	createdAt      int64
}

const rowColumns = `id, user_id, credential_id, public_key, counter, device_type, backed_up, transports, credential_name, last_used_at, created_at`

func scanRow(sc interface{ Scan(...any) error }) (row, error) {
	var r row
	var transports string
	err := sc.Scan(&r.id, &r.userID, &r.credentialID, &r.publicKey, &r.counter, &r.deviceType, &r.backedUp,
		&transports, &r.credentialName, &r.lastUsedAt, &r.createdAt)
	if err != nil {
		return r, err
	}
	if json.Unmarshal([]byte(transports), &r.transports) != nil || r.transports == nil {
		r.transports = []string{}
	}
	return r, nil
}

// isoTime formats Unix ms as JavaScript's Date.toISOString does.
func isoTime(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}

// describe says how to present a passkey: roaming transports mean a
// hardware key; otherwise a multiDevice credential syncs through the
// platform's password manager and a singleDevice one stays where it was
// made.
func describe(deviceType string, transports []string) (Kind, string) {
	names := map[string]string{"usb": "USB", "nfc": "NFC", "ble": "Bluetooth"}
	var roaming []string
	internal := false
	for _, t := range transports {
		if n, ok := names[t]; ok {
			roaming = append(roaming, n)
		}
		internal = internal || t == "internal"
	}
	if len(roaming) > 0 && !internal {
		return KindSecurityKey, "Security key (" + strings.Join(roaming, ", ") + ")"
	}
	if deviceType == "multiDevice" {
		return KindSynced, "Synced passkey"
	}
	return KindDevice, "Device-bound passkey"
}

func (r row) summary(total int) Summary {
	kind, label := describe(r.deviceType.String, r.transports)
	s := Summary{ID: r.id, Kind: kind, Label: label, BackedUp: r.backedUp, CanDelete: total > 1, CreatedAt: isoTime(r.createdAt)}
	if r.credentialName.Valid {
		s.CredentialName = &r.credentialName.String
	}
	if r.lastUsedAt.Valid {
		t := isoTime(r.lastUsedAt.Int64)
		s.LastUsedAt = &t
	}
	return s
}

// deviceName names a new passkey when the caller gave no name.
func deviceName(attachment string, transports []string) string {
	has := func(t string) bool {
		for _, x := range transports {
			if x == t {
				return true
			}
		}
		return false
	}
	switch {
	case attachment == "platform":
		return "This device"
	case has("usb"):
		return "Security key (USB)"
	case has("nfc"):
		return "Security key (NFC)"
	case has("ble"):
		return "Security key (Bluetooth)"
	}
	return "Security key"
}

func (s *Service) passkeysFor(ctx context.Context, userID int64) ([]row, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+rowColumns+` FROM passkeys WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []row{}
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) count(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM passkeys WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// RegistrationOptions issues creation options for u and stores their
// challenge. The user's passkeys are excluded so an authenticator that
// already holds one says so.
func (s *Service) RegistrationOptions(ctx context.Context, u auth.User) (CreationOptions, error) {
	existing, err := s.passkeysFor(ctx, u.ID)
	if err != nil {
		return CreationOptions{}, err
	}
	exclude := []CredentialDescriptor{}
	for _, p := range existing {
		exclude = append(exclude, CredentialDescriptor{ID: p.credentialID, Type: "public-key", Transports: p.transports})
	}
	o := s.rp.creationOptions(u.Email, exclude)
	if err := s.storeChallenge(ctx, o.Challenge, challengeIssue{Purpose: "register", UserID: u.ID}); err != nil {
		return CreationOptions{}, err
	}
	return o, nil
}

// VerifyRegistration verifies a registration response against a
// challenge issued to userID and saves the passkey.
func (s *Service) VerifyRegistration(ctx context.Context, userID int64, response json.RawMessage, credentialName string) (Summary, error) {
	challenge, err := s.takeChallenge(ctx, response, challengeIssue{Purpose: "register", UserID: userID})
	if err != nil {
		return Summary{}, err
	}
	failed := func(err error) error {
		// Malformed attestation data is a client error, not a server fault.
		return api.BadRequest("Passkey registration verification failed: " + err.Error())
	}
	cred, err := parseCredential(response)
	if err != nil {
		return Summary{}, failed(err)
	}
	reg, err := s.rp.verifyRegistration(cred, challenge)
	if err != nil {
		return Summary{}, failed(err)
	}
	name := credentialName
	if name == "" {
		name = deviceName(cred.AuthenticatorAttachment, reg.transports)
	}
	transports, _ := json.Marshal(reg.transports)
	now := s.now().UnixMilli()
	// One insert, no read first: a second registration of the credential,
	// even one racing this, finds the unique index and gets the worded 409.
	r, err := scanRow(s.db.QueryRowContext(ctx, `INSERT INTO passkeys
		(user_id, credential_id, public_key, counter, device_type, backed_up, transports, credential_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (credential_id) DO NOTHING RETURNING `+rowColumns,
		userID, reg.credentialID, reg.publicKey, reg.counter, reg.deviceType, reg.backedUp, string(transports), name, now, now))
	if errors.Is(err, sql.ErrNoRows) {
		return Summary{}, api.Conflict("This passkey is already registered")
	}
	if err != nil {
		return Summary{}, err
	}
	slog.InfoContext(ctx, "Passkey registered", "userId", userID, "passkeyId", r.id, "credentialName", name)
	n, err := s.count(ctx, userID)
	if err != nil {
		return Summary{}, err
	}
	return r.summary(n), nil
}

// AuthenticationOptions issues sign-in options and stores their challenge.
func (s *Service) AuthenticationOptions(ctx context.Context) (RequestOptions, error) {
	o := s.rp.requestOptions()
	return o, s.storeChallenge(ctx, o.Challenge, challengeIssue{Purpose: "authenticate"})
}

// Authenticate verifies a sign-in assertion against a challenge this
// server issued and returns its account: a plain 400 or 401 otherwise
// (never SESSION_INVALID). It records the new counter and lastUsedAt.
func (s *Service) Authenticate(ctx context.Context, response json.RawMessage) (auth.User, error) {
	challenge, err := s.takeChallenge(ctx, response, challengeIssue{Purpose: "authenticate"})
	if err != nil {
		return auth.User{}, err
	}
	var idOnly struct {
		ID any `json:"id"`
	}
	_ = json.Unmarshal(response, &idOnly)
	id, _ := idOnly.ID.(string)
	p, err := scanRow(s.db.QueryRowContext(ctx, `SELECT `+rowColumns+` FROM passkeys WHERE credential_id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, api.Unauthorized("Passkey not found")
	}
	if err != nil {
		return auth.User{}, err
	}
	cred, err := parseCredential(response)
	if err == nil {
		var counter uint32
		var verified bool
		counter, verified, err = s.rp.verifyAuthentication(cred, challenge, p.publicKey, p.counter)
		if err == nil && !verified {
			return auth.User{}, api.Unauthorized("Passkey authentication verification failed")
		}
		if err == nil {
			p.counter = int64(counter)
		}
	}
	if err != nil {
		return auth.User{}, api.Unauthorized("Passkey authentication verification failed: " + err.Error())
	}
	u, err := s.auth.UserByID(ctx, p.userID)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return auth.User{}, api.Unauthorized("User not found")
		}
		return auth.User{}, err
	}
	now := s.now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `UPDATE passkeys SET counter = ?, last_used_at = ?, updated_at = ? WHERE id = ?`,
		p.counter, now, now, p.id); err != nil {
		return auth.User{}, err
	}
	slog.InfoContext(ctx, "User authenticated with passkey", "userId", u.ID, "passkeyId", p.id)
	return u, nil
}

// List returns userID's passkeys, newest first.
func (s *Service) List(ctx context.Context, userID int64) ([]Summary, error) {
	rows, err := s.passkeysFor(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.summary(len(rows)))
	}
	return out, nil
}

// Delete removes one of userID's passkeys: 404 when it is not theirs, 400
// when it is their last.
func (s *Service) Delete(ctx context.Context, userID, passkeyID int64) error {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM passkeys WHERE id = ? AND user_id = ?`, passkeyID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return api.NotFound("Passkey not found")
	}
	if err != nil {
		return err
	}
	// One compare-and-set DELETE: the row goes only while another passkey
	// of the same user exists, so two concurrent deletes never remove the last.
	res, err := s.db.ExecContext(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ?
		AND EXISTS (SELECT 1 FROM passkeys WHERE user_id = ? AND id != ?)`, passkeyID, userID, userID, passkeyID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return api.BadRequest("Cannot delete the last passkey. Please add another passkey first.")
	}
	slog.InfoContext(ctx, "Passkey deleted", "userId", userID, "passkeyId", passkeyID)
	return nil
}

// Rename sets the name of one of userID's passkeys (404 when it is not theirs).
func (s *Service) Rename(ctx context.Context, userID, passkeyID int64, name string) (Summary, error) {
	r, err := scanRow(s.db.QueryRowContext(ctx, `UPDATE passkeys SET credential_name = ?, updated_at = ?
		WHERE id = ? AND user_id = ? RETURNING `+rowColumns, name, s.now().UnixMilli(), passkeyID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Summary{}, api.NotFound("Passkey not found")
	}
	if err != nil {
		return Summary{}, err
	}
	n, err := s.count(ctx, userID)
	if err != nil {
		return Summary{}, err
	}
	return r.summary(n), nil
}

// Request bodies.

func jsLen(s string) int { return len(utf16.Encode([]rune(s))) }

// RegisterVerifyInput is POST /passkey/register/verify's body.
type RegisterVerifyInput struct {
	Response       json.RawMessage `json:"response"`
	CredentialName *string         `json:"credentialName"`
}

// Validate applies groot's verifyRegistrationSchema.
func (in *RegisterVerifyInput) Validate() error {
	if in.CredentialName == nil {
		return nil
	}
	*in.CredentialName = strings.TrimSpace(*in.CredentialName)
	switch n := jsLen(*in.CredentialName); {
	case n < 1:
		return api.Invalid("credentialName", "Too small: expected string to have >=1 characters")
	case n > 100:
		return api.Invalid("credentialName", "Too big: expected string to have <=100 characters")
	}
	return nil
}

// LoginOptionsInput is POST /passkey/login/options' body. Email is
// accepted and ignored: listing one account's credentials would tell an
// unauthenticated caller whether that email uses passkeys.
type LoginOptionsInput struct {
	Email *string `json:"email"`
}

// Validate applies groot's generateAuthenticationOptionsSchema.
func (in *LoginOptionsInput) Validate() error {
	if in.Email == nil {
		return nil
	}
	e := strings.ToLower(strings.TrimSpace(*in.Email))
	if a, err := mail.ParseAddress(e); err != nil || a.Address != e || !strings.Contains(e[strings.IndexByte(e, '@'):], ".") {
		return api.Invalid("email", "Invalid email address")
	}
	in.Email = &e
	return nil
}

// LoginVerifyInput is POST /passkey/login/verify's body.
type LoginVerifyInput struct {
	Response json.RawMessage `json:"response"`
}

// RenameInput is PATCH /passkey/{id}'s body.
type RenameInput struct {
	CredentialName *string `json:"credentialName"`
}

// Validate applies groot's updatePasskeyNameSchema.
func (in *RenameInput) Validate() error {
	if in.CredentialName == nil {
		return api.Invalid("credentialName", "Invalid input: expected string, received undefined")
	}
	*in.CredentialName = strings.TrimSpace(*in.CredentialName)
	switch n := jsLen(*in.CredentialName); {
	case n < 1:
		return api.Invalid("credentialName", "Passkey name must not be empty")
	case n > 100:
		return api.Invalid("credentialName", "Passkey name must be at most 100 characters")
	}
	return nil
}

var digits = regexp.MustCompile(`^\d+$`)

// parseID is groot's parseId.
func parseID(v string) (int64, error) {
	if v == "" {
		return 0, api.BadRequest("Missing id parameter")
	}
	if !digits.MatchString(v) {
		return 0, api.BadRequest("Invalid id format")
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id < 1 {
		return 0, api.BadRequest("Invalid id format")
	}
	return id, nil
}

// Register adds the /passkey routes to rt (rt's prefix is usually /api/v1).
func (s *Service) Register(rt *api.Router) {
	g := rt.Group("/passkey")
	var authLimit []api.Middleware
	if s.limits != nil {
		authLimit = []api.Middleware{s.limits.Auth.Middleware()}
	}
	session := s.auth.RequireSession

	g.Post("/register/options", func(w http.ResponseWriter, r *http.Request) error {
		o, err := s.RegistrationOptions(r.Context(), auth.MustUser(r))
		if err != nil {
			return err
		}
		return api.Send(w, o)
	}, session)

	g.Post("/register/verify", func(w http.ResponseWriter, r *http.Request) error {
		var in RegisterVerifyInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		name := ""
		if in.CredentialName != nil {
			name = *in.CredentialName
		}
		p, err := s.VerifyRegistration(r.Context(), auth.MustUser(r).ID, in.Response, name)
		if err != nil {
			return err
		}
		return api.Send(w, p)
	}, session)

	g.Post("/login/options", func(w http.ResponseWriter, r *http.Request) error {
		var in LoginOptionsInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		o, err := s.AuthenticationOptions(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, o)
	}, authLimit...)

	g.Post("/login/verify", func(w http.ResponseWriter, r *http.Request) error {
		var in LoginVerifyInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		u, err := s.Authenticate(r.Context(), in.Response)
		if err != nil {
			return err
		}
		res, err := s.auth.StartSession(r.Context(), w, u)
		if err != nil {
			return err
		}
		return api.Send(w, res)
	}, authLimit...)

	g.Get("/list", func(w http.ResponseWriter, r *http.Request) error {
		list, err := s.List(r.Context(), auth.MustUser(r).ID)
		if err != nil {
			return err
		}
		return api.Send(w, list)
	}, session)

	g.Delete("/{id}", func(w http.ResponseWriter, r *http.Request) error {
		id, err := parseID(r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := s.Delete(r.Context(), auth.MustUser(r).ID, id); err != nil {
			return err
		}
		return api.NoContent(w)
	}, session)

	g.Patch("/{id}", func(w http.ResponseWriter, r *http.Request) error {
		var in RenameInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		id, err := parseID(r.PathValue("id"))
		if err != nil {
			return err
		}
		p, err := s.Rename(r.Context(), auth.MustUser(r).ID, id, *in.CredentialName)
		if err != nil {
			return err
		}
		return api.Send(w, p)
	}, session)
}
