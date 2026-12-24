package gateway

import (
	"errors"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// CreateRequest describes a new key: the body of POST /backstage/api/keys and
// the flags of `keys create`.
type KeyCreate struct {
	Name           string   `json:"name"`
	Models         []string `json:"models"`
	RPM            *int64   `json:"rpm"`
	TPM            *int64   `json:"tpm"`
	MaxConcurrency *int64   `json:"max_concurrency"`
	MaxBodyBytes   *int64   `json:"max_body_bytes"`
	BudgetUSDMonth *float64 `json:"budget_usd_month"`
	ExpiresInDays  int      `json:"expires_in_days"`
	LogBodies      bool     `json:"log_bodies"`
}

// Create makes a key and stores its hash. The full key is returned once
// and never again. snap, when not nil, checks the model allowlist against
// the running configuration.
func CreateKey(d *store.DB, snap *Snapshot, in KeyCreate) (string, store.KeyRecord, error) {
	if err := checkSettings(snap, in.Name, in.Models); err != nil {
		return "", store.KeyRecord{}, err
	}
	full, id, hash := generateKey()
	rec := store.KeyRecord{ID: id, SecretHash: hash[:], Name: in.Name, Models: in.Models, RPM: in.RPM, TPM: in.TPM,
		MaxConcurrency: in.MaxConcurrency, MaxBodyBytes: in.MaxBodyBytes, BudgetUSDMonth: in.BudgetUSDMonth,
		LogBodies: in.LogBodies, CreatedAt: time.Now().UTC()}
	if in.ExpiresInDays > 0 {
		t := time.Now().UTC().AddDate(0, 0, in.ExpiresInDays)
		rec.ExpiresAt = &t
	}
	if err := d.CreateKey(rec); err != nil {
		return "", store.KeyRecord{}, err
	}
	return full, rec, nil
}

// UpdateRequest is the body of PUT /backstage/api/keys/{id}: the settings of a
// key that can change without a new secret. A nil limit means the
// gateway's default; a nil budget, no budget.
type KeyUpdate struct {
	Name           string   `json:"name"`
	Models         []string `json:"models"`
	RPM            *int64   `json:"rpm"`
	TPM            *int64   `json:"tpm"`
	BudgetUSDMonth *float64 `json:"budget_usd_month"`
}

// Update changes a key's name, allowlist, rate limits and budget. The
// secret, and so every app using the key, stays the same.
func UpdateKey(d *store.DB, snap *Snapshot, id string, in KeyUpdate) error {
	if err := checkSettings(snap, in.Name, in.Models); err != nil {
		return err
	}
	return d.UpdateKey(id, strings.TrimSpace(in.Name), in.Models, in.RPM, in.TPM, in.BudgetUSDMonth)
}

func checkSettings(snap *Snapshot, name string, models []string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("name is required")
	}
	if snap != nil {
		return snap.CheckAllowlist(models)
	}
	return nil
}
