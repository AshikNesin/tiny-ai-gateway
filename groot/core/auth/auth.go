// Package auth is groot's accounts and sessions (packages/core/src/auth
// and session) in Go:
//
//	POST {prefix}/auth/login   {email, password} → {token, user}   (rate limited)
//	GET  {prefix}/auth/setup   {needsSetup}
//	POST {prefix}/auth/setup   {email, password, name?} first account, an admin → 201 {token, user}
//	POST {prefix}/auth/logout  ends every session of the account
//	GET  {prefix}/auth/me      the signed-in user
//	POST {prefix}/auth/users   (X-Admin-Auth-Key) create an account
//	GET  {prefix}/auth/users   (X-Admin-Auth-Key) list accounts
//
// The session token is an HS256 JWT ({userId, email, tokenVersion}) in
// the httpOnly "token" cookie for browsers, and in the sign-in response
// for clients that send Authorization: Bearer. Logout bumps the account's
// token_version, so every token minted before it stops working.
package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/ratelimit"
)

// CookieName is the session cookie.
const CookieName = "token"

// User is an account as the API returns it (GET /auth/me).
type User struct {
	ID        int64    `json:"id"`
	Email     string   `json:"email"`
	Name      *string  `json:"name"`
	IsAdmin   bool     `json:"isAdmin"`
	CreatedAt api.Time `json:"createdAt"`
}

// SessionUser is the signed-in user as every sign-in route returns it.
type SessionUser struct {
	ID      int64   `json:"id"`
	Email   string  `json:"email"`
	Name    *string `json:"name"`
	IsAdmin bool    `json:"isAdmin"`
}

// Session returns u's SessionUser.
func (u User) Session() SessionUser {
	return SessionUser{ID: u.ID, Email: u.Email, Name: u.Name, IsAdmin: u.IsAdmin}
}

// SignInResponse is the body of every sign-in route.
type SignInResponse struct {
	Token string      `json:"token"`
	User  SessionUser `json:"user"`
}

// Service owns accounts and sessions.
type Service struct {
	db     *sql.DB
	env    config.Env
	cfg    *config.Config
	limits *ratelimit.Set
	now    func() time.Time
}

// New returns the auth service. limits may be nil (no rate limiting);
// now may be nil (time.Now).
func New(db *sql.DB, env config.Env, cfg *config.Config, limits *ratelimit.Set, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, env: env, cfg: cfg, limits: limits, now: now}
}

// CreateUserInput is POST /auth/setup's and /auth/users' body.
type CreateUserInput struct {
	Email    string  `json:"email"`
	Password string  `json:"password"`
	Name     *string `json:"name,omitempty"`
}

// Validate applies groot's createUserSchema.
func (in *CreateUserInput) Validate() error {
	f := api.Fields{}
	in.Email = strings.TrimSpace(in.Email)
	if !validEmail(in.Email) {
		f.Add("email", "Invalid email address")
	}
	if len(in.Password) < 6 {
		f.Add("password", "Password must be at least 6 characters")
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		f.Add("name", "Name is required")
	}
	return f.Err()
}

// LoginInput is POST /auth/login's body. The password only has to be
// present: the length rule is for new passwords.
type LoginInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// Validate applies groot's loginSchema.
func (in *LoginInput) Validate() error {
	f := api.Fields{}
	in.Email = strings.TrimSpace(in.Email)
	if !validEmail(in.Email) {
		f.Add("email", "Invalid email address")
	}
	if in.Password == "" {
		f.Add("password", "Enter your password")
	}
	return f.Err()
}

func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s[strings.IndexByte(s, '@'):], ".")
}

const userColumns = `id, email, name, is_admin, created_at`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var name sql.NullString
	var created int64
	err := row.Scan(&u.ID, &u.Email, &name, &u.IsAdmin, &created)
	u.CreatedAt = api.MillisTime(created)
	if name.Valid {
		u.Name = &name.String
	}
	return u, err
}

// CreateUser adds an account (409 when the email is taken).
func (s *Service) CreateUser(ctx context.Context, in CreateUserInput, isAdmin bool) (User, error) {
	return s.createUser(ctx, s.db, in, isAdmin)
}

type execer interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

func (s *Service) createUser(ctx context.Context, db execer, in CreateUserInput, isAdmin bool) (User, error) {
	hash, err := HashPassword(in.Password, s.cfg.Auth.PasswordIterations)
	if err != nil {
		return User{}, err
	}
	now := s.now().UnixMilli()
	u, err := scanUser(db.QueryRowContext(ctx, `INSERT INTO users (email, password, name, is_admin, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) RETURNING `+userColumns, strings.ToLower(in.Email), hash, in.Name, isAdmin, now, now))
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return User{}, api.Conflict("User with this email already exists")
	}
	return u, err
}

