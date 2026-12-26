// tiny-ai-worker links an official Antigravity CLI (`agy acp --stdio`) to a
// tiny-ai-gateway. It dials out to the gateway, registers its available
// models, and runs jobs as ACP sessions; authentication stays with the
// official CLI (`agy login`). See docs/adr/0054-agent-worker-bridge.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/worker"
)

var version = "dev"

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func envInt(key string, def int) int {
	v := env(key, "")
	if v == "" {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return def
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	v := env(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}

func main() {
	def := worker.DefaultConfig()
	showVersion := flag.Bool("version", false, "print version and exit")
	gateway := flag.String("gateway", env("TINY_AIGW_WORKER_GATEWAY", ""), "gateway base URL, e.g. https://gateway.example.com (env TINY_AIGW_WORKER_GATEWAY)")
	token := flag.String("token", env("TINY_AIGW_WORKER_TOKEN", ""), "worker token tgww_... created on the gateway (env TINY_AIGW_WORKER_TOKEN)")
	name := flag.String("name", env("TINY_AIGW_WORKER_NAME", def.Name), "worker name shown in the admin UI (env TINY_AIGW_WORKER_NAME)")
	agy := flag.String("agy", env("TINY_AIGW_WORKER_AGY", def.AGYPath), "path to the Antigravity CLI (env TINY_AIGW_WORKER_AGY)")
	workspace := flag.String("workspace", env("TINY_AIGW_WORKER_WORKSPACE", ""), "directory the agent works in (env TINY_AIGW_WORKER_WORKSPACE; default current directory)")
	mode := flag.String("mode", env("TINY_AIGW_WORKER_MODE", def.Mode), "ACP agent mode: default, plan, auto or accept-edits (env TINY_AIGW_WORKER_MODE; default: default)")
	allowTools := flag.Bool("allow-tools", envBool("TINY_AIGW_WORKER_ALLOW_TOOLS", false), "let the agent run tools without asking; default denies every tool permission request (env TINY_AIGW_WORKER_ALLOW_TOOLS)")
	concurrency := flag.Int("concurrency", envInt("TINY_AIGW_WORKER_CONCURRENCY", def.Concurrency), "jobs the worker runs at once (env TINY_AIGW_WORKER_CONCURRENCY; default 1)")
	timeout := flag.Duration("timeout", envDuration("TINY_AIGW_WORKER_TIMEOUT", def.JobTimeout), "per-job timeout (env TINY_AIGW_WORKER_TIMEOUT; default 10m)")
	models := flag.String("models", env("TINY_AIGW_WORKER_MODELS", ""), "comma-separated agent model ids to advertise; empty advertises all (env TINY_AIGW_WORKER_MODELS)")
	flag.Parse()

	if *showVersion {
		fmt.Println("tiny-ai-worker", version)
		return
	}
	cfg := def
	cfg.GatewayURL = strings.TrimRight(strings.TrimSpace(*gateway), "/")
	cfg.Token = strings.TrimSpace(*token)
	cfg.Name = *name
	cfg.AGYPath = *agy
	cfg.Workspace = *workspace
	cfg.Mode = *mode
	cfg.AllowTools = *allowTools
	cfg.Concurrency = *concurrency
	cfg.JobTimeout = *timeout
	cfg.Version = version
	for _, m := range strings.Split(*models, ",") {
		if s := strings.TrimSpace(m); s != "" {
			cfg.Models = append(cfg.Models, s)
		}
	}
	if cfg.GatewayURL == "" || cfg.Token == "" {
		fmt.Fprintln(os.Stderr, "tiny-ai-worker: -gateway and -token are required (or set TINY_AIGW_WORKER_GATEWAY and TINY_AIGW_WORKER_TOKEN)")
		os.Exit(2)
	}
	logger := log.New(os.Stderr, "tiny-ai-worker: ", log.LstdFlags|log.Lmsgprefix)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := worker.NewRunner(cfg, logger).Run(ctx); err != nil {
		logger.Println(err)
		os.Exit(1)
	}
}
