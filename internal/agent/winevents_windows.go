package agent

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

// winEvents ships Windows Event Log entries, the way journal.go ships the
// systemd journal. It reads each channel (Application, System, ...) through
// the Windows Event Log API, remembers the newest record the server has in
// winevents-state.json, and starts from "now" the first time so old history
// isn't replayed.
//
// Settings are environment variables, see winconfig_windows.go.
type winEvents struct {
	log      *slog.Logger
	channels []string
	maxLevel int // 3 warning, 4 information, 5 everything
	stateDir string

	ch      chan winEntry
	fetched map[string]uint64 // newest record queued, per channel

	mu        sync.Mutex
	committed map[string]uint64 // newest record the server has
	pending   []model.LogLine
	pendingID map[string]uint64
	meta      map[string]windows.Handle // publisher metadata, for message text
}

type winEntry struct {
	line    model.LogLine
	channel string
	id      uint64
}

var (
	wevtapi                  = syscall.NewLazyDLL("wevtapi.dll")
	procEvtQuery             = wevtapi.NewProc("EvtQuery")
	procEvtNext              = wevtapi.NewProc("EvtNext")
	procEvtRender            = wevtapi.NewProc("EvtRender")
	procEvtClose             = wevtapi.NewProc("EvtClose")
	procEvtOpenPublisherMeta = wevtapi.NewProc("EvtOpenPublisherMetadata")
	procEvtFormatMessage     = wevtapi.NewProc("EvtFormatMessage")
)

const (
	evtQueryChannelPath     = 0x1
	evtQueryForward         = 0x100
	evtQueryReverse         = 0x200
	evtRenderEventXML       = 1
	evtFormatMessageEvent   = 1
	errorNoMoreItems        = 259
	errorInsufficientBuffer = 122
	fetchPerChannel         = 500
	eventPollEvery          = 5 * time.Second
	eventQueueSize          = 2000
)

// platformLogSources returns the Windows Event Log source when
// LOGGINGCAMP_WIN_EVENTS names channels.
func platformLogSources(cfg Config, log *slog.Logger) []logSource {
	channels := winList("LOGGINGCAMP_WIN_EVENTS")
	if len(channels) == 0 {
		return nil
	}
	w := &winEvents{
		log: log, channels: channels, stateDir: cfg.StateDir,
		ch:      make(chan winEntry, eventQueueSize),
		fetched: map[string]uint64{}, committed: map[string]uint64{},
		pendingID: map[string]uint64{}, meta: map[string]windows.Handle{},
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LOGGINGCAMP_WIN_EVENT_LEVEL"))) {
	case "all":
		w.maxLevel = 5
	case "info", "information":
		w.maxLevel = 4
	default:
		w.maxLevel = 3
	}
	w.loadState()
	log.Info("shipping Windows Event Log", "channels", strings.Join(channels, ","), "max_level", w.maxLevel)
	return []logSource{w}
}

func (w *winEvents) statePath() string {
	if w.stateDir == "" {
		return ""
	}
	return filepath.Join(w.stateDir, "winevents-state.json")
}

func (w *winEvents) loadState() {
	p := w.statePath()
	if p == "" {
		return
	}
	var st struct {
		Channels map[string]uint64 `json:"channels"`
	}
	if raw, err := os.ReadFile(p); err == nil && json.Unmarshal(raw, &st) == nil {
		for ch, id := range st.Channels {
			w.committed[ch], w.fetched[ch] = id, id
		}
	}
}

func (w *winEvents) saveState() {
	p := w.statePath()
	if p == "" {
		return
	}
	raw, _ := json.Marshal(map[string]any{"channels": w.committed, "saved_at": time.Now()})
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		os.Rename(tmp, p)
	}
}

