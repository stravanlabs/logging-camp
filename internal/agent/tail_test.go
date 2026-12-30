package agent

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stravanlabs/logging-camp/internal/logparse"
	"github.com/stravanlabs/logging-camp/internal/model"
)

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func messages(lines []model.LogLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Message
	}
	return out
}

func TestTailSkipsHistoryAndGroupsStackTraces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "laravel.log")
	appendFile(t, path, "[2026-10-21 11:00:00] production.INFO: old news\n")
	tl := &tail{path: path, source: path}
	t0 := time.Unix(1_792_000_000, 0)
	if err := tl.open(true, t0); err != nil {
		t.Fatal(err)
	}

	appendFile(t, path, "[2026-10-21 12:00:00] production.ERROR: SQLSTATE[23000] {\"exception\":\"[object] (PDOException(code: 23000))\n"+
		"[stacktrace]\n#0 /var/www/app/Order.php(42): save()\n#1 {main}\n\"}\n"+
		"[2026-10-21 12:00:01] production.INFO: Order placed\n")
	got, _ := tl.poll(t0.Add(time.Second), 100)
	if len(got) != 1 || got[0].Level != "error" || !strings.Contains(got[0].Message, "#1 {main}") || strings.Contains(got[0].Message, "old news") {
		t.Fatalf("first poll = %q", messages(got))
	}
	// The second entry waits in case a stack trace follows, then ships once
	// the file has been quiet long enough.
	if got, _ := tl.poll(t0.Add(time.Second), 100); len(got) != 1 {
		t.Fatalf("without commit the same entry comes back, got %q", messages(got))
	}
	tl.commit()
	if got, _ := tl.poll(t0.Add(2*time.Second), 100); len(got) != 0 {
		t.Fatalf("held entry shipped early: %q", messages(got))
	}
	got, _ = tl.poll(t0.Add(4*time.Second), 100)
	if len(got) != 1 || got[0].Message != "[2026-10-21 12:00:01] production.INFO: Order placed" || got[0].Level != "info" {
		t.Fatalf("after quiet period = %q", messages(got))
	}
	tl.commit()
	if got, _ := tl.poll(t0.Add(5*time.Second), 100); len(got) != 0 {
		t.Fatalf("committed entry came back: %q", messages(got))
	}
}

func TestTailRotationAndTruncation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, "")
	tl := &tail{path: path}
	now := time.Unix(1_792_000_000, 0)
	tl.open(false, now)

	// step polls like the shipper does: once to notice new bytes, then
	// again after the quiet period that lets the last entry ship.
	step := func(want ...string) {
		t.Helper()
		now = now.Add(time.Second)
		tl.poll(now, 100)
		now = now.Add(3 * time.Second)
		got, _ := tl.poll(now, 100)
		tl.commit()
		if strings.Join(messages(got), "|") != strings.Join(want, "|") {
			t.Fatalf("got %q, want %q", messages(got), want)
		}
	}
	appendFile(t, path, "one\ntwo\n")
	step("one", "two")

	// Rename-style rotation: the last line written to the old file still
	// ships, then the new file is read from the top.
	appendFile(t, path, "three\n")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, "four\n")
	step("three")
	step("four")

	// copytruncate: the file shrinks under us, so start over.
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, "five\n")
	step("five")

	// The file goes away for good: the tail reports it once drained.
	os.Remove(path)
	now = now.Add(3 * time.Second)
	if _, gone := tl.poll(now, 100); !gone {
		t.Error("removed file not reported as gone")
	}
}

