package mcp

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
)

// touchInterval: last_used_at is refreshed at most this often, so a busy
// key or grant is not one write per call.
const touchInterval = time.Minute

// displayLength is how much of a key is kept for display: the prefix and
// four more characters.
var displayLength = len(PrefixAPIKey) + 4

// APIKey is a key as its owner sees it: never the key, only its prefix.
type APIKey struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Prefix     string  `json:"prefix"`
	LastUsedAt *string `json:"lastUsedAt"`
	ExpiresAt  *string `json:"expiresAt"` // null: never expires
	CreatedAt  string  `json:"createdAt"`
}

// CreatedAPIKey is POST /mcp/keys' answer: the secret is shown this once.
type CreatedAPIKey struct {
	APIKey APIKey `json:"apiKey"`
	Secret string `json:"secret"`
}

const apiKeyColumns = `id, name, prefix, last_used_at, expires_at, created_at`

func scanAPIKey(row interface{ Scan(...any) error }) (APIKey, error) {
	var k APIKey
	var used, expires sql.NullInt64
	var created int64
	if err := row.Scan(&k.ID, &k.Name, &k.Prefix, &used, &expires, &created); err != nil {
		return k, err
	}
	k.LastUsedAt = isoTimePtr(nullPtr(used))
	k.ExpiresAt = isoTimePtr(nullPtr(expires))
	k.CreatedAt = isoTime(created)
	return k, nil
}

func nullPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

// ListAPIKeys returns userID's keys, newest first.
func (s *Service) ListAPIKeys(ctx context.Context, userID int64) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+apiKeyColumns+` FROM api_keys WHERE user_id = ?
		ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []APIKey{}
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// CreateAPIKey makes a key for userID; expiresInDays nil or 0 never
// expires. The secret is returned this once; only its hash is kept.
func (s *Service) CreateAPIKey(ctx context.Context, userID int64, name string, expiresInDays *int) (CreatedAPIKey, error) {
	secret := randomToken(PrefixAPIKey)
	now := s.now()
	var expires any
	if expiresInDays != nil && *expiresInDays > 0 {
		expires = now.AddDate(0, 0, *expiresInDays).UnixMilli()
	}
	k, err := scanAPIKey(s.db.QueryRowContext(ctx, `INSERT INTO api_keys
		(user_id, name, prefix, key_hash, expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING `+apiKeyColumns,
		userID, name, secret[:displayLength], HashToken(secret), expires, now.UnixMilli(), now.UnixMilli()))
	if err != nil {
		return CreatedAPIKey{}, err
	}
	return CreatedAPIKey{APIKey: k, Secret: secret}, nil
}

// DeleteAPIKey removes one of userID's keys (404 when it has none such).
func (s *Service) DeleteAPIKey(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return api.NotFound("API key not found")
	}
	return nil
}

// VerifyAPIKey returns the account a key signs in as; ok is false for an
// unknown or expired key. It records the use, at most once a minute.
func (s *Service) VerifyAPIKey(ctx context.Context, secret string) (keyID int64, user auth.User, ok bool, err error) {
	if len(secret) < len(PrefixAPIKey) || secret[:len(PrefixAPIKey)] != PrefixAPIKey {
		return 0, auth.User{}, false, nil
	}
	var expires sql.NullInt64
	var name sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT k.id, k.expires_at, u.id, u.email, u.name, u.is_admin, u.created_at
		FROM api_keys k JOIN users u ON u.id = k.user_id WHERE k.key_hash = ?`, HashToken(secret)).
		Scan(&keyID, &expires, &user.ID, &user.Email, &name, &user.IsAdmin, &user.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, auth.User{}, false, nil
	}
	if err != nil {
		return 0, auth.User{}, false, err
	}
	if name.Valid {
		user.Name = &name.String
	}
	now := s.now().UnixMilli()
	if expires.Valid && expires.Int64 <= now {
		return 0, auth.User{}, false, nil
	}
	_, err = s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ?
		WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)`, now, keyID, now-touchInterval.Milliseconds())
	return keyID, user, err == nil, err
}
