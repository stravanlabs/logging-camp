package main

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/svc"
)

// runService runs the server or the agent as a Windows service:
//
//	loggingcamp service-run ENVFILE server|agent [flags...]
//
// The Service Control Manager starts it that way (scripts\windows\service.ps1
// sets that up). ENVFILE holds KEY=VALUE lines that become environment
// variables first, which is how a service gets its API key and login without
// putting them on the command line. Started from a terminal instead, it runs
// the same way in the foreground, which is handy for testing.
//
// LOGGINGCAMP_LOG_FILE, if set, is where log output goes, since a service has
// no console. It is rotated at start-up once it passes 10 MB.
func runService(ctx context.Context, args []string, log *slog.Logger) error {
	if len(args) < 2 || (args[1] != "server" && args[1] != "agent") {
		return fmt.Errorf("usage: loggingcamp service-run ENVFILE server|agent [flags]")
	}
	if err := loadEnvFile(args[0]); err != nil {
		return err
	}
	if p := os.Getenv("LOGGINGCAMP_LOG_FILE"); p != "" {
		f, err := openLogFile(p)
		if err != nil {
			return err
		}
		defer f.Close()
		log = slog.New(slog.NewTextHandler(f, nil))
	}
	run := func(ctx context.Context) error {
		if args[1] == "server" {
			return runServer(ctx, args[2:], log)
		}
		return runAgent(ctx, args[2:], log)
	}

	if isSvc, err := svc.IsWindowsService(); err != nil || !isSvc {
		return run(ctx)
	}
	err := svc.Run(os.Getenv("LOGGINGCAMP_SERVICE_NAME"), &serviceHandler{run: run, log: log})
	if err != nil {
		log.Error("service failed", "err", err)
	}
	return err
}

type serviceHandler struct {
	run func(context.Context) error
	log *slog.Logger
}

func (h *serviceHandler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.run(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-done:
				case <-time.After(20 * time.Second):
					h.log.Warn("service didn't stop within 20s")
				}
				return false, 0
			}
		case err := <-done:
			// The program ended by itself, such as a refused start-up. Exit
			// with an error so the service's recovery settings restart it.
			if err != nil {
				h.log.Error("stopped", "err", err)
				return false, 1
			}
			return false, 0
		}
	}
}

// loadEnvFile sets the KEY=VALUE lines of a file as environment variables.
func loadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("%s: %q is not KEY=VALUE", path, line)
		}
		// Only the line ending is trimmed from the value, so a password with
		// spaces at its edges survives.
		os.Setenv(strings.TrimSpace(k), strings.TrimRight(v, "\r"))
	}
	return sc.Err()
}

func openLogFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() > 10<<20 {
		os.Remove(path + ".1")
		os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}