func (w *winEvents) run(ctx context.Context) {
	defer func() {
		for _, h := range w.meta {
			if h != 0 {
				evtClose(h)
			}
		}
	}()
	live := append([]string(nil), w.channels...)
	for ctx.Err() == nil {
		var next []string
		for _, ch := range live {
			if _, known := w.fetched[ch]; !known {
				// First run on this channel: start from the newest record.
				id, err := latestRecordID(ch)
				if err != nil {
					w.log.Warn("can't read this Windows event log, skipping it", "channel", ch, "err", err)
					continue
				}
				w.fetched[ch] = id
				w.mu.Lock()
				w.committed[ch] = id
				w.mu.Unlock()
			}
			if err := w.fetch(ctx, ch); err != nil && ctx.Err() == nil {
				w.log.Warn("Windows event log read failed", "channel", ch, "err", err)
			}
			next = append(next, ch)
		}
		live = next
		select {
		case <-ctx.Done():
			return
		case <-time.After(eventPollEvery):
		}
	}
}

// fetch queues the events newer than the last one seen in a channel. It
// blocks while the queue is full, so the Event Log holds the backlog.
func (w *winEvents) fetch(ctx context.Context, channel string) error {
	h, err := evtQuery(channel, w.query(w.fetched[channel]), evtQueryChannelPath|evtQueryForward)
	if err != nil {
		return err
	}
	defer evtClose(h)
	for n := 0; n < fetchPerChannel; {
		evs, err := evtNext(h, 50)
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			return nil
		}
		for _, ev := range evs {
			entry, ok := w.entry(channel, ev)
			evtClose(ev)
			n++
			if !ok {
				continue
			}
			select {
			case w.ch <- entry:
				w.fetched[channel] = entry.id
			case <-ctx.Done():
				return nil
			}
		}
	}
	return nil
}

func (w *winEvents) query(after uint64) string {
	if w.maxLevel >= 5 {
		return fmt.Sprintf("*[System[EventRecordID > %d]]", after)
	}
	// Level 0 is "always log", used by audit events. It's left out unless
	// everything is wanted, since the Security log can make millions.
	return fmt.Sprintf("*[System[(Level>=1 and Level<=%d) and EventRecordID > %d]]", w.maxLevel, after)
}

func (w *winEvents) poll(maxLines, maxBytes int) []model.LogLine {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) > 0 {
		return w.pending
	}
	size := 0
	for len(w.pending) < maxLines && size < maxBytes {
		select {
		case e := <-w.ch:
			w.pending = append(w.pending, e.line)
			w.pendingID[e.channel] = e.id
			size += len(e.line.Message)
		default:
			return w.pending
		}
	}
	return w.pending
}

func (w *winEvents) commit() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch, id := range w.pendingID {
		w.committed[ch] = id
	}
	w.pending, w.pendingID = nil, map[string]uint64{}
	w.saveState()
}

