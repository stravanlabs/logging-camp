package agent

import (
	"context"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// logSource is a platform-specific place to read log lines from, beside files
// and the systemd journal. The shipper starts run once, polls for batches, and
// calls commit only after the server has accepted what poll returned. Until
// then poll returns the same lines again, so a failed send loses nothing.
//
// Only Windows has one today (the Event Log, in winevents_windows.go).
type logSource interface {
	run(ctx context.Context)
	poll(maxLines, maxBytes int) []model.LogLine
	commit()
}
