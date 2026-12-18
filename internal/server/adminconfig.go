package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/edge"
	"github.com/ashiknesin/tiny-ai-gateway/internal/provider"
	"github.com/ashiknesin/tiny-ai-gateway/internal/reliability"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
)

// The configuration is edited on the admin page and stored in SQLite
// (ADR-0021). Every change goes through State.Change: it is checked
// against the version the page loaded, validated by building a snapshot,
// then saved and served at once.

func (s *Server) adminConfigRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/config/all", s.adminConfigAll)
	mux.HandleFunc("GET /api/config/export", s.adminConfigExport)
	mux.HandleFunc("PUT /api/config/providers/{name}", s.adminPutProvider)
	mux.HandleFunc("DELETE /api/config/providers/{name}", s.adminDeleteProvider)
	mux.HandleFunc("GET /api/config/providers/{name}/models", s.adminProviderModels)
	mux.HandleFunc("PUT /api/config/models/{name}", s.adminPutModel)
	mux.HandleFunc("DELETE /api/config/models/{name}", s.adminDeleteModel)
	mux.HandleFunc("PUT /api/config/routes/{name}", s.adminPutRoute)
	mux.HandleFunc("DELETE /api/config/routes/{name}", s.adminDeleteRoute)
	mux.HandleFunc("PUT /api/config/settings", s.adminPutSettings)
	mux.HandleFunc("GET /api/tailnet", s.adminTailnet)
	mux.HandleFunc("POST /api/config/models/{name}/test", s.adminTestModel)
}

// provKeyView describes one provider key without revealing it.
type provKeyView struct {
	Label  string `json:"label"` // "env:ANTHROPIC_API_KEY", "stored (encrypted)"
	Weight int    `json:"weight,omitempty"`
}

type providerView struct {
	Name         string              `json:"name"`
	Kind         string              `json:"kind"`
	BaseURL      string              `json:"base_url"`
	AllowPrivate bool                `json:"allow_private"`
	Keys         []provKeyView       `json:"keys"`
	Quirks       config.QuirksFile   `json:"quirks"`
	Timeouts     config.TimeoutsFile `json:"timeouts"`
	// Source is "saved" for an entry in the configuration, or "environment"
	// for a built-in provider turned on only by its key variable.
	Source string   `json:"source"`
	UsedBy []string `json:"used_by"`
	// Problem says why some or all of its keys cannot be read, such as
	// "anthropic is disabled: ANTHROPIC_API_KEY is not set". Empty when fine.
	Problem string `json:"problem,omitempty"`
}

type modelView struct {
	config.ModelFile
	UsedBy []string `json:"used_by"`
}

type routeView struct {
	Name   string           `json:"name"`
	Route  config.RouteFile `json:"route"`
	UsedBy []string         `json:"used_by"`
}

// unpriced is a provider and model that requests went to, with no price,
// so its cost is recorded as zero.
type unpriced struct {
	db.SeenModel
	Model string `json:"model,omitempty"` // the configured model, if it has no price
}

func (s *Server) adminConfigAll(w http.ResponseWriter, r *http.Request) {
	f, info, err := s.st.Current()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	keys, err := s.db.ListKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	snap := s.st.Load()
	provs := []providerView{}
	saved := map[string]bool{}
	for _, p := range f.Providers {
		saved[p.Name] = true
		pv := providerView{Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, AllowPrivate: p.AllowPrivate, Keys: []provKeyView{},
			Quirks: p.Quirks, Timeouts: p.Timeouts, Source: "saved", UsedBy: providerUsedBy(f, p.Name)}
		if sp := snap.Providers[p.Name]; sp != nil { // catalog defaults filled in
			pv.Kind, pv.BaseURL, pv.Problem = sp.Kind, sp.BaseURL, sp.Problem
		}
		for _, k := range p.Keys {
			pv.Keys = append(pv.Keys, provKeyView{secret.Describe(k.Ref), k.Weight})
		}
		if len(p.Keys) == 0 {
			if k, ok := config.Catalog[p.Name]; ok {
				pv.Keys = append(pv.Keys, provKeyView{Label: "env:" + strings.Join(k.Env, " or env:")})
			}
		}
		provs = append(provs, pv)
	}
	for _, name := range slices.Sorted(maps.Keys(snap.Providers)) {
		if p := snap.Providers[name]; !saved[name] {
			pv := providerView{Name: name, Kind: p.Kind, BaseURL: p.BaseURL, Source: "environment", UsedBy: providerUsedBy(f, name),
				Problem: p.Problem}
			if k, ok := config.Catalog[name]; ok {
				pv.Keys = []provKeyView{{Label: "env:" + strings.Join(k.Env, " or env:")}}
			}
			provs = append(provs, pv)
		}
	}
	models := make([]modelView, 0, len(f.Models))
	for _, m := range f.Models {
		models = append(models, modelView{m, usedBy(f, keys, m.Name)})
	}
	routes := make([]routeView, 0, len(f.Routes))
	for _, name := range slices.Sorted(maps.Keys(f.Routes)) {
		routes = append(routes, routeView{name, f.Routes[name], usedBy(f, keys, name)})
	}
	// Models used in the last 30 days, for "unpriced" and the Connect page.
	// On error the page just shows fewer hints.
	seen, _ := s.db.SeenModels(s.now().Add(-30 * 24 * time.Hour))
	writeJSON(w, http.StatusOK, map[string]any{
		"version": info.Version, "updated_at": info.UpdatedAt, "imported_from": info.ImportedFrom,
		"providers": provs, "models": models, "routes": routes,
		"settings":         config.SettingsOf(f),
		"unpriced":         s.unpriced(snap, seen),
		"used_models":      usedModels(snap, seen),
		"provider_models":  s.providerModels(snap),
		"catalog":          catalogView(),
		"provider_kinds":   []string{config.KindOpenAI, config.KindAnthropic, config.KindGemini},
		"fallback_classes": schema.FallbackClasses,
	})
}