// eventXML is the part of an event's XML this reads.
type eventXML struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		} `xml:"Provider"`
		EventID       string `xml:"EventID"`
		Level         int    `xml:"Level"`
		EventRecordID uint64 `xml:"EventRecordID"`
		TimeCreated   struct {
			SystemTime string `xml:"SystemTime,attr"`
		} `xml:"TimeCreated"`
	} `xml:"System"`
	EventData struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"Data"`
	} `xml:"EventData"`
}

func (w *winEvents) entry(channel string, ev windows.Handle) (winEntry, bool) {
	raw, err := evtRenderXML(ev)
	if err != nil {
		return winEntry{}, false
	}
	var x eventXML
	if xml.Unmarshal([]byte(raw), &x) != nil || x.System.EventRecordID == 0 {
		return winEntry{}, false
	}
	provider := x.System.Provider.Name
	msg := w.message(provider, ev)
	if msg == "" {
		var parts []string
		for _, d := range x.EventData.Data {
			if v := strings.TrimSpace(d.Value); v != "" {
				parts = append(parts, v)
			}
		}
		msg = strings.Join(parts, " ")
	}
	if msg == "" {
		msg = "event " + x.System.EventID
	}
	level := logparse.Info
	switch x.System.Level {
	case 1, 2:
		level = logparse.Error
	case 3:
		level = logparse.Warn
	case 5:
		level = logparse.Debug
	}
	line := model.LogLine{
		Source:  provider,
		Level:   level,
		Message: logparse.Truncate(logparse.Sanitize(msg)),
		Tags:    map[string]string{"channel": channel},
		Attrs:   map[string]string{"event_id": strings.TrimSpace(x.System.EventID)},
	}
	if t, err := time.Parse(time.RFC3339Nano, x.System.TimeCreated.SystemTime); err == nil {
		line.Ts = t.UnixMilli()
	}
	return winEntry{line: line, channel: channel, id: x.System.EventRecordID}, true
}

// message formats an event's text the way Event Viewer does.
func (w *winEvents) message(provider string, ev windows.Handle) string {
	meta, ok := w.meta[provider]
	if !ok {
		p, err := windows.UTF16PtrFromString(provider)
		if err == nil {
			r, _, _ := procEvtOpenPublisherMeta.Call(0, uintptr(unsafe.Pointer(p)), 0, 0, 0)
			meta = windows.Handle(r)
		}
		w.meta[provider] = meta
	}
	if meta == 0 {
		return ""
	}
	var used uint32
	procEvtFormatMessage.Call(uintptr(meta), uintptr(ev), 0, 0, 0, evtFormatMessageEvent, 0, 0, uintptr(unsafe.Pointer(&used)))
	if used == 0 || used > 1<<20 {
		return ""
	}
	buf := make([]uint16, used)
	r, _, _ := procEvtFormatMessage.Call(uintptr(meta), uintptr(ev), 0, 0, 0, evtFormatMessageEvent,
		uintptr(used), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)))
	if r == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf))
}

// latestRecordID returns the newest record number in a channel, or 0 if it's
// empty.
func latestRecordID(channel string) (uint64, error) {
	h, err := evtQuery(channel, "*", evtQueryChannelPath|evtQueryReverse)
	if err != nil {
		return 0, err
	}
	defer evtClose(h)
	evs, err := evtNext(h, 1)
	if err != nil || len(evs) == 0 {
		return 0, err
	}
	defer evtClose(evs[0])
	raw, err := evtRenderXML(evs[0])
	if err != nil {
		return 0, err
	}
	var x eventXML
	if err := xml.Unmarshal([]byte(raw), &x); err != nil {
		return 0, err
	}
	return x.System.EventRecordID, nil
}

func evtQuery(channel, query string, flags uint32) (windows.Handle, error) {
	c, err := windows.UTF16PtrFromString(channel)
	if err != nil {
		return 0, err
	}
	q, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return 0, err
	}
	r, _, e := procEvtQuery.Call(0, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(q)), uintptr(flags))
	if r == 0 {
		return 0, fmt.Errorf("EvtQuery: %w", e)
	}
	return windows.Handle(r), nil
}

// evtNext returns up to n event handles. Empty means no more events.
func evtNext(h windows.Handle, n int) ([]windows.Handle, error) {
	handles := make([]windows.Handle, n)
	var got uint32
	r, _, e := procEvtNext.Call(uintptr(h), uintptr(n), uintptr(unsafe.Pointer(&handles[0])), 1000, 0, uintptr(unsafe.Pointer(&got)))
	if r == 0 {
		if errors.Is(e, syscall.Errno(errorNoMoreItems)) || errors.Is(e, syscall.Errno(258)) { // no more items, or timeout
			return nil, nil
		}
		return nil, fmt.Errorf("EvtNext: %w", e)
	}
	return handles[:got], nil
}

func evtRenderXML(ev windows.Handle) (string, error) {
	var used, props uint32
	procEvtRender.Call(0, uintptr(ev), evtRenderEventXML, 0, 0, uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props)))
	if used == 0 || used > 4<<20 {
		return "", errors.New("EvtRender: no size")
	}
	buf := make([]uint16, used/2+1)
	r, _, e := procEvtRender.Call(0, uintptr(ev), evtRenderEventXML, uintptr(used),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props)))
	if r == 0 {
		return "", fmt.Errorf("EvtRender: %w", e)
	}
	return windows.UTF16ToString(buf), nil
}

func evtClose(h windows.Handle) { procEvtClose.Call(uintptr(h)) }
