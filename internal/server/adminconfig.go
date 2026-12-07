package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/edge"
	"github.com/ashiknesin/tiny-ai-gateway/internal/provider"
	"github.com/ashiknesin/tiny-ai-gateway/internal/upstream"
	"github.com/ashiknesin/tiny-ai-gateway/internal/usage"
)

// Editing models and routes from the admin page (ADR-0021). gateway.yaml
// stays the source of truth: these handlers change the file, through
// State.EditFile, and never keep models or routes anywhere else.

func (s *Server) adminConfigRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/config/file", s.adminConfigFile)
	mux.HandleFunc("PUT /api/config/models/{name}", s.adminPutModel)
	mux.HandleFunc("DELETE /api/config/models/{name}", s.adminDeleteModel)
	mux.HandleFunc("PUT /api/config/routes/{name}", s.adminPutRoute)
	mux.HandleFunc("DELETE /api/config/routes/{name}", s.adminDeleteRoute)
	mux.HandleFunc("POST /api/config/models/{name}/test", s.adminTestModel)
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

// unpriced is a provider and model that requests went to, with no price
// in gateway.yaml, so its cost is recorded as zero.
type unpriced struct {
	db.SeenModel
	Model string `json:"model,omitempty"` // the entry in the file, if there is one without a price
}

func (s *Server) adminConfigFile(w http.ResponseWriter, r *http.Request) {
	fs, err := s.st.ReadFile()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := map[string]any{"path": fs.Path, "version": fs.Version, "yaml": string(fs.Data),
		"writable": fs.Writable, "not_writable": fs.NotWritable,
		"fallback_classes": []string{"rate_limited", "unavailable", "timeout", "connect", "upstream_auth", "context_length_exceeded"}}
	f, err := config.Parse(fs.Data)
	if err != nil {
		// Show the file and the error; the forms need a file that parses.
		out["error"] = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	keys, err := s.db.ListKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	models := make([]modelView, 0, len(f.Models))
	for _, m := range f.Models {
		models = append(models, modelView{m, usedBy(f, keys, m.Name)})
	}
	routes := make([]routeView, 0, len(f.Routes))
	for name, rt := range f.Routes {
		routes = append(routes, routeView{name, rt, usedBy(f, keys, name)})
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].Name < routes[j].Name })
	snap := s.st.Load()
	var provs []string
	for name := range snap.Providers {
		provs = append(provs, name)
	}
	sort.Strings(provs)
	out["models"], out["routes"], out["providers"] = models, routes, provs
	out["unpriced"] = s.unpriced(snap)
	writeJSON(w, http.StatusOK, out)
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

