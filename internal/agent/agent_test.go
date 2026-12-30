package agent

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// lockedBuffer is a log target that a test can read while the agent writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// An agent the host limit turns away says so once, asks again only now and
// then, and starts reporting when there's room.
func TestAgentHostLimit(t *testing.T) {
	defer func(d time.Duration) { refusedWait = d }(refusedWait)
	refusedWait = 200 * time.Millisecond

	var full atomic.Bool
	var refused, accepted atomic.Int32
	full.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if full.Load() {
			refused.Add(1)
			http.Error(w, `{"error":"host limit reached"}`, http.StatusPaymentRequired)
			return
		}
		accepted.Add(1)
	}))
	defer srv.Close()

	var out lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- Run(ctx, Config{Server: srv.URL, APIKey: "k", Host: "web-6", Root: fakeHost(t), Interval: 10 * time.Millisecond,
			Journal: "off", PodLogs: "off", StateDir: t.TempDir()}, slog.New(slog.NewTextHandler(&out, nil)))
	}()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s; log:\n%s", what, out.String())
			}
		}
	}

	start := time.Now()
	waitFor("three refusals", func() bool { return refused.Load() >= 3 })
	if d := time.Since(start); d < 2*refusedWait {
		t.Errorf("three tries took %s, want at least %s", d, 2*refusedWait)
	}
	full.Store(false)
	waitFor("the server to accept", func() bool { return accepted.Load() >= 2 })
	log := out.String() // before cancel, which can cut off a send
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if n := strings.Count(log, "isn't being monitored"); n != 1 {
		t.Errorf("said it's refused %d times, want once:\n%s", n, log)
	}
	if !strings.Contains(log, "now accepts this host") || strings.Contains(log, "buffering") {
		t.Errorf("log:\n%s", log)
	}
}
