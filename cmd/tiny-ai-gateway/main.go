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
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/gateway"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const helpText = `tiny-ai-gateway: a self-hosted AI gateway.

Usage:
  tiny-ai-gateway serve                      run the gateway (the default)
  tiny-ai-gateway check                      validate the configuration and exit
  tiny-ai-gateway config export              print the stored configuration as YAML
  tiny-ai-gateway config import [-replace] FILE
                                             load a YAML configuration into the database
  tiny-ai-gateway keys create -name NAME     create a virtual key
  tiny-ai-gateway keys list [-json]          list keys
  tiny-ai-gateway keys revoke ID             revoke a key (ID or the full tgw_ key)
  tiny-ai-gateway keys bodies ID on|off      store a key's request and response bodies
  tiny-ai-gateway workers create -name NAME  create a token for tiny-ai-worker
  tiny-ai-gateway workers list [-json]       list worker tokens
  tiny-ai-gateway workers revoke ID          revoke a worker token
  tiny-ai-gateway version                    print the version

Run tiny-ai-gateway help COMMAND (e.g. help keys create) for its flags.
Flags may go before or after other arguments. Every command takes
-db (TINY_AIGW_DB, default data/gateway.db); only serve creates it.

Environment:
  TINY_AIGW_SECRET_KEY   required by serve: encrypts provider keys pasted on
                         the admin page. Make one: openssl rand -base64 32
  TINY_AIGW_ADMIN_TOKEN  password for the admin page at /backstage/. Without it the
                         admin page answers only on this machine (localhost), so
                         set it when the gateway runs in Docker or on a server.
  ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
                         each one set turns that provider on

In Docker:
  docker run -p 8080:8080 -v aigw:/data \
    -e TINY_AIGW_SECRET_KEY=... -e TINY_AIGW_ADMIN_TOKEN=... \
    -e ANTHROPIC_API_KEY=... tiny-ai-gateway
  then open http://localhost:8080/backstage/ and sign in with the admin token.
