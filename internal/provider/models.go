package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
)

// maxModelListBytes limits a provider's model list. OpenRouter's, the
// largest, was about 1 MB in December 2026.
const maxModelListBytes = 16 << 20

// ListModels asks a provider which models it serves, with one of its keys.
// Each wire format has its own list endpoint and shape:
//
//	OpenAI-compatible  GET {base}/models               {"data":[{"id":"gpt-4o"}]}
//	Anthropic          GET {base}/v1/models?limit=1000 {"data":[{"id":"claude-..."}]}
//	Gemini             GET {base}/v1beta/models        {"models":[{"name":"models/gemini-..."}]}
//
// The admin page uses it to offer model names instead of asking for them
// to be typed. It is never on the request path.
func ListModels(ctx context.Context, p *config.Provider, key secret.Secret) ([]string, error) {
	url := p.BaseURL + "/models"
	switch p.Kind {
	case config.KindAnthropic:
		url = p.BaseURL + "/v1/models?limit=1000"
	case config.KindGemini:
		url = p.BaseURL + "/v1beta/models?pageSize=1000"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	For(p.Kind).Authorize(req.Header, key)
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := For(p.Kind).ParseError(resp.StatusCode, resp.Header, body).Message
		// Some providers echo the key back ("Incorrect API key provided:
		// sk-..."). It must not reach the page.
		if k := key.Reveal(); k != "" {
			msg = strings.ReplaceAll(msg, k, "[the key]")
		}
		return nil, fmt.Errorf("%s answered %d: %s", p.Name, resp.StatusCode, msg)
	}
	return parseModelList(p.Kind, body)
}

// parseModelList reads the ids out of a list response, sorted and unique.
func parseModelList(kind string, body []byte) ([]string, error) {
	var list struct {
		Data   []struct{ ID string }   `json:"data"`
		Models []struct{ Name string } `json:"models"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("unreadable model list: %w", err)
	}
	out := []string{}
	for _, d := range list.Data {
		out = append(out, d.ID)
	}
	if kind == config.KindGemini {
		for _, m := range list.Models {
			out = append(out, strings.TrimPrefix(m.Name, "models/"))
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > 0 && out[0] == "" {
		out = out[1:]
	}
	return out, nil
}
