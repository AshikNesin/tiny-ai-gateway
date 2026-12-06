package upstream

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

// Timeout causes. They are attached to the request context with
// context.WithCancelCause, so whoever sees the cancellation can tell which
// limit fired.
var (
	ErrHeaderTimeout = errors.New("upstream sent no response headers in time")
	ErrIdleTimeout   = errors.New("upstream stream went idle")
	ErrTotalTimeout  = errors.New("upstream request exceeded total timeout")
)

// Do sends req and arms three timers:
//
//   - headers: from send until response headers arrive
//   - idle:    between two reads of the body; reset on every read
//   - total:   the whole exchange
//
// Each timer cancels the request context with its own cause. The returned
// response body must be closed; closing it stops the timers.
func Do(ctx context.Context, c *http.Client, req *http.Request, t config.Timeouts) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	w := &watch{cancel: cancel, idle: t.Idle}
	if t.Total > 0 {
		w.total = time.AfterFunc(t.Total, func() { cancel(ErrTotalTimeout) })
	}
	var hdr *time.Timer
	if t.Headers > 0 {
		hdr = time.AfterFunc(t.Headers, func() { cancel(ErrHeaderTimeout) })
	}
	resp, err := c.Do(req.WithContext(ctx))
	if hdr != nil {
		hdr.Stop()
	}
	if err != nil {
		w.stop()
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			return nil, cause
		}
		return nil, err
	}
	if t.Idle > 0 {
		w.idleT = time.AfterFunc(t.Idle, func() { cancel(ErrIdleTimeout) })
	}
	resp.Body = &watchedBody{rc: resp.Body, w: w, ctx: ctx}
	return resp, nil
}

type watch struct {
	cancel context.CancelCauseFunc
	idle   time.Duration
	idleT  *time.Timer
	total  *time.Timer
	once   sync.Once
}

func (w *watch) stop() {
	w.once.Do(func() {
		if w.idleT != nil {
			w.idleT.Stop()
		}
		if w.total != nil {
			w.total.Stop()
		}
		w.cancel(context.Canceled)
	})
}

type watchedBody struct {
	rc  io.ReadCloser
	w   *watch
	ctx context.Context
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 && b.w.idleT != nil {
		b.w.idleT.Reset(b.w.idle)
	}
	if err != nil && err != io.EOF {
		if cause := context.Cause(b.ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		}
	}
	return n, err
}

func (b *watchedBody) Close() error {
	err := b.rc.Close()
	b.w.stop()
	return err
}

// Classify maps a transport error to an error class (learn/07-reliability.md).
func Classify(err error) schema.ErrClass {
	switch {
	case err == nil:
		return schema.ClassUnknown
	case errors.Is(err, ErrHeaderTimeout), errors.Is(err, ErrIdleTimeout), errors.Is(err, ErrTotalTimeout):
		return schema.ClassTimeout
	case errors.Is(err, context.Canceled):
		return schema.ClassCanceled
	case errors.Is(err, ErrBlockedAddress):
		return schema.ClassBadRequest
	case errors.Is(err, io.ErrUnexpectedEOF):
		return schema.ClassTruncated
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return schema.ClassConnect
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return schema.ClassConnect
	}
	return schema.ClassUnavailable
}