// Authenticate checks an email and password (401 when either is wrong).
func (s *Service) Authenticate(ctx context.Context, email, password string) (User, error) {
	var hash string
	var u User
	var created int64
	var name sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT `+userColumns+`, password FROM users WHERE email = ?`, strings.ToLower(email)).
		Scan(&u.ID, &u.Email, &name, &u.IsAdmin, &created, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		// Spend the same time as a real check, so response times do not
		// reveal which emails have accounts.
		VerifyPassword(password, dummyHash)
		return User{}, api.Unauthorized("Invalid email or password")
	}
	if err != nil {
		return User{}, err
	}
	if !VerifyPassword(password, hash) {
		return User{}, api.Unauthorized("Invalid email or password")
	}
	if name.Valid {
		u.Name = &name.String
	}
	u.CreatedAt = api.MillisTime(created)
	return u, nil
}

var dummyHash = "pbkdf2-sha256$100000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// HasAnyUser reports whether any account exists.
func (s *Service) HasAnyUser(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&n)
	return n == 1, err
}

// SetupFirstUser creates the first account, an admin; 403 once any
// account exists. Two racing first-run requests cannot both succeed.
func (s *Service) SetupFirstUser(ctx context.Context, in CreateUserInput) (User, error) {
	closed := api.Forbidden("Setup is already complete. Sign in instead.")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return User{}, err
	}
	if n > 0 {
		return User{}, closed
	}
	u, err := s.createUser(ctx, tx, in, true)
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		if strings.Contains(err.Error(), "locked") || strings.Contains(err.Error(), "busy") {
			return User{}, closed
		}
		return User{}, err
	}
	return u, nil
}

// UserByID returns an account (404 when there is none).
func (s *Service) UserByID(ctx context.Context, id int64) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, api.NotFound(fmt.Sprintf("User with identifier '%d' not found", id))
	}
	return u, err
}

// ListUsers returns every account, oldest first.
func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// StartSession signs u in: mints its token for the account's current
// token generation, sets the cookie, and returns the sign-in body.
func (s *Service) StartSession(ctx context.Context, w http.ResponseWriter, u User) (SignInResponse, error) {
	var version int64
	if err := s.db.QueryRowContext(ctx, `SELECT token_version FROM users WHERE id = ?`, u.ID).Scan(&version); err != nil {
		return SignInResponse{}, err
	}
	now := s.now()
	token, err := SignToken(Claims{UserID: u.ID, Email: u.Email, TokenVersion: version,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(s.cfg.Auth.SessionTTL).Unix()}, s.env.JWTSecret)
	if err != nil {
		return SignInResponse{}, err
	}
	http.SetCookie(w, s.cookie(token, int(s.cfg.Auth.SessionTTL.Seconds())))
	return SignInResponse{Token: token, User: u.Session()}, nil
}

// EndSession clears the cookie and ends every session of the signed-in
// account (if any) by bumping its token_version.
func (s *Service) EndSession(ctx context.Context, w http.ResponseWriter) error {
	http.SetCookie(w, s.cookie("", -1))
	u, ok := UserFrom(ctx)
	if !ok {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET token_version = token_version + 1, updated_at = ? WHERE id = ?`, s.now().UnixMilli(), u.ID)
	return err
}

func (s *Service) cookie(value string, maxAge int) *http.Cookie {
	same := http.SameSiteLaxMode
	if s.env.IsProduction() {
		same = http.SameSiteStrictMode
	}
	return &http.Cookie{Name: CookieName, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.env.IsProduction(), SameSite: same}
}

type ctxKey struct{}

// WithUser returns ctx carrying u (for tests and other sign-in paths).
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, ctxKey{}, u)
}

// UserFrom returns the signed-in user RequireSession put on ctx.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(ctxKey{}).(User)
	return u, ok
}

// MustUser returns the signed-in user; only call it behind RequireSession.
func MustUser(r *http.Request) User {
	u, ok := UserFrom(r.Context())
	if !ok {
		panic("auth.MustUser outside RequireSession")
	}
	return u
}

// SessionInvalid is the guard's 401: the client signs out on its code.
func SessionInvalid(msg string) *api.Error {
	return api.NewError(http.StatusUnauthorized, api.CodeSessionInvalid, msg)
}