func TestTailPodLogs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "var/log/pods/shop_web-7d9f_0b1c/php")
	os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "0.log")
	appendFile(t, path, "2026-10-21T12:00:00.5Z stdout P a long line split \n"+
		"2026-10-21T12:00:00.6Z stdout F in two\n"+
		"2026-10-21T12:00:01Z stderr F PHP Fatal error:  Uncaught Exception: boom\n"+
		"2026-10-21T12:00:01Z stderr F Stack trace:\n"+
		"2026-10-21T12:00:01Z stderr F #0 {main}\n")

	s := &logShipper{cfg: Config{Root: root}}
	tl := s.newTail(path, true)
	if tl.source != "shop/php" || tl.tags["namespace"] != "shop" || tl.tags["pod"] != "web-7d9f" || tl.tags["container"] != "php" {
		t.Fatalf("source %q tags %v", tl.source, tl.tags)
	}
	now := time.Unix(1_792_000_000, 0)
	tl.open(false, now)
	got, _ := tl.poll(now.Add(3*time.Second), 100)
	if len(got) != 2 {
		t.Fatalf("got %q", messages(got))
	}
	if got[0].Message != "a long line split in two" || got[0].Ts != time.Date(2026, 10, 21, 12, 0, 0, 5e8, time.UTC).UnixMilli() {
		t.Errorf("joined partial = %q at %d", got[0].Message, got[0].Ts)
	}
	if got[1].Level != "error" || got[1].Message != "PHP Fatal error:  Uncaught Exception: boom\nStack trace:\n#0 {main}" {
		t.Errorf("stack trace = %q (%s)", got[1].Message, got[1].Level)
	}
}

func TestParseJournal(t *testing.T) {
	// "\x1b[31mERROR\x1b[0m boom", sent as bytes because of the escape codes.
	raw := `{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1792000000123456","PRIORITY":"6","_SYSTEMD_UNIT":"shop.service","SYSLOG_IDENTIFIER":"php","_PID":"42",` +
		`"MESSAGE":[27,91,51,49,109,69,82,82,79,82,27,91,48,109,32,98,111,111,109]}`
	e, ok := parseJournal([]byte(raw))
	if !ok {
		t.Fatal("not parsed")
	}
	l := e.line
	if e.cursor != "s=1;i=2" || l.Message != "ERROR boom" || l.Level != "error" || l.Source != "php" || l.Ts != 1_792_000_000_123 ||
		l.Tags["unit"] != "shop.service" || l.Attrs["pid"] != "42" {
		t.Errorf("parsed %+v cursor %q", l, e.cursor)
	}
	e, _ = parseJournal([]byte(`{"__CURSOR":"c","PRIORITY":"3","MESSAGE":"disk on fire","_COMM":"smartd"}`))
	if e.line.Level != "error" || e.line.Source != "smartd" {
		t.Errorf("priority 3 = %+v", e.line)
	}
	if _, ok := parseJournal([]byte(`{"MESSAGE":"no cursor"}`)); ok {
		t.Error("entry without a cursor accepted")
	}
}

func TestShipperStateAndCounts(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	os.MkdirAll(logDir, 0o755)
	path := filepath.Join(logDir, "app.log")
	appendFile(t, path, "history\n")

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := Config{Root: "/", Logs: []string{filepath.Join(logDir, "*.log")}, Journal: "off", PodLogs: "off", StateDir: filepath.Join(dir, "state")}
	s := newLogShipper(cfg, "web-1", nil, quiet)
	if s == nil || s.journal != nil {
		t.Fatalf("shipper = %+v", s)
	}
	now := time.Now()
	s.scan(now)
	appendFile(t, path, "ERROR first\nsecond\n")
	appendFile(t, filepath.Join(logDir, "new.log"), "brand new file\n")
	s.scan(now) // new.log appeared after the first scan, so it is read whole

	s.collect(now.Add(time.Second))
	batch, polled, _ := s.collect(now.Add(4 * time.Second))
	got := strings.Join(messages(batch), "|")
	if !strings.Contains(got, "ERROR first|second") || !strings.Contains(got, "brand new file") || strings.Contains(got, "history") {
		t.Fatalf("batch = %q", got)
	}
	for _, tl := range polled {
		tl.commit()
	}
	s.count(now, batch)
	pts := s.points(now)
	if pts[0].Tags["level"] != "error" || pts[0].Value != 1 || pts[4].Tags["level"] != "other" || pts[4].Value != 2 {
		t.Errorf("points = %+v", pts)
	}
	if pts := s.points(now.Add(2 * time.Minute)); pts[0].Value != 0 {
		t.Errorf("counts should age out after a minute: %+v", pts)
	}
	s.saveState(true)

	// A restart resumes where the last one stopped.
	appendFile(t, path, "while stopped\n")
	s2 := newLogShipper(cfg, "web-1", nil, quiet)
	s2.scan(now)
	batch, _, _ = s2.collect(now.Add(3 * time.Second))
	if got := strings.Join(messages(batch), "|"); got != "while stopped" {
		t.Errorf("after restart = %q", got)
	}
}

