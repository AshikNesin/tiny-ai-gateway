package auth

import (
	"errors"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
)

// CreateRequest describes a new key: the body of POST /admin/api/keys and
// the flags of `keys create`.
type CreateRequest struct {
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
// and never again.
func Create(d *db.DB, in CreateRequest) (string, db.KeyRecord, error) {
	if strings.TrimSpace(in.Name) == "" {
		return "", db.KeyRecord{}, errors.New("name is required")
	}
	full, id, hash := Generate()
	rec := db.KeyRecord{ID: id, SecretHash: hash[:], Name: in.Name, Models: in.Models, RPM: in.RPM, TPM: in.TPM,
		MaxConcurrency: in.MaxConcurrency, MaxBodyBytes: in.MaxBodyBytes, BudgetUSDMonth: in.BudgetUSDMonth,
		LogBodies: in.LogBodies, CreatedAt: time.Now().UTC()}
	if in.ExpiresInDays > 0 {
		t := time.Now().UTC().AddDate(0, 0, in.ExpiresInDays)
		rec.ExpiresAt = &t
	}
	if err := d.CreateKey(rec); err != nil {
		return "", db.KeyRecord{}, err
	}
	return full, rec, nil
}
