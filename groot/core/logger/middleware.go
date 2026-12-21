package logger

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
)

// clientRequestID is a request id a client may supply: letters, digits,
// "-" and "_", at most 64. Anything else is replaced by a fresh id, since
// the id is written to logs and echoed as a header.
var clientRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// MiddlewareOptions configures Middleware. Every field is optional.
type MiddlewareOptions struct {
	Logger         *slog.Logger     // default slog.Default()
	TrustedProxies []netip.Prefix   // for the ip field (api.ClientAddress)
	Now            func() time.Time // default time.Now
	NewID          func() string    // default a random UUID v4
}

// Middleware is groot's request-logger middleware, as an http.Handler
// wrapper (groot/core/server's Wrap). It takes the X-Request-Id header when it
// is a short token (else makes a UUID), echoes it as X-Request-Id, opens
// the request context (WithRequest) with the fields reqId, method, url,
// userAgent and ip, and logs one line per request:
//
//	{"reqId":…, "statusCode":404, "duration":"3ms", "msg":"GET /api/v1/x → 404 in 3ms"}
//
// at error for a 5xx, warn for a 4xx and info otherwise. The per-request
// fields reach records logged with r.Context() when the logger's handler
// is a *Handler.
func Middleware(opts MiddlewareOptions) func(http.Handler) http.Handler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.NewID == nil {
		opts.NewID = newUUID
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log := opts.Logger
			if log == nil {
				log = slog.Default()
			}
			id := r.Header.Get("X-Request-Id")
			if !clientRequestID.MatchString(id) {
				id = opts.NewID()
			}
			start := opts.Now()
			ctx, _ := WithRequest(r.Context(), id, start,
				slog.String("reqId", id),
				slog.String("method", r.Method),
				slog.String("url", r.URL.Path),
				slog.String("userAgent", r.UserAgent()),
				slog.String("ip", api.ClientAddress(r, opts.TrustedProxies)),
			)
			w.Header().Set("X-Request-Id", id)
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r.WithContext(ctx))

			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			ms := opts.Now().Sub(start).Milliseconds()
			level := slog.LevelInfo
			switch {
			case status >= 500:
				level = slog.LevelError
			case status >= 400:
				level = slog.LevelWarn
			}
			log.LogAttrs(ctx, level, fmt.Sprintf("%s %s → %d in %dms", r.Method, r.URL.Path, status, ms),
				slog.Int("statusCode", status), slog.String("duration", fmt.Sprintf("%dms", ms)))
		})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Flush passes through to a flushing writer (server-sent events).
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		if s.status == 0 {
			s.status = http.StatusOK
		}
		f.Flush()
	}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