// catalogView lists the built-in providers for the page's "Add provider"
// presets: their API format, URL and key variable.
func catalogView() []map[string]string {
	out := make([]map[string]string, 0, len(config.Catalog))
	for _, name := range slices.Sorted(maps.Keys(config.Catalog)) {
		k := config.Catalog[name]
		out = append(out, map[string]string{"name": name, "kind": k.Kind, "base_url": k.BaseURL, "env": k.Env[0]})
	}
	return out
}

// adminConfigExport returns the configuration as YAML, for a backup or to
// copy it to another gateway. Keys appear as their references: env names,
// or ciphertext that only the same TINY_AIGW_SECRET_KEY can open.
func (s *Server) adminConfigExport(w http.ResponseWriter, r *http.Request) {
	f, _, err := s.st.Current()
	if err == nil {
		var b []byte
		if b, err = config.Export(f); err == nil {
			w.Header().Set("Content-Type", "application/yaml")
			w.Header().Set("Content-Disposition", `attachment; filename="gateway.yaml"`)
			w.Write(b)
			return
		}
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

// usedBy lists what refers to a model or route name: routes that deploy
// it, routes that fall back to it, and active keys that allow it by name.
// A name in use cannot be deleted.
func usedBy(f *config.File, keys []db.KeyRecord, name string) []string {
	out := []string{}
	for rn, rt := range f.Routes {
		for _, d := range rt.Deployments {
			if d.Model == name {
				out = append(out, "route "+rn)
				break
			}
		}
		if slices.Contains(rt.Fallback, name) {
			out = append(out, "fallback of "+rn)
		}
	}
	for _, k := range keys {
		if k.RevokedAt == nil && slices.Contains(k.Models, name) {
			out = append(out, "key "+k.Name)
		}
	}
	sort.Strings(out)
	return out
}

func providerUsedBy(f *config.File, name string) []string {
	out := []string{}
	for _, m := range f.Models {
		if m.Provider == name {
			out = append(out, "model "+m.Name)
		}
	}
	return out
}

// usedModels turns the models requests went to into names an app can send
// on the unified API, most used first: the configured model's name when one
// points at it, otherwise provider/model. The Connect page offers them, so a
// fresh install with no models configured still gets a real name.
func usedModels(snap *config.Snapshot, seen []db.SeenModel) []string {
	out := []string{}
	have := map[string]bool{}
	for _, sm := range seen {
		if snap.Providers[sm.Provider] == nil {
			continue // a provider since removed
		}
		name := sm.Provider + "/" + sm.UpstreamModel
		if m := snap.ModelForUpstream(sm.Provider, sm.UpstreamModel); m != nil {
			name = m.Name
		}
		if !have[name] {
			have[name] = true
			out = append(out, name)
		}
	}
	return out
}

// providerModels lists, per enabled provider, the model names the pricing
// catalog knows for it. The Connect page suggests them as provider/model,
// so a fresh install can offer a real name before any model is configured.
func (s *Server) providerModels(snap *config.Snapshot) map[string][]string {
	out := map[string][]string{}
	for name := range snap.Providers {
		if ms := s.prices.Models(name); len(ms) > 0 {
			out[name] = ms
		}
	}
	return out
}

// availableModel is one model a provider offers, with its list price when
// the pricing catalog knows it.
type availableModel struct {
	ID    string            `json:"id"`
	Price *config.PriceFile `json:"price,omitempty"`
}

// adminProviderModels lists the models a provider offers, so the Models
// page can offer them instead of asking for names to be typed. It asks the
// provider itself first; when that fails (no key, an endpoint without a
// list), it falls back to the models the pricing catalog knows for it and
// says why in "error".
func (s *Server) adminProviderModels(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p := s.st.Load().Providers[name]
	if p == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such provider in the running config (save it first)"})
		return
	}
	var key secret.Secret
	if len(p.Keys) > 0 {
		key = p.Keys[0].Secret
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var ids []string
	var err error
	if len(p.Keys) == 0 && p.Problem != "" {
		err = errors.New(p.Problem) // no key to ask with: say why, not the provider's 401
	} else {
		ids, err = provider.ListModels(ctx, p, key)
	}
	source, msg := "provider", ""
	if err != nil || len(ids) == 0 {
		if err != nil {
			msg = err.Error()
		} else {
			msg = name + " listed no models"
		}
		source, ids = "catalog", s.prices.Models(name)
	}
	out := make([]availableModel, 0, len(ids))
	for _, id := range ids {
		m := availableModel{ID: id}
		if pr, ok := s.prices.Lookup(name, id); ok {
			cached, write := pr.CachedInput, pr.CacheWrite
			m.Price = &config.PriceFile{InputPerMTok: pr.Input, OutputPerMTok: pr.Output, CachedInputPerMTok: &cached, CacheWritePerMTok: &write}
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"source": source, "error": msg, "models": out})
}

// unpriced finds models used in the last 30 days that have no price: the
// provider reported no cost, none is configured and none is in the pricing
// catalog.
func (s *Server) unpriced(snap *config.Snapshot, seen []db.SeenModel) []unpriced {
	out := []unpriced{}
	for _, sm := range seen {
		if snap.Providers[sm.Provider] == nil {
			continue // a provider since removed
		}
		m := snap.ModelForUpstream(sm.Provider, sm.UpstreamModel)
		if sm.Unpriced == 0 || s.hasPrice(sm.Provider, sm.UpstreamModel, m) {
			continue
		}
		u := unpriced{SeenModel: sm}
		if m != nil {
			u.Model = m.Name
		}
		out = append(out, u)
	}
	return out
}

// keyInput is one provider key as the admin page sends it: keep an
// existing key (by position, since the page never sees its value), name an
// environment variable or file, or paste a key to be stored encrypted.
type keyInput struct {
	Keep   *int   `json:"keep,omitempty"`
	Env    string `json:"env,omitempty"`
	File   string `json:"file,omitempty"`
	Paste  string `json:"paste,omitempty"`
	Weight int    `json:"weight,omitempty"`
}

type providerInput struct {
	Kind         string              `json:"kind"`
	BaseURL      string              `json:"base_url"`
	AllowPrivate bool                `json:"allow_private"`
	Keys         []keyInput          `json:"keys"`
	Quirks       config.QuirksFile   `json:"quirks"`
	Timeouts     config.TimeoutsFile `json:"timeouts"`
}

// editRequest is the body of every change: the version the page loaded,
// and for PUT the new value.
type editRequest struct {
	Version  int64             `json:"version"`
	Provider *providerInput    `json:"provider"`
	Model    *config.ModelFile `json:"model"`
	Route    *config.RouteFile `json:"route"`
	Settings *config.Settings  `json:"settings"`
}

func readEdit(w http.ResponseWriter, r *http.Request) (editRequest, bool) {
	var in editRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return in, false
	}
	return in, true
}

// change runs apply through State.Change and maps its errors to status codes.
func (s *Server) change(w http.ResponseWriter, in editRequest, apply func(f *config.File) error) {
	v, err := s.st.Change(in.Version, apply)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"version": v})
	case errors.Is(err, ErrStale):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, errNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")})
	case errors.Is(err, ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

var errNotFound = errors.New("not found")

func (s *Server) adminPutProvider(w http.ResponseWriter, r *http.Request) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	if in.Provider == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body needs a provider"})
		return
	}
	name, p := r.PathValue("name"), in.Provider
	s.change(w, in, func(f *config.File) error {
		i := slices.IndexFunc(f.Providers, func(x config.ProviderFile) bool { return x.Name == name })
		var old []config.KeyRefFile
		if i >= 0 {
			old = f.Providers[i].Keys
		}
		keys := []config.KeyRefFile{}
		for _, k := range p.Keys {
			ref := ""
			switch {
			case k.Keep != nil:
				if *k.Keep < 0 || *k.Keep >= len(old) {
					return errors.New("unknown key to keep")
				}
				ref = old[*k.Keep].Ref
			case k.Env != "":
				ref = "env:" + strings.TrimSpace(k.Env)
			case k.File != "":
				ref = "file:" + strings.TrimSpace(k.File)
			case k.Paste != "":
				sealed, err := secret.Seal(k.Paste)
				if err != nil {
					return err
				}
				ref = sealed
			default:
				continue
			}
			keys = append(keys, config.KeyRefFile{Ref: ref, Weight: k.Weight})
		}
		pf := config.ProviderFile{Name: name, Kind: p.Kind, BaseURL: strings.TrimSpace(p.BaseURL), Keys: keys,
			AllowPrivate: p.AllowPrivate, Quirks: p.Quirks, Timeouts: p.Timeouts}
		f.DisabledProviders = slices.DeleteFunc(f.DisabledProviders, func(n string) bool { return n == name })
		if i >= 0 {
			f.Providers[i] = pf
		} else {
			f.Providers = append(f.Providers, pf)
		}
		return nil
	})
}