`

// errHelp means a usage text was printed on request; errFlags, that the
// flag package already printed a flag error. Neither is printed again.
var errHelp, errFlags = errors.New("help shown"), errors.New("bad flags")

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && (!strings.HasPrefix(args[0], "-") || isHelp(args[0]) || isVersion(args[0])) {
		cmd, args = args[0], args[1:]
	}
	err := run(cmd, args)
	switch {
	case err == nil, errors.Is(err, errHelp):
	case errors.Is(err, errFlags):
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func isHelp(s string) bool { return s == "help" || s == "-h" || s == "-help" || s == "--help" }
func isVersion(s string) bool {
	return s == "version" || s == "-v" || s == "-version" || s == "--version"
}

func run(cmd string, args []string) error {
	switch {
	case isHelp(cmd):
		if len(args) > 0 { // help keys create == keys create -h
			return run(args[0], append(args[1:], "-h"))
		}
		fmt.Print(helpText)
		return nil
	case isVersion(cmd):
		fmt.Println(version)
		return nil
	case cmd == "serve":
		return serve(args)
	case cmd == "check":
		return check(args)
	case cmd == "keys":
		return keys(args)
	case cmd == "workers":
		return workers(args)
	case cmd == "config":
		return configCmd(args)
	}
	return fmt.Errorf("unknown command %q; run `tiny-ai-gateway help` for the list", cmd)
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

// envBool is env for a boolean flag: 1, t, true, 0, f, false and so on.
func envBool(name string, def bool) bool {
	v := os.Getenv("TINY_AIGW_" + name)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		slog.Warn("ignoring TINY_AIGW_"+name+": want true or false", "value", v)
		return def
	}
	return b
}

// newFlags makes a flag set whose -h prints "Usage: tiny-ai-gateway
// <usage>" and the flags.
func newFlags(name, usage string) *flag.FlagSet {
	fl := flag.NewFlagSet(name, flag.ContinueOnError)
	fl.Usage = func() {
		fmt.Fprintf(fl.Output(), "Usage: tiny-ai-gateway %s\n", usage)
		n := 0
		fl.VisitAll(func(*flag.Flag) { n++ })
		if n > 0 {
			fmt.Fprintln(fl.Output(), "\nFlags:")
			fl.PrintDefaults()
		}
	}
	return fl
}

// parse parses flags wherever they appear and returns the other
// arguments in order. flag.Parse alone stops at the first argument that
// is not a flag, so `keys revoke ID -db x` would treat -db as an argument.
func parse(fl *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fl.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil, errHelp
		} else if err != nil {
			return nil, errFlags
		}
		if fl.NArg() == 0 {
			return rest, nil
		}
		rest = append(rest, fl.Arg(0))
		args = fl.Args()[1:]
	}
}

func dbFlag(fl *flag.FlagSet) *string {
	return fl.String("db", env("DB", "data/gateway.db"), "SQLite database (TINY_AIGW_DB)")
}

func configFlag(fl *flag.FlagSet) *string {
	return fl.String("config", env("CONFIG", "gateway.yaml"), "YAML file imported into an empty database on first start (TINY_AIGW_CONFIG)")
}

// createDB opens the database, creating it and its directory if needed.
// Only serve does this.
func createDB(path string) (*store.DB, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	d, err := store.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	return d, nil
}

// openDB opens an existing database. A management command never creates
// one: a typo in -db would otherwise make an empty database and print
// nothing wrong.
func openDB(path string) (*store.DB, error) {
	if !dbExists(path) {
		return nil, fmt.Errorf("no database at %s (start the gateway once, or pass -db)", path)
	}
	return createDB(path)
}

// removeDB deletes a database file and SQLite's side files.
func removeDB(path string) {
	file, _, _ := strings.Cut(path, "?")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(file + suffix)
	}
}

func dbExists(path string) bool {
	file, _, _ := strings.Cut(path, "?") // db.Open accepts DSN options after "?"
	_, err := os.Stat(file)
	return err == nil
}

func serve(args []string) error {
	fl := newFlags("serve", "serve [flags]")
	cfgPath, dbPath := configFlag(fl), dbFlag(fl)
	addr := fl.String("addr", env("ADDR", ":8080"), "listen address; the admin page is at /backstage/ (TINY_AIGW_ADDR)")
	logRequests := fl.Bool("log-requests", envBool("LOG_REQUESTS", true), "print one JSON line per request (TINY_AIGW_LOG_REQUESTS)")
	pricesEvery := fl.Duration("pricing-refresh", envDuration("PRICING_REFRESH", 0),
		"download fresh list prices this often, e.g. 24h; 0 = use the prices built into the binary (TINY_AIGW_PRICING_REFRESH)")
	pricesURL := fl.String("pricing-url", env("PRICING_URL", pricing.DefaultURL), "where -pricing-refresh downloads prices from (TINY_AIGW_PRICING_URL)")
	tsOn := fl.Bool("tailscale", envBool("TAILSCALE", false),
		"join your tailnet as its own machine and serve there too; the admin page's Settings > Tailnet can also turn it on (TINY_AIGW_TAILSCALE)")
	tsHost := fl.String("tailscale-hostname", env("TAILSCALE_HOSTNAME", "tiny-ai-gateway"), "the machine name on the tailnet (TINY_AIGW_TAILSCALE_HOSTNAME)")
	tsDir := fl.String("tailscale-dir", env("TAILSCALE_DIR", ""),
		"the tailnet node's state; default: a tailscale folder next to the database (TINY_AIGW_TAILSCALE_DIR)")
	tsExitNode := fl.String("tailscale-exit-node", env("TAILSCALE_EXIT_NODE", ""),
		"route outbound upstream LLM traffic through a Tailscale exit node (auto, hostname, MagicDNS name, IP, or node ID; falls back to direct if unavailable) (TINY_AIGW_TAILSCALE_EXIT_NODE)")
	rest, err := parse(fl, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("serve takes no arguments, got %q", rest)
	}
	token, err := checkSecrets()
	if err != nil {
		return err
	}

	fresh := !dbExists(*dbPath)
	d, err := createDB(*dbPath)
	if err != nil {
		return err
	}
	defer d.Close()
	if *tsDir == "" {
		file, _, _ := strings.Cut(*dbPath, "?")
		*tsDir = filepath.Join(filepath.Dir(file), "tailscale")
	}
	// The node serves the gateway's handler, which exists only once the
	// server is built: the indirection breaks the circle. Nothing reaches
	// it before s.Run turns the node on.
	var handler http.Handler
	node := tailnet.New(tailnet.Options{Hostname: *tsHost, Dir: *tsDir, AuthKey: os.Getenv("TS_AUTHKEY"),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) })})
	prices := pricing.NewCatalog()
	opts := gateway.Options{DB: d, ConfigFile: *cfgPath, Prices: prices, AdminToken: token, Version: version,
		Tailnet: node, TailnetForced: *tsOn, TailnetExitNodeForced: *tsExitNode}
	if *logRequests {
		opts.Log = os.Stdout
	}
	s, err := gateway.New(opts)
	if err != nil {
		if fresh {
			// Do not leave an empty database behind: the next start
			// would see it and no longer import the (fixed) file.
			d.Close()
			removeDB(*dbPath)
		}
		return err
	}
	handler = s.Handler()

	// Bind the port before saying "started", so a port in use is the
	// only message, not a success followed by a failure.
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("%w (another gateway running? use -addr or TINY_AIGW_ADDR)", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bg, cancelBG := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(bg); close(ran) }()
	if *pricesEvery > 0 {
		go prices.Refresh(ctx, *pricesURL, *pricesEvery)
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := s.Reload(); err != nil {
				slog.Error("reload on SIGHUP failed; keeping the previous config", "err", err)
			} else {
				slog.Info("config reloaded on SIGHUP")
			}
		}
	}()

	// No WriteTimeout: it would cut long streams. Per-write deadlines are
	// set while streaming instead (learn/03-streaming-and-sse.md).
	// One server for everything; the admin side is under /backstage/ (ADR-0026, ADR-0052).
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	abs, _ := filepath.Abs(*dbPath)
	slog.Info("tiny-ai-gateway started", "version", version, "addr", ln.Addr().String(), "db", abs)
	if p := providerSummary(s.Snapshot(), s.Config()); p != "" {
		slog.Info("providers: " + p)
	} else {
		slog.Warn("no providers yet: set ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY or OPENROUTER_API_KEY, or add one on the admin page")
	}
	admin := localURL(ln.Addr()) + "backstage/"
	if token != "" {
		slog.Info("admin page: " + admin + " (sign in with the value of TINY_AIGW_ADMIN_TOKEN)")
	} else {
		slog.Info("admin page: " + admin)
		slog.Warn("admin page open to localhost only; set TINY_AIGW_ADMIN_TOKEN to reach it from elsewhere (e.g. Docker)")
	}
	if *tsOn || s.Snapshot().Tailnet.Enabled {
		slog.Info("tailnet: starting the node", "hostname", *tsHost, "state", *tsDir)
	}
	if exitNode := strings.TrimSpace(*tsExitNode); exitNode != "" {
		slog.Info("tailnet: outbound exit node override active", "exit_node", exitNode)
	} else if exitNode := s.Snapshot().Tailnet.ExitNode; exitNode != "" {
		slog.Info("tailnet: outbound exit node configured", "exit_node", exitNode)
	}

	select {
	case err := <-errc:
		stop()
		node.Close()
		cancelBG()
		<-ran
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down: waiting for requests in progress (up to 60s)")
	sctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	srv.Shutdown(sctx)
	node.Close()
	cancelBG() // the request log drains its queue, then Run returns
	<-ran
	slog.Info("stopped")
	return nil
}

// checkSecrets refuses a missing or blank master key, warns about short
// secrets, and returns the admin token ("" when unset).
func checkSecrets() (string, error) {
	if err := gateway.RequireMasterKey(); err != nil {
		return "", err
	}
	mk := os.Getenv(gateway.MasterKeyEnv)
	if strings.TrimSpace(mk) == "" {
		return "", errors.New(gateway.MasterKeyEnv + " is blank; set it to a long random secret: openssl rand -base64 32")
	}
	if len(mk) < 16 {
		slog.Warn(gateway.MasterKeyEnv + " is shorter than 16 characters; use a long random secret (openssl rand -base64 32)")
	}
	token := strings.TrimSpace(os.Getenv("TINY_AIGW_ADMIN_TOKEN"))
	if token != "" && len(token) < 16 {
		slog.Warn("TINY_AIGW_ADMIN_TOKEN is shorter than 16 characters; anyone who can reach the port can guess a short one")
	}
	return token, nil
}

// providerSummary names the providers that are on, and where each came
// from: the stored configuration, or only an environment variable.
func providerSummary(s *gateway.Snapshot, f *gateway.File) string {
	configured := map[string]bool{}
	if f != nil {
		for _, p := range f.Providers {
			configured[p.Name] = true
		}
	}
	names := make([]string, 0, len(s.Providers))
	for n := range s.Providers {
		names = append(names, n)
	}
	slices.Sort(names)
	for i, n := range names {
		if configured[n] {
			names[i] += " (from config)"
		} else {
			names[i] += " (from environment)"
		}
	}
	return strings.Join(names, ", ")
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

// check validates what serve would run with, without changing anything:
// the config file if there is one, and the configuration stored in the
// database if there is one. The stored configuration wins at serve time;
// the file is only imported into an empty database.
func check(args []string) error {
	fl := newFlags("check", "check [-config FILE] [-db PATH]")
	cfgPath, dbPath := configFlag(fl), dbFlag(fl)
	rest, err := parse(fl, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("check takes no arguments (use -config FILE), got %q", rest)
	}

	var keys []store.KeyRecord
	stored, storedVersion := &gateway.File{}, int64(0)
	if dbExists(*dbPath) {
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		f, info, err := gateway.LoadConfig(d)
		if err != nil {
			return err
		}
		if keys, err = d.ListKeys(); err != nil {
			return err
		}
		stored, storedVersion = f, info.Version
	}

	effective, source := stored, "providers from the environment only (nothing configured yet)"
	if storedVersion > 0 {
		source = fmt.Sprintf("the configuration in %s (version %d)", *dbPath, storedVersion)
	}
	b, err := os.ReadFile(*cfgPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if flagSet(fl, "config") || os.Getenv("TINY_AIGW_CONFIG") != "" {
			return fmt.Errorf("no config file at %s", *cfgPath)
		}
	case err != nil:
		return err
	default:
		f, err := gateway.ParseConfig(b)
		if err == nil {
			_, err = gateway.BuildSnapshot(f, keys)
		}
		if err != nil {
			return fmt.Errorf("%s is not valid:\n%w", *cfgPath, err)
		}
		if storedVersion > 0 {
			fmt.Printf("%s is valid, but serve does not read it: %s already has a configuration.\n"+
				"Load it with: tiny-ai-gateway config import -replace %s\n", *cfgPath, *dbPath, *cfgPath)
		} else {
			effective, source = f, *cfgPath
		}
	}

	s, err := gateway.BuildSnapshot(effective, keys)
	if err != nil {
		return fmt.Errorf("%s is not valid:\n%w", source, err)
	}
	if len(s.Providers) == 0 {
		return fmt.Errorf("checked %s: no providers are on. Set ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY or OPENROUTER_API_KEY, or add a provider", source)
	}
	// A key that cannot be read does not stop serve (the provider is
	// disabled or runs on its other keys), so it is not a build error;
	// check says so and fails when a provider has no usable key left.
	var disabled []string
	problems := s.Problems()
	for _, name := range slices.Sorted(maps.Keys(problems)) {
		if len(s.Providers[name].Keys) == 0 {
			disabled = append(disabled, name)
		}
	}
	status := "ok"
	if len(disabled) > 0 {
		status = "problem"
	}
	fmt.Printf("%s: %s\n  providers: %s\n  %d models, %d routes\n", status, source, providerSummary(s, effective), len(s.ModelNames), len(s.RouteNames))
	for _, name := range slices.Sorted(maps.Keys(problems)) {
		msg := problems[name]
		if !strings.HasPrefix(msg, name+" ") {
			msg = name + ": " + msg
		}
		fmt.Printf("  %s\n", msg)
	}
	for _, line := range checkNotes(s, effective) {
		fmt.Printf("  %s\n", line)
	}
	if len(disabled) > 0 {
		return fmt.Errorf("%s disabled: a key cannot be read (serve still starts, but requests to it fail)", strings.Join(disabled, ", "))
	}
	return nil
}

// checkNotes are what check says beyond errors and provider problems:
// built-in providers that models use but that are off, providers turned
// off on the admin page, and unpriced models that a key's budget cannot
// see. None of them stops serve.
func checkNotes(s *gateway.Snapshot, f *gateway.File) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(s.Off)) {
		var users []string
		for _, m := range s.ModelNames {
			if s.Models[m].Provider == s.Off[name] {
				users = append(users, m)
			}
		}
		if len(users) > 0 {
			out = append(out, fmt.Sprintf("%s; models %s answer with that until it is", s.Off[name].Problem, strings.Join(users, ", ")))
		}
	}
	if len(f.DisabledProviders) > 0 {
		out = append(out, "turned off on the admin page (disabled_providers): "+strings.Join(f.DisabledProviders, ", "))
	}
	// A budget adds up the cost of each request. A model with no price
	// costs 0, so a budget never stops it.
	prices := pricing.NewCatalog()
	var unpriced []string
	for _, name := range s.ModelNames {
		m := s.Models[name]
		if _, ok := prices.Lookup(m.Provider.Name, m.Upstream); ok || m.Price.IsSet() {
			continue
		}
		for _, k := range s.Keys {
			if k.BudgetUSD > 0 && !k.Revoked && k.Allows(name) {
				unpriced = append(unpriced, name)
				break
			}
		}
	}
	if len(unpriced) > 0 {
		out = append(out, "budgets only count priced models; keys with a budget can use these unpriced ones without limit: "+
			strings.Join(unpriced, ", ")+" (give them a price)")
	}
	return out
}

// flagSet reports whether a flag was given on the command line.
func flagSet(fl *flag.FlagSet, name string) bool {
	set := false
	fl.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

const configUsage = `Usage:
  tiny-ai-gateway config export [-db PATH]                 print the stored configuration as YAML
  tiny-ai-gateway config import [-replace] [-db PATH] FILE load a YAML file into the database
