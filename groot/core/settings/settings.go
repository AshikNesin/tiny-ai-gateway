// Package settings is groot's app settings (packages/core/src/settings):
// JSON values under string keys, each with an optional description and the
// time it was last written. Settings live in the kv table under the
// "APP_SETTING:" namespace (groot/core/kv), as in groot, so there is no table of
// their own. Mount the routes behind the session guard:
//
//	GET    {prefix}/settings        every setting → [{key, value, metadata}]
//	POST   {prefix}/settings        {key, value?, metadata?{description?}} → 201; 409 when key exists
//	GET    {prefix}/settings/{key}  one setting; 404 when missing
//	PUT    {prefix}/settings/{key}  {value?, metadata?{description?}} create or overwrite
//	DELETE {prefix}/settings/{key}  204; 404 when missing
package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/kv"
)

// Namespace is the kv namespace settings are stored under (groot's
// createNamespaceKv("APP_SETTING")).
const Namespace = "APP_SETTING"

// Metadata is a setting's description and last write time.
type Metadata struct {
	Description *string `json:"description,omitempty"`
	// UpdatedAt is an ISO 8601 UTC time with milliseconds, as JavaScript's
	// toISOString writes it.
	UpdatedAt string `json:"updatedAt"`
}

// Setting is one setting as the API returns it. Value is the JSON the
// client sent; it is omitted when the client sent none.
type Setting struct {
	Key      string          `json:"key"`
	Value    json.RawMessage `json:"value,omitempty"`
	Metadata *Metadata       `json:"metadata,omitempty"`
}

// Input is the body of PUT /settings/{key}.
type Input struct {
	Value    json.RawMessage `json:"value,omitempty"`
	Metadata *InputMetadata  `json:"metadata,omitempty"`
}

// InputMetadata is the metadata a client may send.
type InputMetadata struct {
	Description *string `json:"description,omitempty"`
}

// Service reads and writes settings.
type Service struct {
	store *kv.Store
	now   func() time.Time
	log   *slog.Logger
}

// Options configures New. Every field is optional.
type Options struct {
	Now    func() time.Time // default time.Now
	Logger *slog.Logger     // default slog.Default()
}

// New returns the settings service over db's kv table.
func New(db *sql.DB, opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Service{store: kv.New(db, opts.Now).Namespace(Namespace), now: opts.Now, log: opts.Logger}
}

func notFound(key string) *api.Error {
	return api.NotFound(fmt.Sprintf("App Setting '%s' not found", key))
}

// Get returns key's setting, or a 404 *api.Error.
func (s *Service) Get(ctx context.Context, key string) (Setting, error) {
	var out Setting
	ok, err := s.store.Get(ctx, key, &out)
	if err != nil {
		return Setting{}, err
	}
	if !ok {
		return Setting{}, notFound(key)
	}
	return out, nil
}

// Value decodes key's value into out. ok is false when the setting is
// missing or holds no value.
func (s *Service) Value(ctx context.Context, key string, out any) (ok bool, err error) {
	set, err := s.Get(ctx, key)
	if err != nil {
		if e, isAPI := err.(*api.Error); isAPI && e.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	if len(set.Value) == 0 {
		return false, nil
	}
	return true, json.Unmarshal(set.Value, out)
}

// All returns every setting in key order.
func (s *Service) All(ctx context.Context) ([]Setting, error) {
	entries, err := s.store.List(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]Setting, 0, len(entries))
	for _, e := range entries {
		var set Setting
		if err := json.Unmarshal(e.Value, &set); err != nil {
			return nil, fmt.Errorf("setting %q: %w", e.Key, err)
		}
		set.Key = e.Key
		out = append(out, set)
	}
	return out, nil
}

func (s *Service) toSetting(key string, in Input) Setting {
	md := &Metadata{UpdatedAt: s.now().UTC().Format("2006-01-02T15:04:05.000Z")}
	if in.Metadata != nil {
		md.Description = in.Metadata.Description
	}
	return Setting{Key: key, Value: in.Value, Metadata: md}
}

// Create writes a new setting; a key that already exists is a 409 and is
// left as it was. Upsert overwrites instead.
func (s *Service) Create(ctx context.Context, key string, in Input) (Setting, error) {
	set := s.toSetting(key, in)
	added, err := s.store.Add(ctx, key, set, 0)
	if err != nil {
		return Setting{}, err
	}
	if !added {
		return Setting{}, api.Conflict(fmt.Sprintf("App Setting '%s' already exists", key))
	}
	s.log.InfoContext(ctx, "App setting created", "key", key)
	return set, nil
}