func (s *Server) adminDeleteProvider(w http.ResponseWriter, r *http.Request) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	fromEnv := s.st.Load().Providers[name] != nil
	s.change(w, in, func(f *config.File) error {
		i := slices.IndexFunc(f.Providers, func(x config.ProviderFile) bool { return x.Name == name })
		_, builtin := config.Catalog[name]
		if i < 0 && !(builtin && fromEnv) {
			return fmt.Errorf("provider %q: %w", name, errNotFound)
		}
		if used := providerUsedBy(f, name); len(used) > 0 {
			return errors.New(name + " is still used by " + strings.Join(used, ", "))
		}
		if i >= 0 {
			f.Providers = slices.Delete(f.Providers, i, i+1)
		}
		// A built-in provider would come straight back from its key
		// variable; remember that it was turned off. Adding it again
		// on the admin page turns it back on.
		if builtin && !slices.Contains(f.DisabledProviders, name) {
			f.DisabledProviders = append(f.DisabledProviders, name)
		}
		return nil
	})
}

func (s *Server) adminPutModel(w http.ResponseWriter, r *http.Request) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if in.Model == nil || (in.Model.Name != "" && in.Model.Name != name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body needs a model whose name matches the URL (renaming is not supported)"})
		return
	}
	m := *in.Model
	m.Name = name
	s.change(w, in, func(f *config.File) error {
		if strings.Contains(name, "/") {
			return errors.New(`a model name cannot contain "/": that form means provider/model`)
		}
		if i := slices.IndexFunc(f.Models, func(x config.ModelFile) bool { return x.Name == name }); i >= 0 {
			f.Models[i] = m
		} else {
			f.Models = append(f.Models, m)
		}
		return nil
	})
}

