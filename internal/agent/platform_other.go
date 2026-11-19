//go:build !windows

package agent

import (
	"log/slog"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// Everything below is a no-op here: Linux reads procfs in collect.go and the
// journal in journal.go. The Windows versions live in the *_windows.go files.

type platformState struct{}

func (c *Collector) platformCollect(func(string, float64, map[string]string), float64, bool) {}

func platformMeta(*model.HostMeta) {}

func platformLogSources(Config, *slog.Logger) []logSource { return nil }