`

// configCmd moves the configuration in and out of the database as YAML.
// A running gateway notices an import within about a second.
func configCmd(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		fmt.Print(configUsage)
		if len(args) == 0 {
			return errFlags
		}
		return errHelp
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "export":
		fl := newFlags("config export", "config export [-db PATH]")
		dbPath := dbFlag(fl)
		if rest, err := parse(fl, args); err != nil {
			return err
		} else if len(rest) > 0 {
			return errors.New("config export takes no arguments; redirect its output: config export > gateway.yaml")
		}
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		f, info, err := gateway.LoadConfig(d)
		if err != nil {
			return err
		}
		if info.Version == 0 {
			fmt.Fprintln(os.Stderr, "nothing configured yet: providers come from environment variables only")
		}
		b, err := gateway.ExportConfig(f)
		if err == nil {
			_, err = os.Stdout.Write(b)
		}
		return err
	case "import":
		fl := newFlags("config import", "config import [-replace] [-db PATH] FILE")
		dbPath := dbFlag(fl)
		replace := fl.Bool("replace", false, "replace a configuration that already exists")
		rest, err := parse(fl, args)
		if err != nil {
			return err
		}
		if len(rest) != 1 {
			return errors.New("usage: config import [-replace] FILE")
		}
		b, err := os.ReadFile(rest[0])
		if err != nil {
			return err
		}
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		nv, err := gateway.ImportConfig(d, b, *replace, rest[0])
		if err != nil {
			return err
		}
		fmt.Printf("imported %s as version %d (a running gateway picks it up within a second)\n", rest[0], nv)
		return nil
	}
	return fmt.Errorf("unknown config command %q (export, import)", sub)
}

const workersUsage = `Usage:
  tiny-ai-gateway workers create -name NAME [flags]  create a token for tiny-ai-worker
  tiny-ai-gateway workers list [-json]               list worker tokens
  tiny-ai-gateway workers revoke ID                  revoke a worker token
