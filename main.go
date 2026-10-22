// underdog is a small, self-hosted server monitor: an agent that collects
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
	"strings"
	"syscall"
	"time"

	"github.com/scottzirkel/underdog/internal/agent"
	"github.com/scottzirkel/underdog/internal/logstore"
	"github.com/scottzirkel/underdog/internal/model"
	"github.com/scottzirkel/underdog/internal/server"
	"github.com/scottzirkel/underdog/internal/store"
	"github.com/scottzirkel/underdog/internal/tracestore"
	"github.com/scottzirkel/underdog/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `underdog: self-hosted server monitoring

Usage:
  underdog server [--config underdog.yaml]   run the server and dashboard
  underdog agent  --server URL --api-key KEY  collect and ship metrics and logs
  underdog version

Run "underdog server -h" or "underdog agent -h" for all flags.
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
	cfgPath := fs.String("config", env("UNDERDOG_CONFIG", ""), "YAML config file (env UNDERDOG_CONFIG)")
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
	srv := fs.String("server", env("UNDERDOG_SERVER", ""), "server base URL (env UNDERDOG_SERVER)")
	key := fs.String("api-key", env("UNDERDOG_API_KEY", ""), "API key (env UNDERDOG_API_KEY)")
	interval := fs.Duration("interval", durationEnv("UNDERDOG_INTERVAL", 10*time.Second), "collection interval (env UNDERDOG_INTERVAL)")
	root := fs.String("host-root", env("UNDERDOG_HOST_ROOT", "/"), "host filesystem root; set to the mount point of the host's / when running in a container (env UNDERDOG_HOST_ROOT)")
	host := fs.String("hostname", env("UNDERDOG_HOSTNAME", ""), "report as this host name (env UNDERDOG_HOSTNAME)")
	tags := fs.String("tags", env("UNDERDOG_TAGS", ""), "host tags, e.g. env=prod,role=web (env UNDERDOG_TAGS)")
	logs := fs.String("logs", env("UNDERDOG_LOGS", ""), "log files to tail, as comma-separated globs, e.g. /var/log/nginx/*.log (env UNDERDOG_LOGS)")
	journal := fs.String("journal", env("UNDERDOG_JOURNAL", "auto"), "read the systemd journal: auto, on or off (env UNDERDOG_JOURNAL)")
	podLogs := fs.String("pod-logs", env("UNDERDOG_POD_LOGS", "auto"), "read Kubernetes pod logs from /var/log/pods: auto, on or off (env UNDERDOG_POD_LOGS)")
	stateDir := fs.String("state-dir", env("UNDERDOG_STATE_DIR", firstPath(os.Getenv("STATE_DIRECTORY"), "/var/lib/underdog-agent")), "where to remember log positions across restarts (env UNDERDOG_STATE_DIR)")
	redact := fs.String("redact", env("UNDERDOG_REDACT", "on"), "mask passwords, tokens, keys and card numbers in logs before sending: on or off (env UNDERDOG_REDACT)")
	redactKeys := fs.String("redact-keys", env("UNDERDOG_REDACT_KEYS", ""), "more field names to mask, e.g. email,phone (env UNDERDOG_REDACT_KEYS)")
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

func durationEnv(key string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil && d > 0 {
		return d
	}
	return fallback
}
