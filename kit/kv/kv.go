// Package kv is a key-value store in the kv table (groot's
// @groot/core/kv): JSON values, optional expiry, and the atomic
// operations single-use tokens and cross-process claims need.
package kv

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Store reads and writes one namespace of the kv table.
type Store struct {
	db  *sql.DB
	ns  string
	now func() time.Time
}

// New returns the root store. now may be nil (time.Now).
func New(db *sql.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

// Namespace returns a store whose keys are prefixed with ns + ":".
func (s *Store) Namespace(ns string) *Store {
	return &Store{db: s.db, ns: s.ns + ns + ":", now: s.now}
}

func (s *Store) nowMs() int64 { return s.now().UnixMilli() }

func (s *Store) expiry(ttl time.Duration) any {
	if ttl <= 0 {
		return nil
	}
	return s.now().Add(ttl).UnixMilli()
}

const live = `(expires_at IS NULL OR expires_at > ?)`

// Get decodes key's live value into out. ok is false when it is missing
// or expired.
func (s *Store) Get(ctx context.Context, key string, out any) (ok bool, err error) {
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ? AND `+live, s.ns+key, s.nowMs()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), out)
}

// Set writes key (ttl 0: never expires).
func (s *Store) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO kv (key, value, expires_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`,
		s.ns+key, string(raw), s.expiry(ttl))
	return err
}

// Add writes key only when no live entry holds it (an expired one is
// replaced), in one statement. It reports whether it wrote.
func (s *Store) Add(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO kv (key, value, expires_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at
		WHERE kv.expires_at IS NOT NULL AND kv.expires_at <= ?`,
		s.ns+key, string(raw), s.expiry(ttl), s.nowMs())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Has reports whether key has a live value.
func (s *Store) Has(ctx context.Context, key string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM kv WHERE key = ? AND `+live, s.ns+key, s.nowMs()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Delete removes key and reports whether it existed.
func (s *Store) Delete(ctx context.Context, key string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, s.ns+key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Take removes a live key and decodes its value into out, in one
// statement: of concurrent Takes of one key exactly one gets it. For
// single-use tokens and challenges.
func (s *Store) Take(ctx context.Context, key string, out any) (bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `DELETE FROM kv WHERE key = ? AND `+live+` RETURNING value`, s.ns+key, s.nowMs()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), out)
}

// Claim takes key for interval in one compare-and-set upsert: true for at
// most one caller per interval across every process. The value is the
// claim time in Unix milliseconds.
func (s *Store) Claim(ctx context.Context, key string, interval time.Duration) (bool, error) {
	now := s.nowMs()
	res, err := s.db.ExecContext(ctx, `INSERT INTO kv (key, value, expires_at) VALUES (?, ?, NULL)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value
		WHERE CAST(kv.value AS INTEGER) <= ?`,
		s.ns+key, now, now-interval.Milliseconds())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Entry is one key and its raw JSON value.
type Entry struct {
	Key   string
	Value json.RawMessage
}

// List returns every live entry whose key starts with prefix (keys
// without the namespace), in key order.
func (s *Store) List(ctx context.Context, prefix string) ([]Entry, error) {
	p := s.ns + prefix
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM kv
		WHERE substr(key, 1, length(?)) = ? AND `+live+` ORDER BY key`, p, p, s.nowMs())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out = append(out, Entry{Key: k[len(s.ns):], Value: json.RawMessage(v)})
	}
	return out, rows.Err()
}

// Clear deletes every entry whose key starts with prefix and returns how
// many. Case-sensitive (not LIKE).
func (s *Store) Clear(ctx context.Context, prefix string) (int64, error) {
	p := s.ns + prefix
	res, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE substr(key, 1, length(?)) = ?`, p, p)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeExpired deletes every expired entry (all namespaces).
func (s *Store) PurgeExpired(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE expires_at IS NOT NULL AND expires_at <= ?`, s.nowMs())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
