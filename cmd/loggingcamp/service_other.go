//go:build !windows

package main

import (
	"context"
	"errors"
	"log/slog"
)

// runService is only for Windows. See service_windows.go.
func runService(context.Context, []string, *slog.Logger) error {
	return errors.New("service-run is only available on Windows")
}
