// Command tiny-ai-gateway runs the gateway and manages its keys and
// configuration. Run it with no arguments, or `help`, to see the commands
// (usage below). Every flag can also be set with an environment variable:
// -config is TINY_AIGW_CONFIG, -db is TINY_AIGW_DB, and so on. See
// learn/01-http-and-proxies.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
	"github.com/ashiknesin/tiny-ai-gateway/internal/reliability"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
	"github.com/ashiknesin/tiny-ai-gateway/internal/server"
	"github.com/ashiknesin/tiny-ai-gateway/internal/upstream"
	"github.com/ashiknesin/tiny-ai-gateway/internal/usage"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const helpText = `tiny-ai-gateway: a self-hosted AI gateway.

Usage:
  tiny-ai-gateway serve                      run the gateway (the default)
  tiny-ai-gateway check                      validate the stored configuration and exit
  tiny-ai-gateway config export              print the configuration as YAML
  tiny-ai-gateway config import [-replace] FILE
                                             load a YAML configuration into the database
  tiny-ai-gateway keys create -name NAME     create a virtual key (see keys create -h)
  tiny-ai-gateway keys list [-json]          list keys
  tiny-ai-gateway keys revoke ID             revoke a key
  tiny-ai-gateway keys bodies ID on|off      store a key's request and response bodies
  tiny-ai-gateway version                    print the version

Every command takes -db (TINY_AIGW_DB, default data/gateway.db). Add -h to a
command for its flags, e.g. tiny-ai-gateway serve -h.

serve needs TINY_AIGW_SECRET_KEY set; the admin page is then at
http://localhost:8080/admin/.
`

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	} else if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		cmd = "help"
	}
	var err error
	switch cmd {
	case "help":
		fmt.Print(helpText)
	case "serve":
		err = serve(args)
	case "check":
		err = check(args)
	case "keys":
		err = keys(args)
	case "config":
		err = configCmd(args)
	case "version":
		fmt.Println(version)
	default:
		err = fmt.Errorf("unknown command %q; run `tiny-ai-gateway help` for the list", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// env returns the environment value for a flag, or def.
func env(name, def string) string {
	if v := os.Getenv("TINY_AIGW_" + name); v != "" {
		return v
	}
	return def
}

// envDuration is env for a duration flag. A value that does not parse
// falls back to def, and flag parsing reports nothing; so it is logged.
func envDuration(name string, def time.Duration) time.Duration {
	v := os.Getenv("TINY_AIGW_" + name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		slog.Warn("ignoring TINY_AIGW_"+name, "value", v, "err", err)
		return def
	}
	return d
}

type common struct {
	config, db *string
}

func commonFlags(fs *flag.FlagSet) common {
	return common{
		config: fs.String("config", env("CONFIG", "gateway.yaml"), "YAML file imported into an empty database on first start (TINY_AIGW_CONFIG)"),
		db:     fs.String("db", env("DB", "data/gateway.db"), "SQLite database (TINY_AIGW_DB)"),
	}
}

func openDB(path string) (*db.DB, error) {
	if i := strings.LastIndex(path, "/"); i > 0 {
		if err := os.MkdirAll(path[:i], 0o700); err != nil {
			return nil, err
		}
	}
	return db.Open(path)
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	c := commonFlags(fs)
	addr := fs.String("addr", env("ADDR", ":8080"), "listen address; the admin page is at /admin/ (TINY_AIGW_ADDR)")
	logRequests := fs.Bool("log-requests", env("LOG_REQUESTS", "true") == "true", "print one JSON line per request (TINY_AIGW_LOG_REQUESTS)")
	pricesEvery := fs.Duration("pricing-refresh", envDuration("PRICING_REFRESH", 0),
		"download fresh list prices this often, e.g. 24h; 0 = use the prices built into the binary (TINY_AIGW_PRICING_REFRESH)")
	pricesURL := fs.String("pricing-url", env("PRICING_URL", pricing.DefaultURL), "where -pricing-refresh downloads prices from (TINY_AIGW_PRICING_URL)")
	fs.Parse(args)
	if err := secret.RequireMasterKey(); err != nil {
		return err
	}
	token := os.Getenv("TINY_AIGW_ADMIN_TOKEN")

	d, err := openDB(*c.db)
	if err != nil {
		return err
	}
	defer d.Close()
	pool := upstream.NewPool()
	st, err := server.NewState(*c.config, d, pool)
	if err != nil {
		return err
	}
	lim := limits.NewRegistry()
	recOpts := usage.Options{DB: d, Limits: lim}
	if *logRequests {
		recOpts.Log = os.Stdout
	}
	rec := usage.New(recOpts)
	if err := rec.LoadSpend(usage.Month(time.Now())); err != nil {
		return err
	}

	// Bind the port before saying "started", so a port in use is the
	// only message, not a success followed by a failure.
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bg, cancelBG := context.WithCancel(context.Background())
	go rec.Run(bg)
	go st.Watch(ctx)
	go prune(ctx, d, st)
	prices := pricing.NewCatalog()
	if *pricesEvery > 0 {
		go prices.Refresh(ctx, *pricesURL, *pricesEvery)
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := st.Reload(); err != nil {
				slog.Error("reload on SIGHUP failed; keeping the previous config", "err", err)
			} else {
				slog.Info("config reloaded on SIGHUP")
			}
		}
	}()

	// No WriteTimeout: it would cut long streams. Per-write deadlines are
	// set while streaming instead (learn/03-streaming-and-sse.md).
	// One server for everything; the admin side is under /admin/ (ADR-0026).
	srv := &http.Server{Addr: *addr, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
	s := server.New(server.Options{State: st, DB: d, Limits: lim, Health: &reliability.Registry{}, Recorder: rec,
		Prices: prices, AdminToken: token, Version: version})
	srv.Handler = s.Handler()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	if token == "" {
		slog.Warn("TINY_AIGW_ADMIN_TOKEN is not set: the admin API only answers requests from this machine")
	}
	slog.Info("tiny-ai-gateway started", "version", version, "addr", *addr, "db", *c.db)
	slog.Info("admin page: " + localURL(ln.Addr()) + "admin/")
	if len(st.Load().Providers) == 0 {
		slog.Warn("no providers yet: set ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY or OPENROUTER_API_KEY, or add one on the admin page")
	}

	select {
	case err := <-errc:
		stop()
		cancelBG()
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down: waiting for requests in progress (up to 60s)")
	sctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	srv.Shutdown(sctx)
	cancelBG() // the recorder drains its queue, then returns
	rec.Wait()
	slog.Info("stopped")
	return nil
}

// localURL turns a listener's address into a URL to open in a browser.
func localURL(a net.Addr) string { return baseURL(a.String()) }

// baseURL turns a listen address into a URL to open in a browser: an
// unspecified host (":8080", "0.0.0.0:8080") becomes localhost.
func baseURL(addr string) string {
	host, port, _ := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

// prune deletes request rows and stored bodies older than their retention
// periods, hourly. Bodies are pruned hourly rather than daily so that a
// short retention (a day) is kept to within the hour.
func prune(ctx context.Context, d *db.DB, st *server.State) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		def := st.Load().Defaults
		if rows, bodies, err := d.Prune(time.Now(), def.RetentionDays, def.BodyRetentionDays); err != nil {
			slog.Error("prune old requests", "err", err)
		} else if rows+bodies > 0 {
			slog.Info("pruned old requests", "rows", rows, "bodies", bodies)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func check(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	c := commonFlags(fs)
	fs.Parse(args)
	d, err := openDB(*c.db)
	if err != nil {
		return err
	}
	defer d.Close()
	f, info, err := config.Load(d)
	if err != nil {
		return err
	}
	if info.Version == 0 {
		fmt.Println("nothing configured yet: using providers from environment variables only")
	}
	s, err := config.Compile(d, f, nil)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(s.Providers))
	for n := range s.Providers {
		names = append(names, n)
	}
	slices.Sort(names)
	fmt.Printf("ok: version %d, providers %v, %d models, %d routes\n", info.Version, names, len(s.ModelNames), len(s.RouteNames))
	return nil
}

// configCmd moves the configuration in and out of the database as YAML.
// A running gateway notices an import within about a second.
func configCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: config export | config import [-replace] FILE")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("config "+sub, flag.ExitOnError)
	c := commonFlags(fs)
	replace := fs.Bool("replace", false, "import: replace a configuration that already exists")
	fs.Parse(args)
	d, err := openDB(*c.db)
	if err != nil {
		return err
	}
	defer d.Close()
	switch sub {
	case "export":
		f, _, err := config.Load(d)
		if err != nil {
			return err
		}
		b, err := config.Export(f)
		if err == nil {
			_, err = os.Stdout.Write(b)
		}
		return err
	case "import":
		if fs.NArg() != 1 {
			return errors.New("usage: config import [-replace] FILE")
		}
		b, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return err
		}
		nv, err := config.Import(d, b, *replace, fs.Arg(0))
		if err != nil {
			return err
		}
		fmt.Printf("imported %s as version %d (a running gateway picks it up within a second)\n", fs.Arg(0), nv)
		return nil
	}
	return fmt.Errorf("unknown config command %q (export, import)", sub)
}

func keys(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: keys create|list|revoke|bodies")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("keys "+sub, flag.ExitOnError)
	c := commonFlags(fs)
	switch sub {
	case "create":
		name := fs.String("name", "", "a label for the key (required)")
		models := fs.String("models", "", "comma-separated models or routes the key may use (empty = all)")
		rpm := fs.Int64("rpm", 0, "requests per minute (0 = gateway default)")
		tpm := fs.Int64("tpm", 0, "tokens per minute (0 = gateway default)")
		conc := fs.Int64("concurrency", 0, "concurrent requests (0 = gateway default)")
		budget := fs.Float64("budget", 0, "USD per calendar month (0 = no budget)")
		days := fs.Int("expires-days", 0, "expire after this many days (0 = never)")
		bodies := fs.Bool("log-bodies", false, "store this key's request and response bodies (ADR-0028)")
		fs.Parse(args)
		d, err := openDB(*c.db)
		if err != nil {
			return err
		}
		defer d.Close()
		in := auth.CreateRequest{Name: *name, ExpiresInDays: *days, LogBodies: *bodies}
		if *models != "" {
			for _, m := range strings.Split(*models, ",") {
				in.Models = append(in.Models, strings.TrimSpace(m))
			}
		}
		in.RPM, in.TPM, in.MaxConcurrency = nonZero(*rpm), nonZero(*tpm), nonZero(*conc)
		if *budget > 0 {
			in.BudgetUSDMonth = budget
		}
		// Check the allowlist against the stored configuration, as the admin
		// page does; a config that does not build skips the check.
		var snap *config.Snapshot
		if f, _, err := config.Load(d); err == nil {
			snap, _ = config.Compile(d, f, nil)
		}
		full, rec, err := auth.Create(d, snap, in)
		if err != nil {
			return err
		}
		fmt.Printf("Created key %s (%s). Store it now; it cannot be shown again:\n\n  %s\n\n", rec.ID, rec.Name, full)
		base := baseURL(env("ADDR", ":8080"))
		fmt.Printf("Use it as the API key, with base URL %sv1 (OpenAI SDKs)\n", base)
		fmt.Printf("or %s (Anthropic SDKs, Claude Code: ANTHROPIC_BASE_URL).\n", strings.TrimSuffix(base, "/"))
		fmt.Println("A running gateway accepts it within about a second.")
		return nil
	case "list":
		asJSON := fs.Bool("json", false, "print JSON")
		fs.Parse(args)
		d, err := openDB(*c.db)
		if err != nil {
			return err
		}
		defer d.Close()
		ks, err := d.ListKeys()
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(ks)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tMODELS\tCREATED\tSTATUS")
		for _, k := range ks {
			m := strings.Join(k.Models, ",")
			if m == "" {
				m = "all"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, m, k.CreatedAt.Format("2006-01-02"), k.Status(time.Now()))
		}
		return tw.Flush()
	case "revoke":
		fs.Parse(args)
		if fs.NArg() != 1 {
			return errors.New("usage: keys revoke <id>")
		}
		d, err := openDB(*c.db)
		if err != nil {
			return err
		}
		defer d.Close()
		if err := d.RevokeKey(fs.Arg(0)); err != nil {
			return err
		}
		fmt.Println("revoked", fs.Arg(0), "(a running gateway notices within about a second)")
		return nil
	case "bodies":
		fs.Parse(args)
		if fs.NArg() != 2 || (fs.Arg(1) != "on" && fs.Arg(1) != "off") {
			return errors.New("usage: keys bodies <id> on|off")
		}
		d, err := openDB(*c.db)
		if err != nil {
			return err
		}
		defer d.Close()
		if err := d.SetLogBodies(fs.Arg(0), fs.Arg(1) == "on"); err != nil {
			return err
		}
		fmt.Println("body storage", fs.Arg(1), "for", fs.Arg(0), "(a running gateway notices within about a second)")
		return nil
	}
	return fmt.Errorf("unknown keys command %q (create, list, revoke, bodies)", sub)
}

func nonZero(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}
