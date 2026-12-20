package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
)

// HandlerFunc is a handler that returns its error instead of writing it.
// Handle writes the envelope for a returned error.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Middleware wraps a HandlerFunc.
type Middleware func(HandlerFunc) HandlerFunc

// Handle adapts h to http.Handler: a returned error becomes the error
// envelope, and a panic a 500.
func Handle(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				WriteError(w, r, Internal(fmt.Errorf("panic: %v\n%s", v, debug.Stack())))
			}
		}()
		if err := h(w, r); err != nil {
			WriteError(w, r, err)
		}
	})
}

// Router registers HandlerFuncs on an http.ServeMux under a path prefix,
// with middleware. Group derives a router with more prefix and
// middleware; both share the mux.
type Router struct {
	mux    *http.ServeMux
	prefix string
	mw     []Middleware
}

// NewRouter returns a Router over mux.
func NewRouter(mux *http.ServeMux) *Router { return &Router{mux: mux} }

// Mux returns the underlying ServeMux.
func (rt *Router) Mux() *http.ServeMux { return rt.mux }

// Prefix returns the router's path prefix.
func (rt *Router) Prefix() string { return rt.prefix }

// Group returns a router for prefix (appended to this one's) that runs mw
// after this router's middleware.
func (rt *Router) Group(prefix string, mw ...Middleware) *Router {
	all := append(append([]Middleware{}, rt.mw...), mw...)
	return &Router{mux: rt.mux, prefix: rt.prefix + prefix, mw: all}
}

// Use adds middleware to this router (and groups made after).
func (rt *Router) Use(mw ...Middleware) { rt.mw = append(rt.mw, mw...) }

// Handle registers h for "METHOD /path" (the path is relative to the
// prefix) with extra per-route middleware.
func (rt *Router) Handle(pattern string, h HandlerFunc, mw ...Middleware) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		method, path = "", pattern
	}
	full := rt.prefix + path
	if strings.HasSuffix(full, "/") && len(full) > 1 && path == "/" {
		full = strings.TrimSuffix(full, "/")
	}
	if method != "" {
		full = method + " " + full
	}
	all := append(append([]Middleware{}, rt.mw...), mw...)
	for i := len(all) - 1; i >= 0; i-- {
		h = all[i](h)
	}
	rt.mux.Handle(full, Handle(h))
}

// Get, Post, Put, Patch and Delete are Handle with the method.
func (rt *Router) Get(p string, h HandlerFunc, mw ...Middleware)  { rt.Handle("GET "+p, h, mw...) }
func (rt *Router) Post(p string, h HandlerFunc, mw ...Middleware) { rt.Handle("POST "+p, h, mw...) }
func (rt *Router) Put(p string, h HandlerFunc, mw ...Middleware)  { rt.Handle("PUT "+p, h, mw...) }
func (rt *Router) Patch(p string, h HandlerFunc, mw ...Middleware) {
	rt.Handle("PATCH "+p, h, mw...)
}
func (rt *Router) Delete(p string, h HandlerFunc, mw ...Middleware) {
	rt.Handle("DELETE "+p, h, mw...)
}

// Created writes a 201 success envelope.
func Created(w http.ResponseWriter, data any) error { OK(w, http.StatusCreated, data); return nil }

// Send writes a 200 success envelope and returns nil, for `return api.Send(w, v)`.
func Send(w http.ResponseWriter, data any) error { OK(w, http.StatusOK, data); return nil }

// NoContent writes 204.
func NoContent(w http.ResponseWriter) error { w.WriteHeader(http.StatusNoContent); return nil }

// Validator is implemented by request bodies that check themselves.
// Return a Fields error (or any *Error) for groot's 400 shape.
type Validator interface{ Validate() error }

// Fields collects per-field validation messages, groot's parseBody shape:
// 400 VALIDATION_ERROR "Validation failed", details {"title": ["Title is required"]}.
type Fields map[string][]string

// Add records msg against field ("global" for the body as a whole).
func (f Fields) Add(field, msg string) { f[field] = append(f[field], msg) }

// Err is the 400 when any field failed, else nil.
func (f Fields) Err() error {
	if len(f) == 0 {
		return nil
	}
	return Validation("Validation failed", map[string][]string(f))
}

// Invalid is a one-field validation error.
func Invalid(field, msg string) error { return Fields{field: {msg}}.Err() }

// Parse reads the JSON body into out as groot's parseBody does: an empty
// body is {}, unknown fields are ignored, broken JSON is 400 "Invalid JSON
// body", a wrongly typed field is a field error, and when out is a
// Validator its Validate runs. Bodies over MaxBodyBytes are 413.
func Parse(r *http.Request, out any) error {
	if r.Body == nil {
		return validate(out)
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	var tooBig *http.MaxBytesError
	if len(raw) > MaxBodyBytes || errors.As(err, &tooBig) {
		return NewError(http.StatusRequestEntityTooLarge, CodePayloadTooLarge, ErrBodyTooLarge.Error())
	}
	if err != nil {
		return BadRequest("Could not read the request body")
	}
	if strings.TrimSpace(string(raw)) != "" {
		if err := json.Unmarshal(raw, out); err != nil {
			var typeErr *json.UnmarshalTypeError
			if errors.As(err, &typeErr) && typeErr.Field != "" {
				return Invalid(typeErr.Field, "Invalid input: expected "+jsonKind(typeErr.Type.Kind().String())+", received "+typeErr.Value)
			}
			return Validation("Invalid JSON body", nil)
		}
	}
	return validate(out)
}

func jsonKind(k string) string {
	switch {
	case k == "string":
		return "string"
	case k == "bool":
		return "boolean"
	case strings.HasPrefix(k, "int"), strings.HasPrefix(k, "uint"), strings.HasPrefix(k, "float"):
		return "number"
	case k == "slice", k == "array":
		return "array"
	}
	return "object"
}

func validate(out any) error {
	v, ok := out.(Validator)
	if !ok {
		return nil
	}
	err := v.Validate()
	if err == nil {
		return nil
	}
	if e, ok := err.(*Error); ok {
		return e
	}
	return Validation(err.Error(), nil)
}

// Recoverer logs a panic in a plain http.Handler and answers 500.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				slog.Error("panic", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
				WriteError(w, r, Internal(fmt.Errorf("panic: %v", v)))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
