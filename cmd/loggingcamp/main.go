// Logging Camp is a small, self-hosted server monitor: an agent that collects
// host metrics and logs, and a server that stores them, charts them,
// searches them and alerts on them.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/stravanlabs/logging-camp/internal/agent"
	"github.com/stravanlabs/logging-camp/internal/logstore"
	"github.com/stravanlabs/logging-camp/internal/model"
	"github.com/stravanlabs/logging-camp/internal/server"
	"github.com/stravanlabs/logging-camp/internal/store"
	"github.com/stravanlabs/logging-camp/internal/tracestore"
	"github.com/stravanlabs/logging-camp/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// released is the day of the commit this was built from, such as 2026-12-29,
// set the same way. License keys cover versions up to a day.
var released = ""

const usage = `Logging Camp: self-hosted server monitoring

Usage:
  loggingcamp server [--config loggingcamp.yaml]   run the server and dashboard
  loggingcamp agent  --server URL --api-key KEY    collect and ship metrics and logs
  loggingcamp version

Run "loggingcamp server -h" or "loggingcamp agent -h" for all flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "server":
		err = runServer(ctx, os.Args[2:], log)
	case "agent":
		err = runAgent(ctx, os.Args[2:], log)
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func runServer(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	cfgPath := fs.String("config", env("LOGGINGCAMP_CONFIG", ""), "YAML config file (env LOGGINGCAMP_CONFIG)")
	listen := fs.String("listen", "", "listen address, overrides the config (e.g. :8080)")
	db := fs.String("db", "", "SQLite file, overrides the config")
	fs.Parse(args)

	cfg, err := server.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *db != "" {
		cfg.DB = *db
	}
	cfg.Released = released
	st, err := store.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	logs, err := logstore.Open(cfg.LogsDir(), cfg.Logs.Retention)
	if err != nil {
		return err
	}
	defer logs.Close()
	logs.Redactor = cfg.Logs.Redactor()
	traces, err := tracestore.Open(cfg.TracesDir(), cfg.Traces.Retention)
	if err != nil {
		return err
	}
	defer traces.Close()
	traces.Redactor = logs.Redactor
	return server.New(cfg, st, logs, traces, web.FS(), version, log).Run(ctx)
}

func runAgent(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	srv := fs.String("server", env("LOGGINGCAMP_SERVER", ""), "server base URL (env LOGGINGCAMP_SERVER)")
	key := fs.String("api-key", env("LOGGINGCAMP_API_KEY", ""), "API key (env LOGGINGCAMP_API_KEY)")
	interval := fs.Duration("interval", durationEnv("LOGGINGCAMP_INTERVAL", 10*time.Second), "collection interval (env LOGGINGCAMP_INTERVAL)")
	root := fs.String("host-root", env("LOGGINGCAMP_HOST_ROOT", "/"), "host filesystem root; set to the mount point of the host's / when running in a container (env LOGGINGCAMP_HOST_ROOT)")
	host := fs.String("hostname", env("LOGGINGCAMP_HOSTNAME", ""), "report as this host name (env LOGGINGCAMP_HOSTNAME)")
	tags := fs.String("tags", env("LOGGINGCAMP_TAGS", ""), "host tags, e.g. env=prod,role=web (env LOGGINGCAMP_TAGS)")
	logs := fs.String("logs", env("LOGGINGCAMP_LOGS", ""), "log files to tail, as comma-separated globs, e.g. /var/log/nginx/*.log (env LOGGINGCAMP_LOGS)")
	journal := fs.String("journal", env("LOGGINGCAMP_JOURNAL", "auto"), "read the systemd journal: auto, on or off (env LOGGINGCAMP_JOURNAL)")
	podLogs := fs.String("pod-logs", env("LOGGINGCAMP_POD_LOGS", "auto"), "read Kubernetes pod logs from /var/log/pods: auto, on or off (env LOGGINGCAMP_POD_LOGS)")
	stateDir := fs.String("state-dir", env("LOGGINGCAMP_STATE_DIR", firstPath(os.Getenv("STATE_DIRECTORY"), defaultStateDir())), "where to remember log positions across restarts (env LOGGINGCAMP_STATE_DIR)")
	redact := fs.String("redact", env("LOGGINGCAMP_REDACT", "on"), "mask passwords, tokens, keys and card numbers in logs before sending: on or off (env LOGGINGCAMP_REDACT)")
	redactKeys := fs.String("redact-keys", env("LOGGINGCAMP_REDACT_KEYS", ""), "more field names to mask, e.g. email,phone (env LOGGINGCAMP_REDACT_KEYS)")
	print := fs.Bool("print", false, "collect one batch of metrics, print it as JSON and exit")
	fs.Parse(args)

	if !*print && *key == "" {
		return fmt.Errorf("agent: --api-key is required")
	}
	var tagMap map[string]string
	if strings.TrimSpace(*tags) != "" {
		tagMap = model.ParseTags(*tags)
	}
	return agent.Run(ctx, agent.Config{
		Server:     *srv,
		APIKey:     *key,
		Interval:   *interval,
		Root:       *root,
		Host:       *host,
		Tags:       tagMap,
		Version:    version,
		Print:      *print,
		Out:        os.Stdout,
		Logs:       splitList(*logs),
		Journal:    *journal,
		PodLogs:    *podLogs,
		StateDir:   *stateDir,
		Redact:     *redact,
		RedactKeys: splitList(*redactKeys),
	}, log)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// firstPath returns the first entry of a colon-separated list such as
// systemd's $STATE_DIRECTORY, or fallback when it's empty.
func firstPath(list, fallback string) string {
	if p, _, _ := strings.Cut(list, ":"); p != "" {
		return p
	}
	return fallback
}

// defaultStateDir is where the agent remembers log positions when neither a
// flag, an env var nor systemd says where. Root uses /var/lib, like any system
// service. Anyone else, such as a person trying the agent from a shell, uses
// their own state folder, so the first run doesn't warn about a folder in
// /var/lib it isn't allowed to create.
func defaultStateDir() string {
	const system = "/var/lib/loggingcamp-agent"
	if os.Geteuid() == 0 {
		return system
	}
	if d := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "loggingcamp-agent")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "state", "loggingcamp-agent")
	}
	return system
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil && d > 0 {
		return d
	}
	return fallback
}
