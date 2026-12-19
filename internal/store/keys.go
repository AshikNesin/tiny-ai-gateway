package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// TimeFormat is how timestamps are stored: RFC 3339 in UTC with
// milliseconds, so string order is time order.
const TimeFormat = "2006-01-02T15:04:05.000Z"

// Now returns the current time formatted for storage.
func Now() string { return time.Now().UTC().Format(TimeFormat) }

// KeyRecord is one row of api_keys.
type KeyRecord struct {
	ID             string     `json:"id"`
	SecretHash     []byte     `json:"-"`
	Name           string     `json:"name"`
	Models         []string   `json:"models"`
	RPM            *int64     `json:"rpm,omitempty"`
	TPM            *int64     `json:"tpm,omitempty"`
	MaxConcurrency *int64     `json:"max_concurrency,omitempty"`
	MaxBodyBytes   *int64     `json:"max_body_bytes,omitempty"`
	BudgetUSDMonth *float64   `json:"budget_usd_month,omitempty"`
	LogBodies      bool       `json:"log_bodies"` // store request and response bodies (ADR-0028)
	CreatedAt      time.Time  `json:"created_at"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
}

// Status is "revoked", "expired" or "active" at time now.
func (k KeyRecord) Status(now time.Time) string {
	switch {
	case k.RevokedAt != nil:
		return "revoked"
	case k.ExpiresAt != nil && now.After(*k.ExpiresAt):
		return "expired"
	}
	return "active"
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// CreateKey inserts a key.
func (d *DB) CreateKey(k KeyRecord) error {
	models, _ := json.Marshal(nonNil(k.Models))
	now := Now()
	_, err := d.Exec(`INSERT INTO api_keys (id, secret_hash, name, models, rpm, tpm, max_concurrency,
		max_body_bytes, budget_usd_month, log_bodies, created_at, updated_at, expires_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		k.ID, k.SecretHash, k.Name, string(models), k.RPM, k.TPM, k.MaxConcurrency,
		k.MaxBodyBytes, k.BudgetUSDMonth, k.LogBodies, now, now, fmtTime(k.ExpiresAt))
	return err
}

// ListKeys returns every key, revoked ones included, oldest first.
func (d *DB) ListKeys() ([]KeyRecord, error) {
	rows, err := d.Query(`SELECT id, secret_hash, name, models, rpm, tpm, max_concurrency,
		max_body_bytes, budget_usd_month, log_bodies, created_at, expires_at, revoked_at
		FROM api_keys ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyRecord
	for rows.Next() {
		var k KeyRecord
		var models, created string
		var expires, revoked sql.NullString
		if err := rows.Scan(&k.ID, &k.SecretHash, &k.Name, &models, &k.RPM, &k.TPM, &k.MaxConcurrency,
			&k.MaxBodyBytes, &k.BudgetUSDMonth, &k.LogBodies, &created, &expires, &revoked); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(models), &k.Models)
		k.CreatedAt, _ = time.Parse(TimeFormat, created)
		k.ExpiresAt = parseTime(expires)
		k.RevokedAt = parseTime(revoked)
		out = append(out, k)
	}
	return out, rows.Err()
}

// ErrAlreadyRevoked is returned when revoking a key that already is.
var ErrAlreadyRevoked = errors.New("already revoked")

// RevokeKey marks a key revoked. Revoking twice changes nothing and
// returns ErrAlreadyRevoked, so the caller can say so.
func (d *DB) RevokeKey(id string) error {
	now := Now()
	res, err := d.Exec(`UPDATE api_keys SET revoked_at = ?, updated_at = ? WHERE id = ? AND revoked_at IS NULL`, now, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists int
	if err := d.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE id = ?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return ErrAlreadyRevoked
	}
	return ErrNotFound
}

// SetLogBodies turns body storage on or off for a key (ADR-0028).
// Bumping updated_at makes the gateway reload its keys within a second.
func (d *DB) SetLogBodies(id string, on bool) error {
	res, err := d.Exec(`UPDATE api_keys SET log_bodies = ?, updated_at = ? WHERE id = ?`, on, Now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateKey changes a key's name, allowlist, rate limits and budget.
func (d *DB) UpdateKey(id, name string, models []string, rpm, tpm *int64, budget *float64) error {
	m, _ := json.Marshal(nonNil(models))
	res, err := d.Exec(`UPDATE api_keys SET name = ?, models = ?, rpm = ?, tpm = ?, budget_usd_month = ?,
		updated_at = ? WHERE id = ?`, name, string(m), rpm, tpm, budget, Now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// KeysVersion returns a value that changes whenever api_keys changes. The
// gateway polls it to notice keys created or revoked by the CLI.
func (d *DB) KeysVersion() (string, error) {
	var n int64
	var last sql.NullString
	err := d.QueryRow(`SELECT COUNT(*), MAX(updated_at) FROM api_keys`).Scan(&n, &last)
	return last.String + "/" + strconv.FormatInt(n, 10), err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func fmtTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(TimeFormat)
}

func parseTime(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t, err := time.Parse(TimeFormat, s.String)
	if err != nil {
		return nil
	}
	return &t
}
