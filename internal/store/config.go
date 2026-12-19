package store

import (
	"database/sql"
	"errors"
	"time"
)

// ConfigRow is one entry of the gateway's configuration: a provider, a
// model, a route, or the settings. Body is JSON; package gateway decodes it.
type ConfigRow struct {
	Kind string
	Name string
	Body []byte
}

// ErrConflict is returned by SaveConfig when the configuration changed
// since the caller read it.
var ErrConflict = errors.New("configuration changed since it was read")

// ConfigVersion returns the configuration's version. It goes up on every
// change; 0 means nothing was ever saved.
func (d *DB) ConfigVersion() (int64, error) {
	var v int64
	err := d.QueryRow(`SELECT version FROM config_meta WHERE id = 1`).Scan(&v)
	return v, err
}

// ConfigInfo describes where the configuration came from.
type ConfigInfo struct {
	Version      int64  `json:"version"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	ImportedFrom string `json:"imported_from,omitempty"`
}

// LoadConfig returns every entry, in the order they were saved, and the
// version they belong to. Both come from one transaction, so they match.
func (d *DB) LoadConfig() (ConfigInfo, []ConfigRow, error) {
	tx, err := d.Begin()
	if err != nil {
		return ConfigInfo{}, nil, err
	}
	defer tx.Rollback()
	var info ConfigInfo
	var updated, from sql.NullString
	if err := tx.QueryRow(`SELECT version, updated_at, imported_from FROM config_meta WHERE id = 1`).Scan(&info.Version, &updated, &from); err != nil {
		return ConfigInfo{}, nil, err
	}
	info.UpdatedAt, info.ImportedFrom = updated.String, from.String
	rows, err := tx.Query(`SELECT kind, name, body FROM config ORDER BY kind, position`)
	if err != nil {
		return ConfigInfo{}, nil, err
	}
	defer rows.Close()
	var out []ConfigRow
	for rows.Next() {
		var r ConfigRow
		if err := rows.Scan(&r.Kind, &r.Name, &r.Body); err != nil {
			return ConfigInfo{}, nil, err
		}
		out = append(out, r)
	}
	return info, out, rows.Err()
}

// SaveConfig replaces every entry with rows, if the stored version is
// still expect, and returns the new version. importedFrom, when not empty,
// records the file the configuration came from.
func (d *DB) SaveConfig(expect int64, rows []ConfigRow, importedFrom string) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(TimeFormat)
	res, err := tx.Exec(`UPDATE config_meta SET version = version + 1, updated_at = ?,
		imported_from = CASE WHEN ? != '' THEN ? ELSE imported_from END
		WHERE id = 1 AND version = ?`, now, importedFrom, importedFrom, expect)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrConflict
	}
	if _, err := tx.Exec(`DELETE FROM config`); err != nil {
		return 0, err
	}
	for i, r := range rows {
		if _, err := tx.Exec(`INSERT INTO config (kind, name, position, body) VALUES (?, ?, ?, ?)`, r.Kind, r.Name, i, string(r.Body)); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return expect + 1, nil
}
