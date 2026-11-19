package agent

import (
	"os"
	"strings"
)

// The Windows-only features read their settings from environment variables, so
// the shared Config and the command-line flags stay the same on every OS.
//
//	LOGGINGCAMP_WIN_EVENTS    Event Log channels to ship, comma-separated, such
//	                          as "Application,System". Empty or "off": none.
//	LOGGINGCAMP_WIN_EVENT_LEVEL  "warning" (default: critical, error, warning),
//	                          "info" (adds information) or "all".
//	LOGGINGCAMP_WIN_SERVICES  Windows services to watch, such as "Spooler,W32Time".
//	LOGGINGCAMP_WIN_PERCORE   "off" stops per-core CPU metrics. Default on.

func winList(name string) []string {
	var out []string
	for _, p := range strings.Split(os.Getenv(name), ",") {
		if p = strings.TrimSpace(p); p != "" && !strings.EqualFold(p, "off") {
			out = append(out, p)
		}
	}
	return out
}

func winEnabled(name string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "on", "true", "yes", "1":
		return true
	case "off", "false", "no", "0":
		return false
	}
	return def
}