// Upsert creates or overwrites key's setting.
func (s *Service) Upsert(ctx context.Context, key string, in Input) (Setting, error) {
	set := s.toSetting(key, in)
	if err := s.store.Set(ctx, key, set, 0); err != nil {
		return Setting{}, err
	}
	s.log.InfoContext(ctx, "App setting updated", "key", key)
	return set, nil
}

// Delete removes key's setting, or returns a 404 *api.Error.
func (s *Service) Delete(ctx context.Context, key string) error {
	deleted, err := s.store.Delete(ctx, key)
	if err != nil {
		return err
	}
	if !deleted {
		return notFound(key)
	}
	s.log.InfoContext(ctx, "App setting deleted", "key", key)
	return nil
}

// Register mounts the routes on rt (mount it behind the session guard,
// as groot does: rt.Group("/api/v1", svc.RequireSession)).
func (s *Service) Register(rt *api.Router) {
	g := rt.Group("/settings")
	g.Get("/", func(w http.ResponseWriter, r *http.Request) error {
		all, err := s.All(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, all)
	})
	g.Post("/", func(w http.ResponseWriter, r *http.Request) error {
		key, in, err := parseBody(r, true)
		if err != nil {
			return err
		}
		set, err := s.Create(r.Context(), key, in)
		if err != nil {
			return err
		}
		return api.Created(w, set)
	})
	g.Get("/{key}", func(w http.ResponseWriter, r *http.Request) error {
		set, err := s.Get(r.Context(), r.PathValue("key"))
		if err != nil {
			return err
		}
		return api.Send(w, set)
	})
	g.Put("/{key}", func(w http.ResponseWriter, r *http.Request) error {
		_, in, err := parseBody(r, false)
		if err != nil {
			return err
		}
		set, err := s.Upsert(r.Context(), r.PathValue("key"), in)
		if err != nil {
			return err
		}
		return api.Send(w, set)
	})
	g.Delete("/{key}", func(w http.ResponseWriter, r *http.Request) error {
		if err := s.Delete(r.Context(), r.PathValue("key")); err != nil {
			return err
		}
		return api.NoContent(w)
	})
}

// parseBody validates a settings body as groot's zod schemas do: unknown
// fields are dropped, an unparseable body is "Invalid JSON body", and
// field problems are "Validation failed" with details keyed by field path.
func parseBody(r *http.Request, withKey bool) (string, Input, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, api.MaxBodyBytes+1))
	if err != nil {
		return "", Input{}, api.BadRequest("Could not read the request body")
	}
	if len(raw) > api.MaxBodyBytes {
		return "", Input{}, api.NewError(http.StatusRequestEntityTooLarge, api.CodePayloadTooLarge, api.ErrBodyTooLarge.Error())
	}
	var parsed any = map[string]any{}
	if strings.TrimSpace(string(raw)) != "" {
		if json.Unmarshal(raw, &parsed) != nil {
			return "", Input{}, api.NewError(http.StatusBadRequest, api.CodeValidation, "Invalid JSON body")
		}
	}
	body, isObj := parsed.(map[string]any)
	if !isObj {
		return "", Input{}, api.Invalid("global", expected("object", parsed, true))
	}
	details := api.Fields{}
	var in Input
	if _, ok := body["value"]; ok {
		var rawFields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rawFields)
		in.Value = rawFields["value"]
	}
	if md, ok := body["metadata"]; ok {
		obj, isObj := md.(map[string]any)
		if !isObj {
			details["metadata"] = []string{expected("object", md, true)}
		} else {
			in.Metadata = &InputMetadata{}
			if d, has := obj["description"]; has {
				if str, isStr := d.(string); isStr {
					in.Metadata.Description = &str
				} else {
					details["metadata.description"] = []string{expected("string", d, true)}
				}
			}
		}
	}
	var key string
	if withKey {
		k, present := body["key"]
		str, isStr := k.(string)
		switch {
		case !isStr:
			details["key"] = []string{expected("string", k, present)}
		case strings.TrimSpace(str) == "":
			details["key"] = []string{"Key is required"}
		default:
			key = strings.TrimSpace(str)
		}
	}
	if len(details) > 0 {
		return "", Input{}, details.Err()
	}
	return key, in, nil
}

// expected is zod 4's type-mismatch message for a decoded JSON value
// (present false: the field was missing).
func expected(want string, v any, present bool) string {
	got := "object"
	switch v.(type) {
	case nil:
		got = "null"
		if !present {
			got = "undefined"
		}
	case string:
		got = "string"
	case float64:
		got = "number"
	case bool:
		got = "boolean"
	case []any:
		got = "array"
	}
	return fmt.Sprintf("Invalid input: expected %s, received %s", want, got)
}
