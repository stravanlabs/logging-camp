package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

// journal follows the systemd journal through journalctl, the only stable
// way to read it. A reader goroutine feeds a small channel. When the
// server is down the channel fills up and journalctl waits, so the journal
// itself holds the backlog.
type journal struct {
	args   []string // extra journalctl flags, such as --directory
	log    *slog.Logger
	ch     chan journalEntry
	cursor string // newest entry the server has

	pending       []model.LogLine
	pendingCursor string
}

type journalEntry struct {
	line   model.LogLine
	cursor string
}

func newJournal(args []string, cursor string, log *slog.Logger) *journal {
	return &journal{args: args, log: log, cursor: cursor, ch: make(chan journalEntry, 2000)}
}

func (j *journal) run(ctx context.Context) {
	after := j.cursor
	for ctx.Err() == nil {
		last, err := j.follow(ctx, after)
		if last != "" {
			after = last
		}
		if ctx.Err() != nil {
			return
		}
		j.log.Warn("journalctl stopped, restarting in 10s", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

// follow runs journalctl until it exits and returns the cursor of the last
// entry it queued.
func (j *journal) follow(ctx context.Context, after string) (last string, err error) {
	args := append([]string{"--output=json", "--follow", "--no-pager"}, j.args...)
	if after != "" {
		args = append(args, "--after-cursor="+after, "--no-tail")
	} else {
		args = append(args, "--lines=0") // first run: start from now
	}
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	r := bufio.NewReaderSize(out, 64<<10)
	for {
		raw, rerr := r.ReadBytes('\n')
		if e, ok := parseJournal(raw); ok {
			select {
			case j.ch <- e:
				last = e.cursor
			case <-ctx.Done():
			}
		}
		if rerr != nil || ctx.Err() != nil {
			break
		}
	}
	err = cmd.Wait()
	if err == nil {
		err = errors.New("exited")
	}
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		err = fmt.Errorf("%w: %s", err, msg[:min(len(msg), 300)])
	}
	return last, err
}

// poll hands out queued entries. After a failed send the same entries come
// back until commit.
func (j *journal) poll(maxLines, maxBytes int) []model.LogLine {
	if len(j.pending) > 0 {
		return j.pending
	}
	size := 0
	for len(j.pending) < maxLines && size < maxBytes {
		select {
		case e := <-j.ch:
			j.pending = append(j.pending, e.line)
			j.pendingCursor = e.cursor
			size += len(e.line.Message)
		default:
			return j.pending
		}
	}
	return j.pending
}

func (j *journal) commit() {
	if j.pendingCursor != "" {
		j.cursor = j.pendingCursor
	}
	j.pending = nil
}

// parseJournal reads one entry of journalctl's JSON output.
func parseJournal(raw []byte) (journalEntry, bool) {
	var m map[string]any
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &m) != nil {
		return journalEntry{}, false
	}
	cursor := jstr(m["__CURSOR"])
	us, tsErr := strconv.ParseInt(jstr(m["__REALTIME_TIMESTAMP"]), 10, 64)
	read := time.Now()
	if tsErr == nil {
		read = time.UnixMicro(us)
	}
	en := logparse.Analyze(logparse.Sanitize(jstr(m["MESSAGE"])), read)
	msg := logparse.Truncate(en.Message)
	if cursor == "" || (msg == "" && len(en.Attrs) == 0) {
		return journalEntry{}, false
	}
	unit := jstr(m["_SYSTEMD_UNIT"])
	source := jstr(m["SYSLOG_IDENTIFIER"])
	if source == "" {
		source = jstr(m["_COMM"])
	}
	if source == "" {
		source = strings.TrimSuffix(unit, ".service")
	}
	if source == "" {
		source = "journal"
	}
	// Services that just print to stdout get priority 6 for everything, so
	// only trust a priority that says something is wrong.
	level := ""
	prio, perr := strconv.Atoi(jstr(m["PRIORITY"]))
	if perr == nil && prio <= 4 {
		level = logparse.PriorityLevel(prio)
	} else if level = en.Level; level == "" && perr == nil {
		level = logparse.PriorityLevel(prio)
	}
	line := model.LogLine{Source: source, Level: level, Message: msg, Attrs: en.Attrs}
	if tsErr == nil {
		line.Ts = us / 1000
	}
	if unit != "" {
		line.Tags = map[string]string{"unit": unit}
	}
	if pid := jstr(m["_PID"]); pid != "" {
		if line.Attrs == nil {
			line.Attrs = map[string]string{}
		}
		line.Attrs["pid"] = pid
	}
	return journalEntry{line: line, cursor: cursor}, true
}

// jstr reads a journal JSON field. Fields holding non-printable bytes come
// as arrays of numbers, and repeated fields as arrays of values.
func jstr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		if len(x) == 0 {
			return ""
		}
		if _, ok := x[0].(float64); ok {
			b := make([]byte, 0, len(x))
			for _, n := range x {
				if f, ok := n.(float64); ok {
					b = append(b, byte(f))
				}
			}
			return string(b)
		}
		return jstr(x[0])
	}
	return ""
}