// A log the agent may not read is skipped with one warning, not in
// silence, so a permission problem doesn't look like a quiet app.
func TestShipperWarnsAboutLogsItCantRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read anything, so nothing is locked out")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	os.MkdirAll(locked, 0o755)
	appendFile(t, filepath.Join(locked, "app.log"), "hidden\n")
	secret := filepath.Join(dir, "open", "secret.log")
	os.MkdirAll(filepath.Dir(secret), 0o755)
	appendFile(t, secret, "hidden\n")
	os.Chmod(locked, 0o000)
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	os.Chmod(secret, 0o000)

	var out bytes.Buffer
	cfg := Config{Root: "/", Journal: "off", PodLogs: "off", StateDir: filepath.Join(dir, "state"), Logs: []string{
		filepath.Join(locked, "*.log"),
		filepath.Join(dir, "open", "*.log"),
		filepath.Join(dir, "not-yet", "*.log"),
	}}
	s := newLogShipper(cfg, "web-1", nil, slog.New(slog.NewTextHandler(&out, nil)))
	now := time.Now()
	s.scan(now)
	s.scan(now.Add(scanEvery))

	got := out.String()
	if strings.Count(got, "can't open a log folder") != 1 || !strings.Contains(got, "path="+locked) {
		t.Errorf("want one warning about the locked folder, got:\n%s", got)
	}
	if strings.Count(got, "can't open a log file") != 1 || !strings.Contains(got, "path="+secret) {
		t.Errorf("want one warning about the locked file, got:\n%s", got)
	}
	if strings.Contains(got, "not-yet") {
		t.Errorf("a folder that doesn't exist yet should stay quiet, got:\n%s", got)
	}

	// Once the agent may read the file, it ships it.
	os.Chmod(secret, 0o644)
	s.scan(now.Add(2 * scanEvery))
	if _, ok := s.tails[secret]; !ok {
		t.Errorf("the file should be tailed once it can be read")
	}
}

func TestTailUsesTheLinesOwnTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.log")
	appendFile(t, path, "")
	tl := &tail{path: path}
	read := time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC)
	tl.open(false, read)
	// Written ten minutes before the agent got to it, as after an outage.
	appendFile(t, path, `{"time":"2026-10-22T02:50:00.250Z","level":"info","msg":"request completed","status":500,"path":"/api/v1/clicks"}`+"\n"+
		"no time in this one\n")
	tl.poll(read.Add(time.Second), 100)
	got, _ := tl.poll(read.Add(3*time.Second), 100)
	if len(got) != 2 {
		t.Fatalf("got %q", messages(got))
	}
	l := got[0]
	if l.Ts != time.Date(2026, 10, 22, 2, 50, 0, 25e7, time.UTC).UnixMilli() || l.Message != "request completed" || l.Level != "error" ||
		l.Attrs["status"] != "500" || l.Attrs["path"] != "/api/v1/clicks" {
		t.Errorf("json line = %+v", l)
	}
	if got[1].Ts != read.Add(3*time.Second).UnixMilli() {
		t.Errorf("a line without a time should get the read time, got %d", got[1].Ts)
	}
}