func (s *Server) adminPutRoute(w http.ResponseWriter, r *http.Request) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	if in.Route == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body needs a route"})
		return
	}
	name := r.PathValue("name")
	s.change(w, in, func(f *config.File) error {
		if err := config.CheckRouteName(name); err != nil {
			return err
		}
		if f.Routes == nil {
			f.Routes = map[string]config.RouteFile{}
		}
		f.Routes[name] = *in.Route
		return nil
	})
}

func (s *Server) adminPutSettings(w http.ResponseWriter, r *http.Request) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	if in.Settings == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body needs settings"})
		return
	}
	s.change(w, in, func(f *config.File) error {
		f.AutoProviders, f.Passthrough, f.Defaults = in.Settings.AutoProviders, in.Settings.Passthrough, in.Settings.Defaults
		if in.Settings.DisabledProviders != nil { // a page that does not know the field keeps it
			f.DisabledProviders = in.Settings.DisabledProviders
		}
		if t := in.Settings.Tailnet; t != nil {
			if k := s.st.Load().Keys[t.Key]; t.Key != "" && k == nil {
				return fmt.Errorf("%w: tailnet key %q does not exist: pick a key from the Keys page", ErrInvalid, t.Key)
			}
			f.Tailnet = *t
		}
		return nil
	})
}

// adminDeleteModel and adminDeleteRoute refuse to delete a name that a
// route or key still uses. Building the config would catch a route, but
// not a key's allowlist.
func (s *Server) adminDeleteModel(w http.ResponseWriter, r *http.Request) {
	s.adminDelete(w, r, func(f *config.File, name string) bool {
		i := slices.IndexFunc(f.Models, func(x config.ModelFile) bool { return x.Name == name })
		if i >= 0 {
			f.Models = slices.Delete(f.Models, i, i+1)
		}
		return i >= 0
	})
}

