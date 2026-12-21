// Package notify sends push notifications through Pushover (groot's
// packages/core/src/notification). It is off, and every send a logged
// no-op, unless both PUSHOVER_USER_KEY and PUSHOVER_API_TOKEN are set.
// It serves no routes.
package notification

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// PushoverURL is the Pushover messages endpoint.
const PushoverURL = "https://api.pushover.net/1/messages.json"

// Notification is one push message.
type Notification struct {
	Title   string
	Message string
	// Priority is Pushover's -2 (lowest) .. 2 (emergency); 0 by default.
	Priority int
	URL      string
	URLTitle string
}

// Options configures New. Every field is optional.
type Options struct {
	APIURL string       // default PushoverURL; tests point it at an httptest server
	Client *http.Client // default http.DefaultClient
	Logger *slog.Logger // default slog.Default()
}

// Notifier sends notifications with the Pushover keys from Env.
type Notifier struct {
	user, token string
	url         string
	client      *http.Client
	log         *slog.Logger
}

// New returns a Notifier for env's PushoverUser and PushoverToken.
func New(env config.Env, opts Options) *Notifier {
	if opts.APIURL == "" {
		opts.APIURL = PushoverURL
	}
	if opts.Client == nil {
		opts.Client = http.DefaultClient
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Notifier{user: env.PushoverUser, token: env.PushoverToken, url: opts.APIURL, client: opts.Client, log: opts.Logger}
}

// Enabled reports whether both Pushover keys are set.
func (n *Notifier) Enabled() bool { return n.user != "" && n.token != "" }

// Send posts the notification. sent is false, with no request made, when
// the keys are not configured; a non-2xx answer from Pushover is an error.
func (n *Notifier) Send(ctx context.Context, note Notification) (sent bool, err error) {
	if !n.Enabled() {
		n.log.DebugContext(ctx, "Pushover keys not configured, skipping push notification")
		return false, nil
	}
	form := url.Values{
		"token":    {n.token},
		"user":     {n.user},
		"title":    {note.Title},
		"message":  {note.Message},
		"priority": {strconv.Itoa(note.Priority)},
	}
	if note.URL != "" {
		form.Set("url", note.URL)
	}
	if note.URLTitle != "" {
		form.Set("url_title", note.URLTitle)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, strings.NewReader(form.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := n.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("pushover request: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return false, fmt.Errorf("Pushover request failed with status %d", res.StatusCode)
	}
	return true, nil
}

// SendServerStartup sends groot's "Server started" ping.
func (n *Notifier) SendServerStartup(ctx context.Context, port int, mode string) error {
	_, err := n.Send(ctx, Notification{
		Title:   "Server started",
		Message: fmt.Sprintf("Server is running on port %d in %s mode", port, mode),
	})
	return err
}