Every workers command takes -db PATH (TINY_AIGW_DB).
`

func workers(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		fmt.Print(workersUsage)
		if len(args) == 0 {
			return errFlags
		}
		return errHelp
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "create":
		fl := newFlags("workers create", "workers create -name NAME [-db PATH]")
		dbPath := dbFlag(fl)
		name := fl.String("name", "", "a label for the worker using this token (required)")
		rest, err := parse(fl, args)
		if err != nil {
			return err
		}
		if len(rest) > 0 {
			return fmt.Errorf("workers create takes flags only, got %q", rest[0])
		}
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		full, rec, err := gateway.CreateWorkerToken(d, *name)
		if err != nil {
			return err
		}
		fmt.Printf("Created worker token %s (%s). Store it now; it cannot be shown again:\n\n  %s\n\n", rec.ID, rec.Name, full)
		fmt.Println("Start the worker with -token or TINY_AIGW_WORKER_TOKEN set to it.")
		return nil
	case "list":
		fl := newFlags("workers list", "workers list [-json] [-db PATH]")
		dbPath := dbFlag(fl)
		asJSON := fl.Bool("json", false, "print JSON")
		if _, err := parse(fl, args); err != nil {
			return err
		}
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		ts, err := d.ListWorkerTokens()
		if err != nil {
			return err
		}
		if ts == nil {
			ts = []store.WorkerTokenRecord{}
		}
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(ts)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tCREATED\tSTATUS")
		for _, t := range ts {
			status := "active"
			if t.RevokedAt != nil {
				status = "revoked"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.ID, t.Name, t.CreatedAt.Local().Format("2006-01-02 15:04"), status)
		}
		return tw.Flush()
	case "revoke":
		fl := newFlags("workers revoke", "workers revoke ID [-db PATH]")
		dbPath := dbFlag(fl)
		rest, err := parse(fl, args)
		if err != nil {
			return err
		}
		if len(rest) != 1 {
			return errors.New("usage: workers revoke ID")
		}
		id := rest[0]
		if strings.HasPrefix(id, "tgww_") {
			parts := strings.SplitN(id, "_", 3)
			if len(parts) == 3 {
				id = parts[1]
			}
		}
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		err = d.RevokeWorkerToken(id)
		if errors.Is(err, store.ErrAlreadyRevoked) {
			fmt.Println(id, "was already revoked; nothing changed")
			return nil
		}
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no worker token with id %q (see: workers list)", id)
		}
		if err != nil {
			return err
		}
		fmt.Println("revoked worker token", id, "(a running gateway notices within about a second)")
		return nil
	}
	return fmt.Errorf("unknown workers command %q (create, list, revoke)", sub)
}

const keysUsage = `Usage:
  tiny-ai-gateway keys create -name NAME [flags]   create a virtual key (help keys create)
  tiny-ai-gateway keys list [-json]                list keys
  tiny-ai-gateway keys revoke ID                   revoke a key (ID or the full tgw_ key)
  tiny-ai-gateway keys bodies ID on|off            store a key's request and response bodies
