package store

import (
	"time"
)

// WorkerTokenRecord is one row of worker_tokens. The secret itself is
// never stored, only its SHA-256 hash.
type WorkerTokenRecord struct {
	ID         string     `json:"id"`
	SecretHash []byte     `json:"-"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// CreateWorkerToken inserts a worker token.
func (d *DB) CreateWorkerToken(t WorkerTokenRecord) error {
	now := Now()
	_, err := d.Exec(`INSERT INTO worker_tokens (id, secret_hash, name, created_at) VALUES (?,?,?,?)`,
		t.ID, t.SecretHash, t.Name, now)
	return err
}

// WorkerToken returns one token by its public id.
func (d *DB) WorkerToken(id string) (WorkerTokenRecord, error) {
	var t WorkerTokenRecord
	var created string
	var revoked *string
	err := d.QueryRow(`SELECT id, secret_hash, name, created_at, revoked_at FROM worker_tokens WHERE id = ?`, id).
		Scan(&t.ID, &t.SecretHash, &t.Name, &created, &revoked)
	if err != nil {
		if err.Error() == "sql: no rows in result set" {
			return WorkerTokenRecord{}, ErrNotFound
		}
		return WorkerTokenRecord{}, err
	}
	t.CreatedAt, _ = time.Parse(TimeFormat, created)
	if revoked != nil {
		if rt, err := time.Parse(TimeFormat, *revoked); err == nil {
			t.RevokedAt = &rt
		}
	}
	return t, nil
}

// ListWorkerTokens returns every worker token, revoked ones included,
// oldest first.
func (d *DB) ListWorkerTokens() ([]WorkerTokenRecord, error) {
	rows, err := d.Query(`SELECT id, secret_hash, name, created_at, revoked_at FROM worker_tokens ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkerTokenRecord
	for rows.Next() {
		var t WorkerTokenRecord
		var created string
		var revoked *string
		if err := rows.Scan(&t.ID, &t.SecretHash, &t.Name, &created, &revoked); err != nil {
			return nil, err
		}
		t.CreatedAt, _ = time.Parse(TimeFormat, created)
		if revoked != nil {
			if rt, err := time.Parse(TimeFormat, *revoked); err == nil {
				t.RevokedAt = &rt
			}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeWorkerToken marks a worker token revoked.
func (d *DB) RevokeWorkerToken(id string) error {
	now := Now()
	res, err := d.Exec(`UPDATE worker_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists int
	if err := d.QueryRow(`SELECT COUNT(*) FROM worker_tokens WHERE id = ?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return ErrAlreadyRevoked
	}
	return ErrNotFound
}