// ReadToken returns the session token: the cookie, else a Bearer header.
func ReadToken(r *http.Request) string {
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// Authenticate a request's session token, returning its account.
func (s *Service) SessionUser(r *http.Request) (User, error) {
	token := ReadToken(r)
	if token == "" {
		return User{}, SessionInvalid("No token provided")
	}
	claims, err := VerifyToken(token, s.env.JWTSecret, s.now())
	if err != nil {
		return User{}, SessionInvalid("Invalid or expired token")
	}
	var version int64
	u, err := scanUserVersion(s.db.QueryRowContext(r.Context(), `SELECT `+userColumns+`, token_version FROM users WHERE id = ?`, claims.UserID), &version)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, SessionInvalid("Account no longer exists")
	}
	if err != nil {
		return User{}, err
	}
	if version != claims.TokenVersion {
		return User{}, SessionInvalid("Session ended: sign in again")
	}
	return u, nil
}

func scanUserVersion(row *sql.Row, version *int64) (User, error) {
	var u User
	var name sql.NullString
	var created int64
	err := row.Scan(&u.ID, &u.Email, &name, &u.IsAdmin, &created, version)
	u.CreatedAt = api.MillisTime(created)
	if name.Valid {
		u.Name = &name.String
	}
	return u, err
}

// RequireSession requires a valid session and puts its user on the
// request context (UserFrom, MustUser).
func (s *Service) RequireSession(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		u, err := s.SessionUser(r)
		if err != nil {
			return err
		}
		return next(w, r.WithContext(WithUser(r.Context(), u)))
	}
}

// RequireAdmin requires a signed-in admin; use after RequireSession.
func RequireAdmin(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		u, ok := UserFrom(r.Context())
		if !ok {
			return SessionInvalid("No token provided")
		}
		if !u.IsAdmin {
			return api.Forbidden("Admin access required")
		}
		return next(w, r)
	}
}

// AdminKey requires the X-Admin-Auth-Key header to equal ADMIN_AUTH_KEY.
func (s *Service) AdminKey(next api.HandlerFunc) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		got := r.Header.Get("X-Admin-Auth-Key")
		if got == "" {
			return api.Unauthorized("Admin authentication required")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.env.AdminAuthKey)) != 1 {
			return api.Forbidden("Invalid admin auth key")
		}
		return next(w, r)
	}
}

func (s *Service) limit(l func(*ratelimit.Set) *ratelimit.Limiter) []api.Middleware {
	if s.limits == nil {
		return nil
	}
	return []api.Middleware{l(s.limits).Middleware()}
}

// Register adds the /auth routes to rt (rt's prefix is usually /api/v1).
func (s *Service) Register(rt *api.Router) {
	g := rt.Group("/auth")
	authLimit := s.limit(func(l *ratelimit.Set) *ratelimit.Limiter { return l.Auth })
	adminLimit := s.limit(func(l *ratelimit.Set) *ratelimit.Limiter { return l.Admin })

	g.Post("/login", func(w http.ResponseWriter, r *http.Request) error {
		var in LoginInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		u, err := s.Authenticate(r.Context(), in.Email, in.Password)
		if err != nil {
			return err
		}
		res, err := s.StartSession(r.Context(), w, u)
		if err != nil {
			return err
		}
		return api.Send(w, res)
	}, authLimit...)

	g.Get("/setup", func(w http.ResponseWriter, r *http.Request) error {
		any, err := s.HasAnyUser(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, map[string]bool{"needsSetup": !any})
	})

	g.Post("/setup", func(w http.ResponseWriter, r *http.Request) error {
		var in CreateUserInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		u, err := s.SetupFirstUser(r.Context(), in)
		if err != nil {
			return err
		}
		res, err := s.StartSession(r.Context(), w, u)
		if err != nil {
			return err
		}
		return api.Created(w, res)
	}, authLimit...)

	g.Post("/logout", func(w http.ResponseWriter, r *http.Request) error {
		if err := s.EndSession(r.Context(), w); err != nil {
			return err
		}
		return api.Send(w, map[string]string{"status": "logged out"})
	}, s.RequireSession)

	g.Get("/me", func(w http.ResponseWriter, r *http.Request) error {
		return api.Send(w, MustUser(r))
	}, s.RequireSession)

	admin := append(adminLimit, s.AdminKey)
	g.Post("/users", func(w http.ResponseWriter, r *http.Request) error {
		var in CreateUserInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		u, err := s.CreateUser(r.Context(), in, false)
		if err != nil {
			return err
		}
		return api.Created(w, u)
	}, admin...)
	g.Get("/users", func(w http.ResponseWriter, r *http.Request) error {
		users, err := s.ListUsers(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, users)
	}, admin...)
}