Every keys command takes -db PATH (TINY_AIGW_DB).
`

func keys(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		fmt.Print(keysUsage)
		if len(args) == 0 {
			return errFlags
		}
		return errHelp
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "create":
		return keysCreate(args)
	case "list":
		fl := newFlags("keys list", "keys list [-json] [-db PATH]")
		dbPath := dbFlag(fl)
		asJSON := fl.Bool("json", false, "print JSON")
		if _, err := parse(fl, args); err != nil {
			return err
		}
		d, err := openDB(*dbPath)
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
		fmt.Fprintln(tw, "ID\tNAME\tMODELS\tBUDGET/MONTH\tRPM\tBODIES\tCREATED\tSTATUS")
		for _, k := range ks {
			m := strings.Join(k.Models, ",")
			if m == "" {
				m = "all"
			}
			budget, rpm, bodies := "-", "default", "off"
			if k.BudgetUSDMonth != nil {
				budget = fmt.Sprintf("$%.2f", *k.BudgetUSDMonth)
			}
			if k.RPM != nil {
				rpm = strconv.FormatInt(*k.RPM, 10)
			}
			if k.LogBodies {
				bodies = "stored"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, m, budget, rpm, bodies,
				k.CreatedAt.Local().Format("2006-01-02 15:04"), k.Status(time.Now()))
		}
		return tw.Flush()
	case "revoke", "bodies":
		usage := "keys revoke ID"
		if sub == "bodies" {
			usage = "keys bodies ID on|off"
		}
		fl := newFlags("keys "+sub, usage+" [-db PATH]")
		dbPath := dbFlag(fl)
		rest, err := parse(fl, args)
		if err != nil {
			return err
		}
		if (sub == "revoke" && len(rest) != 1) || (sub == "bodies" && (len(rest) != 2 || (rest[1] != "on" && rest[1] != "off"))) {
			return errors.New("usage: " + usage)
		}
		id := keyID(rest[0])
		d, err := openDB(*dbPath)
		if err != nil {
			return err
		}
		defer d.Close()
		if sub == "revoke" {
			err = d.RevokeKey(id)
		} else {
			err = d.SetLogBodies(id, rest[1] == "on")
		}
		if errors.Is(err, store.ErrAlreadyRevoked) {
			fmt.Println(id, "was already revoked; nothing changed")
			return nil
		}
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no key with id %q (see: keys list)", id)
		} else if err != nil {
			return err
		}
		if sub == "revoke" {
			fmt.Println("revoked", id, "(a running gateway notices within about a second)")
		} else {
			fmt.Println("body storage", rest[1], "for", id, "(a running gateway notices within about a second)")
		}
		return nil
	}
	return fmt.Errorf("unknown keys command %q (create, list, revoke, bodies)", sub)
}

// keyID accepts a key id or a full tgw_<id>_<secret> key, which is what
// an operator usually has at hand.
func keyID(s string) string {
	if id, _, err := gateway.ParseKey(s); err == nil {
		return id
	}
	return s
}

func keysCreate(args []string) error {
	fl := newFlags("keys create", "keys create -name NAME [flags]")
	dbPath := dbFlag(fl)
	name := fl.String("name", "", "a label for the key (required)")
	models := fl.String("models", "", "comma-separated models or routes the key may use (empty = all)")
	rpm := fl.Int64("rpm", 0, "requests per minute (0 = gateway default)")
	tpm := fl.Int64("tpm", 0, "tokens per minute (0 = gateway default)")
	conc := fl.Int64("concurrency", 0, "concurrent requests (0 = gateway default)")
	budget := fl.Float64("budget", 0, "USD per calendar month (0 = no budget)")
	days := fl.Int("expires-days", 0, "expire after this many days (0 = never)")
	bodies := fl.Bool("log-bodies", false, "store this key's request and response bodies (ADR-0028)")
	url := fl.String("url", env("URL", baseURL(env("ADDR", ":8080"))), "the gateway's address as clients reach it, for the printed setup (TINY_AIGW_URL; default from TINY_AIGW_ADDR)")
	rest, err := parse(fl, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("keys create takes flags only, got %q (did you mean -name %s?)", rest, rest[0])
	}
	for flagName, v := range map[string]float64{"rpm": float64(*rpm), "tpm": float64(*tpm), "concurrency": float64(*conc),
		"budget": *budget, "expires-days": float64(*days)} {
		if v < 0 {
			return fmt.Errorf("-%s cannot be negative", flagName)
		}
	}
	d, err := openDB(*dbPath)
	if err != nil {
		return err
	}
	defer d.Close()
	in := gateway.KeyCreate{Name: *name, ExpiresInDays: *days, LogBodies: *bodies}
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
	var snap *gateway.Snapshot
	if f, _, err := gateway.LoadConfig(d); err == nil {
		snap, _ = gateway.CompileSnapshot(d, f)
	}
	full, rec, err := gateway.CreateKey(d, snap, in)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(*url, "/")
	fmt.Printf("Created key %s (%s). Store it now; it cannot be shown again:\n\n  %s\n\n", rec.ID, rec.Name, full)
	fmt.Printf("Use it as the API key, with base URL %s/v1 (OpenAI SDKs)\n", base)
	fmt.Printf("or %s (Anthropic SDKs, Claude Code: ANTHROPIC_BASE_URL).\n", base)
	fmt.Println("A running gateway accepts it within about a second.")
	if *budget > 0 {
		fmt.Println("Note: the budget counts only priced models; a request to a model with no price costs 0 (tiny-ai-gateway check lists them).")
	}
	return nil
}

func nonZero(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}