func (s *Server) adminDeleteRoute(w http.ResponseWriter, r *http.Request) {
	s.adminDelete(w, r, func(f *config.File, name string) bool {
		_, ok := f.Routes[name]
		delete(f.Routes, name)
		return ok
	})
}

func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request, del func(*config.File, string) bool) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	s.change(w, in, func(f *config.File) error {
		keys, err := s.db.ListKeys()
		if err != nil {
			return err
		}
		if used := usedBy(f, keys, name); len(used) > 0 {
			return errors.New(name + " is still used by " + strings.Join(used, ", "))
		}
		if !del(f, name) {
			return fmt.Errorf("%q: %w", name, errNotFound)
		}
		return nil
	})
}

// AdminKeyID is the key id the admin page's model tests are logged and
// charged under, like PlaygroundKeyID: never a real key's id.
const AdminKeyID = "admin"

// adminTestModel sends one tiny request to a saved model's first
// deployment and reports what came back. It runs through the same call
// lifecycle as a client's request (the request log, metrics, and pricing
// in ADR-0027's order), as the built-in admin identity. It goes straight to
// the provider: no route, retries or breaker (its health is a throwaway),
// so a failure shows the provider's own answer and a test cannot pause a
// deployment that clients use.
func (s *Server) adminTestModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	m := s.st.Load().Models[name]
	if m == nil || len(m.Deployments) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such model in the running config (save it first)"})
		return
	}
	if m.Caps.Embedding {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "only chat models can be tested here"})
		return
	}
	// Built the way a client's request is, so every adapter sees what it
	// expects (the OpenAI adapter forwards the raw body as it is).
	body, _ := json.Marshal(map[string]any{"model": name, "max_tokens": 16,
		"messages": []map[string]string{{"role": "user", "content": "Reply with the single word OK."}}})
	req, err := edge.ParseChatRequest(body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c := s.newCall(r, "admin_test")
	c.row.Path = "/admin" + r.URL.Path
	c.useKey(&config.Key{ID: AdminKeyID, Name: "Admin"})
	c.row.Route, c.row.Provider, c.row.UpstreamModel, c.model = name, m.Provider.Name, m.Upstream, m
	c.row.Attempts = 1
	result := map[string]any{"provider": m.Provider.Name, "upstream_model": m.Upstream}
	done := func(status int, msg string) {
		if msg != "" {
			c.fail(c.row.ErrorType, msg)
			result["error"] = msg
		}
		c.finish(status)
		result["status"], result["ms"], result["ok"] = status, c.row.TotalMs, status == http.StatusOK
		if status == http.StatusOK {
			result["input_tokens"], result["output_tokens"] = c.row.InputTokens, c.row.OutputTokens
			result["cost_usd"], result["price_source"] = c.row.CostUSD, c.row.PriceSource
		}
		writeJSON(w, http.StatusOK, result)
	}

	d := m.Deployments[0]
	ad := provider.For(m.Provider.Kind)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	upReq, _, err := ad.Chat(ctx, m, d.Key.Secret, req)
	if err != nil {
		done(http.StatusInternalServerError, "build request: "+err.Error())
		return
	}
	resp, _, ue := s.send(ctx, m.Provider.Client, upReq, m.Timeouts, ad, &reliability.Health{})
	if ue != nil {
		c.row.ErrorType = ue.Class.String()
		done(max(ue.Status, 400), ue.Message)
		return
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	if err != nil {
		done(http.StatusBadGateway, err.Error())
		return
	}
	out, err := ad.ParseChat(b)
	if err != nil {
		done(http.StatusBadGateway, "unreadable response from the provider")
		return
	}
	c.firstByte = s.now()
	c.setUsage(out.Usage)
	reply := out.Text
	if len(reply) > 200 {
		reply = reply[:200]
	}
	result["reply"] = reply
	done(http.StatusOK, "")
}

// adminTailnet says whether keyless tailnet access can work: is tailscaled
// answering on its socket, and in which tailnet (ADR-0043). The Settings
// page shows it next to the switch.
func (s *Server) adminTailnet(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"available": false}
	if s.tailnet == nil {
		out["error"] = "this gateway was started without tailnet support"
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["socket"] = s.tailnet.Socket()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	suffix, err := s.tailnet.Check(ctx)
	if err != nil {
		out["error"] = err.Error()
	} else {
		out["available"], out["tailnet"] = true, suffix
	}
	if p := s.st.Load().Tailnet.Problem; p != "" {
		out["problem"] = p
	}
	writeJSON(w, http.StatusOK, out)
}