// unpriced finds models used in the last 30 days that have no price.
func (s *Server) unpriced(snap *config.Snapshot) []unpriced {
	seen, err := s.db.SeenModels(s.now().Add(-30 * 24 * time.Hour))
	if err != nil {
		return nil
	}
	out := []unpriced{}
	for _, sm := range seen {
		if snap.Providers[sm.Provider] == nil {
			continue // a provider since removed from the config
		}
		m := snap.ModelForUpstream(sm.Provider, sm.UpstreamModel)
		if m != nil && (m.Price.Input > 0 || m.Price.Output > 0) {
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

// editRequest is the body of every change: the fingerprint the page read,
// whether to only preview, and for PUT the new value.
type editRequest struct {
	Version string            `json:"version"`
	DryRun  bool              `json:"dry_run"`
	Model   *config.ModelFile `json:"model"`
	Route   *config.RouteFile `json:"route"`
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

// applyEdit runs a change through State.EditFile and maps its errors to
// status codes.
func (s *Server) applyEdit(w http.ResponseWriter, in editRequest, change func([]byte) ([]byte, error)) {
	e, err := s.st.EditFile(in.Version, in.DryRun, change)
	switch {
	case err == nil:
		out := map[string]any{"version": e.Version, "diff": e.Diff, "saved": !in.DryRun}
		if in.DryRun {
			out["yaml"] = string(e.Data) // for "Copy" when the file is read-only
		}
		writeJSON(w, http.StatusOK, out)
	case errors.Is(err, ErrStale):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, config.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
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
	in.Model.Name = name
	if strings.Contains(name, "/") {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": `a model name cannot contain "/": that form is provider/model`})
		return
	}
	s.applyEdit(w, in, func(b []byte) ([]byte, error) { return config.SetModel(b, *in.Model) })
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
	s.applyEdit(w, in, func(b []byte) ([]byte, error) { return config.SetRoute(b, name, *in.Route) })
}

func (s *Server) adminDeleteModel(w http.ResponseWriter, r *http.Request) {
	s.adminDelete(w, r, config.DeleteModel)
}

func (s *Server) adminDeleteRoute(w http.ResponseWriter, r *http.Request) {
	s.adminDelete(w, r, config.DeleteRoute)
}

// adminDelete refuses to delete a name that a route or key still uses.
// The config check would catch a route, but not a key's allowlist.
func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request, del func([]byte, string) ([]byte, error)) {
	in, ok := readEdit(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	s.applyEdit(w, in, func(b []byte) ([]byte, error) {
		f, err := config.Parse(b)
		if err != nil {
			return nil, err
		}
		keys, err := s.db.ListKeys()
		if err != nil {
			return nil, err
		}
		if used := usedBy(f, keys, name); len(used) > 0 {
			return nil, errors.New(name + " is still used by " + strings.Join(used, ", "))
		}
		return del(b, name)
	})
}

// adminTestModel sends one tiny request to a saved model's first
// deployment and reports what came back. It costs a fraction of a cent,
// which is recorded under the key id "admin" like any other spend. It goes
// straight to the provider: no route, retries or breaker, so a failure
// shows the provider's own answer.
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
	d := m.Deployments[0]
	ad := provider.For(m.Provider.Kind)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	start := s.now()
	row := db.RequestRow{ID: edge.NewID(), TS: start.UTC().Format(db.TimeFormat), KeyID: "admin", Mode: "admin_test",
		Route: name, Provider: m.Provider.Name, UpstreamModel: m.Upstream, Path: r.URL.Path, Attempts: 1}
	result := map[string]any{"provider": m.Provider.Name, "upstream_model": m.Upstream}
	finish := func(status int, msg string) {
		row.Status, row.TotalMs = status, s.now().Sub(start).Milliseconds()
		row.ErrorMessage = msg
		if s.rec != nil {
			s.rec.Submit(row)
		}
		result["status"], result["ms"], result["ok"] = status, row.TotalMs, status == http.StatusOK
		if msg != "" {
			result["error"] = msg
		}
		writeJSON(w, http.StatusOK, result)
	}
	upReq, _, err := ad.Chat(ctx, m, d.Key.Secret, req)
	if err != nil {
		finish(http.StatusInternalServerError, "build request: "+err.Error())
		return
	}
	resp, err := upstream.Do(ctx, m.Provider.Client, upReq, m.Timeouts)
	if err != nil {
		finish(http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	if resp.StatusCode >= 300 {
		ue := ad.ParseError(resp.StatusCode, resp.Header, b)
		row.ErrorType = ue.Class.String()
		finish(resp.StatusCode, ue.Message)
		return
	}
	out, err := ad.ParseChat(b)
	if err != nil {
		finish(http.StatusBadGateway, "unreadable response from the provider")
		return
	}
	row.InputTokens, row.OutputTokens = out.Usage.Input, out.Usage.Output
	row.CostUSD = usage.Cost(out.Usage, m.Price)
	reply := out.Text
	if len(reply) > 200 {
		reply = reply[:200]
	}
	result["reply"], result["input_tokens"], result["output_tokens"], result["cost_usd"] = reply, row.InputTokens, row.OutputTokens, row.CostUSD
	finish(http.StatusOK, "")
}