func TestTailLearnsTheFilesZone(t *testing.T) {
	defer func(l *time.Location) { time.Local = l }(time.Local)
	time.Local = time.UTC // the agent's machine runs on UTC...
	path := filepath.Join(t.TempDir(), "laravel.log")
	appendFile(t, path, "")
	tl := &tail{path: path}
	real := time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC)
	tl.open(false, real)
	// ...but the app writes Chicago wall-clock time, with no zone.
	appendFile(t, path, "[2026-10-21 21:59:00] production.INFO: one\n[2026-10-21 22:00:00] production.INFO: two\n")
	os.Chtimes(path, real, real)
	tl.poll(real.Add(time.Second), 100)             // first reading
	got, _ := tl.poll(real.Add(3*time.Second), 100) // agrees, so it's learned
	if len(got) != 2 || !tl.zoneSet || tl.zone != -5*time.Hour {
		t.Fatalf("got %q, zone %v set %v", messages(got), tl.zone, tl.zoneSet)
	}
	if got[0].Ts != real.Add(-time.Minute).UnixMilli() || got[1].Ts != real.UnixMilli() {
		t.Errorf("times = %v, %v", time.UnixMilli(got[0].Ts).UTC(), time.UnixMilli(got[1].Ts).UTC())
	}
	if st := tl.state(); st.Zone != -5*3600 || !st.ZoneSet {
		t.Errorf("zone not saved: %+v", st)
	}
}

func TestShipperMasksSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api.log")
	appendFile(t, path, "")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := Config{Root: "/", Logs: []string{path}, Journal: "off", PodLogs: "off", RedactKeys: []string{"email"}}
	s := newLogShipper(cfg, "api-1", nil, quiet)
	now := time.Now()
	s.scan(now)
	appendFile(t, path, `{"msg":"signup","email":"pat@example.com","body":{"password":"hunter2"}}`+"\n"+`GET /reset?token=abc123 200`+"\n")
	s.collect(now.Add(time.Second))
	batch, _, _ := s.collect(now.Add(3 * time.Second))
	if len(batch) != 2 || batch[0].Attrs["email"] != "[redacted]" || batch[0].Attrs["body.password"] != "[redacted]" ||
		batch[1].Message != "GET /reset?token=[redacted] 200" {
		t.Errorf("batch = %+v", batch)
	}

	cfg.Redact = "off"
	s = newLogShipper(cfg, "api-1", nil, quiet)
	if s.redact != nil {
		t.Error("redact=off still masks")
	}
}

func TestParseJournalJSON(t *testing.T) {
	e, ok := parseJournal([]byte(`{"__CURSOR":"c","__REALTIME_TIMESTAMP":"1792000000123456","PRIORITY":"6","SYSLOG_IDENTIFIER":"api","_PID":"7",` +
		`"MESSAGE":"{\"level\":\"warn\",\"msg\":\"slow request\",\"duration_ms\":1830}"}`))
	if !ok || e.line.Message != "slow request" || e.line.Level != "warn" || e.line.Attrs["duration_ms"] != "1830" || e.line.Attrs["pid"] != "7" ||
		e.line.Ts != 1_792_000_000_123 {
		t.Errorf("journal json = %+v", e.line)
	}
}

func TestTailIgnoresGapsThatArentZones(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, path, "")
	tl := &tail{path: path}
	real := time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC)
	tl.open(false, real)
	// Ten minutes of old lines copied in at once: the gap is not a zone.
	appendFile(t, path, "2026-10-22 02:50:00 copied\n2026-10-22 02:50:02 copied\n")
	os.Chtimes(path, real, real)
	tl.poll(real.Add(time.Second), 100)
	got, _ := tl.poll(real.Add(3*time.Second), 100)
	if tl.zoneSet && tl.zone != 0 {
		t.Errorf("learned zone %v from a ten-minute gap", tl.zone)
	}
	defer func(l *time.Location) { time.Local = l }(time.Local)
	if len(got) != 2 {
		t.Fatalf("got %q", messages(got))
	}
	// A wrong learned zone falls back to local time or UTC, not read time.
	time.Local = time.UTC
	tl.zone, tl.zoneSet = -15*time.Minute, true
	if ts := tl.stamp(logparse.Stamp{Time: real.Add(-2 * time.Minute)}, real); !ts.Equal(real.Add(-2 * time.Minute)) {
		t.Errorf("stamp with a bad zone = %v", ts)
	}
}
