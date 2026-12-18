package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/ashiknesin/tiny-ai-gateway/db"
)

// The configuration lives in SQLite (ADR-0021): one row per provider,
// model and route, and one for the settings. These functions convert
// between those rows and File, which is what Build compiles. YAML is only
// an import and export format.

// Row kinds in the config table.
const (
	RowProvider = "provider"
	RowModel    = "model"
	RowRoute    = "route"
	RowSettings = "settings"
)

// Settings are the gateway-wide parts of File.
type Settings struct {
	// AutoProviders turns on every built-in provider whose key variable is
	// set (ADR-0018). Nil means true.
	AutoProviders *bool             `json:"auto_providers,omitempty"`
	Passthrough   map[string]string `json:"passthrough,omitempty"`
	Defaults      DefaultsFile      `json:"defaults"`
	// DisabledProviders are built-in providers kept off (File.DisabledProviders).
	DisabledProviders []string `json:"disabled_providers,omitempty"`
	// Tailnet is keyless access from the tailnet (File.Tailnet). On a
	// save, nil keeps the stored value, so a page that does not know the
	// field cannot clear it.
	Tailnet *TailnetFile `json:"tailnet,omitempty"`
}

// SettingsOf returns the gateway-wide settings of f.
func SettingsOf(f *File) Settings {
	t := f.Tailnet
	return Settings{AutoProviders: f.AutoProviders, Passthrough: f.Passthrough, Defaults: f.Defaults,
		DisabledProviders: f.DisabledProviders, Tailnet: &t}
}

// RouteEntry is a route with its name, the form the admin API uses.
type RouteEntry struct {
	Name string `json:"name"`
	RouteFile
}

// FromRows builds a File from stored rows.
func FromRows(rows []db.ConfigRow) (*File, error) {
	f := &File{}
	for _, r := range rows {
		var err error
		switch r.Kind {
		case RowProvider:
			var p ProviderFile
			err = json.Unmarshal(r.Body, &p)
			f.Providers = append(f.Providers, p)
		case RowModel:
			var m ModelFile
			err = json.Unmarshal(r.Body, &m)
			f.Models = append(f.Models, m)
		case RowRoute:
			var rt RouteFile
			err = json.Unmarshal(r.Body, &rt)
			if f.Routes == nil {
				f.Routes = map[string]RouteFile{}
			}
			f.Routes[r.Name] = rt
		case RowSettings:
			var s Settings
			err = json.Unmarshal(r.Body, &s)
			f.AutoProviders, f.Passthrough, f.Defaults, f.DisabledProviders = s.AutoProviders, s.Passthrough, s.Defaults, s.DisabledProviders
			if s.Tailnet != nil {
				f.Tailnet = *s.Tailnet
			}
		default:
			err = fmt.Errorf("unknown kind")
		}
		if err != nil {
			return nil, fmt.Errorf("stored config %s %q: %w", r.Kind, r.Name, err)
		}
	}
	return f, nil
}

// ToRows turns a File into rows, keeping the order of providers and models.
// Routes are a map, so they come out sorted by name.
func ToRows(f *File) ([]db.ConfigRow, error) {
	var rows []db.ConfigRow
	add := func(kind, name string, v any) error {
		b, err := json.Marshal(v)
		rows = append(rows, db.ConfigRow{Kind: kind, Name: name, Body: b})
		return err
	}
	for _, p := range f.Providers {
		if err := add(RowProvider, p.Name, p); err != nil {
			return nil, err
		}
	}
	for _, m := range f.Models {
		if err := add(RowModel, m.Name, m); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Routes)) {
		if err := add(RowRoute, name, f.Routes[name]); err != nil {
			return nil, err
		}
	}
	err := add(RowSettings, "gateway", SettingsOf(f))
	return rows, err
}

// Export writes a File as YAML, in the format Parse reads, for backups,
// review, and moving a configuration to another gateway.
func Export(f *File) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("# tiny-ai-gateway configuration, exported from the database.\n" +
		"# Load it into a gateway with: tiny-ai-gateway config import <file>\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}
