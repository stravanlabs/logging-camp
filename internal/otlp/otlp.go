// Package otlp reads OpenTelemetry log exports (OTLP over HTTP, as
// protobuf or JSON) into Logging Camp log payloads. It decodes the few
// messages it needs by hand rather than pulling in the protobuf and gRPC
// libraries.
package otlp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

var ErrBad = errors.New("malformed OTLP payload")

type resourceLogs struct {
	attrs  map[string]any
	scopes []scopeLogs
}

type scopeLogs struct {
	name    string
	records []record
}

type record struct {
	timeNano, observedNano uint64
	severity               int
	severityText           string
	body                   any
	attrs                  map[string]any
	traceID, spanID        string // hex
	eventName              string
}

// DecodeLogs reads an ExportLogsServiceRequest. A JSON content type means
// OTLP/JSON; anything else is read as protobuf, the OTLP default.
func DecodeLogs(body []byte, contentType string) ([]model.LogPayload, error) {
	var rls []resourceLogs
	var err error
	if strings.Contains(contentType, "json") {
		rls, err = decodeJSON(body)
	} else {
		rls, err = newDecoder().decodeProto(body)
	}
	if err != nil {
		return nil, err
	}
	return payloads(rls), nil
}

// resourceTags are the resource attributes kept as stream tags. Other
// resource attributes (SDK versions, process IDs) are dropped: they would
// split streams without helping anyone find a line.
var resourceTags = map[string]string{
	"service.name":                "service",
	"service.version":             "version",
	"deployment.environment.name": "env",
	"deployment.environment":      "env",
	"k8s.namespace.name":          "namespace",
	"k8s.pod.name":                "pod",
	"k8s.container.name":          "container",
}

func payloads(rls []resourceLogs) []model.LogPayload {
	byHost := map[string]*model.LogPayload{}
	var order []string
	for _, rl := range rls {
		host := hostName(rl.attrs)
		p, ok := byHost[host]
		if !ok {
			p = &model.LogPayload{Host: host}
			byHost[host] = p
			order = append(order, host)
		}
		tags := map[string]string{}
		for attr, tag := range resourceTags {
			if v := str(rl.attrs[attr]); v != "" {
				tags[tag] = v
			}
		}
		for _, sc := range rl.scopes {
			source := tags["service"]
			if source == "" || source == "unknown_service" {
				source = sc.name
			}
			for _, r := range sc.records {
				msg := bodyText(r.body)
				if msg == "" {
					msg = r.eventName
				}
				level := logparse.NormalizeLevel(r.severityText)
				if level == "" {
					level = severityLevel(r.severity)
				}
				ts := r.timeNano
				if ts == 0 {
					ts = r.observedNano
				}
				attrs := map[string]string{}
				flatten(attrs, "", r.attrs)
				if r.traceID != "" {
					attrs["trace_id"] = r.traceID
				}
				if r.spanID != "" {
					attrs["span_id"] = r.spanID
				}
				if r.eventName != "" && msg != r.eventName {
					attrs["event"] = r.eventName
				}
				p.Lines = append(p.Lines, model.LogLine{
					Ts: int64(ts / 1e6), Source: source, Level: level, Message: msg, Tags: tags, Attrs: attrs,
				})
			}
		}
	}
	out := make([]model.LogPayload, 0, len(order))
	for _, h := range order {
		out = append(out, *byHost[h])
	}
	return out
}

// hostName picks the machine a resource ran on, made safe as a host name.
// Pod names and service.instance.id are left out on purpose: they change on
// every deploy or restart, so each one would show up as a new host.
func hostName(attrs map[string]any) string {
	for _, k := range []string{"host.name", "k8s.node.name"} {
		v := strings.Map(func(r rune) rune {
			if r == '.' || r == '_' || r == '-' || r == ':' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return '-'
		}, str(attrs[k]))
		if model.ValidName(v) {
			return v
		}
	}
	return "otlp"
}

// severityLevel maps OTLP SeverityNumber: 1-8 trace and debug, 9-12 info,
// 13-16 warn, 17-24 error and fatal.
func severityLevel(n int) string {
	switch {
	case n <= 0:
		return ""
	case n <= 8:
		return logparse.Debug
	case n <= 12:
		return logparse.Info
	case n <= 16:
		return logparse.Warn
	}
	return logparse.Error
}

func bodyText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case map[string]any, []any:
		b, _ := json.Marshal(x)
		return string(b)
	}
	return str(v)
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case []byte:
		return base64.StdEncoding.EncodeToString(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// flatten turns nested attributes into dotted keys: {"http": {"status": 500}}
// becomes "http.status" = "500".
func flatten(out map[string]string, prefix string, attrs map[string]any) {
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if m, ok := attrs[k].(map[string]any); ok {
			flatten(out, prefix+k+".", m)
			continue
		}
		out[prefix+k] = str(attrs[k])
	}
}

// ---------- protobuf ----------

// A request may hold at most this many protobuf fields, or this many JSON
// tokens. Each one can cost an allocation, so without a limit a tiny
// gzipped request of millions of empty records used gigabytes of memory.
// At the limit a request takes about 200 MB. OpenTelemetry senders batch
// 512 to 8192 records by default, and 8192 typical records are about 380k
// fields.
const (
	maxFields     = 500_000
	maxJSONTokens = 1_000_000
)

// ErrTooBig means a request holds too many items to decode safely.
var ErrTooBig = errors.New("too many items in one OTLP request; send smaller batches")

// decoder reads one protobuf request and counts the fields it visits.
type decoder struct{ left int }

func newDecoder() *decoder { return &decoder{left: maxFields} }

// field calls fn for each field of a protobuf message. For varint and
// fixed-width fields n holds the value; for length-delimited ones, data.
func (d *decoder) fields(b []byte, fn func(num, wire int, n uint64, data []byte) error) error {
	for len(b) > 0 {
		if d.left--; d.left < 0 {
			return ErrTooBig
		}
		tag, k := binary.Uvarint(b)
		if k <= 0 {
			return ErrBad
		}
		b = b[k:]
		num, wire := int(tag>>3), int(tag&7)
		var n uint64
		var data []byte
		switch wire {
		case 0:
			if n, k = binary.Uvarint(b); k <= 0 {
				return ErrBad
			}
			b = b[k:]
		case 1:
			if len(b) < 8 {
				return ErrBad
			}
			n, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, k := binary.Uvarint(b)
			if k <= 0 || l > uint64(len(b)-k) {
				return ErrBad
			}
			data, b = b[k:k+int(l)], b[k+int(l):]
		case 5:
			if len(b) < 4 {
				return ErrBad
			}
			n, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return ErrBad // groups were never used by OTLP
		}
		if err := fn(num, wire, n, data); err != nil {
			return err
		}
	}
	return nil
}

func (d *decoder) decodeProto(b []byte) ([]resourceLogs, error) {
	var out []resourceLogs
	err := d.fields(b, func(num, wire int, _ uint64, data []byte) error {
		if num != 1 || wire != 2 {
			return nil
		}
		rl := resourceLogs{attrs: map[string]any{}}
		err := d.fields(data, func(num, wire int, _ uint64, data []byte) error {
			switch {
			case num == 1 && wire == 2: // Resource
				return d.fields(data, func(num, wire int, _ uint64, data []byte) error {
					if num == 1 && wire == 2 {
						return d.protoKV(data, rl.attrs, 0)
					}
					return nil
				})
			case num == 2 && wire == 2: // ScopeLogs
				sc, err := d.protoScope(data)
				rl.scopes = append(rl.scopes, sc)
				return err
			}
			return nil
		})
		out = append(out, rl)
		return err
	})
	return out, err
}

func (d *decoder) protoScope(b []byte) (scopeLogs, error) {
	var sc scopeLogs
	err := d.fields(b, func(num, wire int, _ uint64, data []byte) error {
		switch {
		case num == 1 && wire == 2: // InstrumentationScope
			return d.fields(data, func(num, wire int, _ uint64, data []byte) error {
				if num == 1 && wire == 2 {
					sc.name = string(data)
				}
				return nil
			})
		case num == 2 && wire == 2: // LogRecord
			r, err := d.protoRecord(data)
			sc.records = append(sc.records, r)
			return err
		}
		return nil
	})
	return sc, err
}

func (d *decoder) protoRecord(b []byte) (record, error) {
	r := record{attrs: map[string]any{}}
	err := d.fields(b, func(num, wire int, n uint64, data []byte) error {
		var err error
		switch num {
		case 1:
			r.timeNano = n
		case 11:
			r.observedNano = n
		case 2:
			r.severity = int(n)
		case 3:
			r.severityText = string(data)
		case 5:
			r.body, err = d.protoAny(data, 0)
		case 6:
			err = d.protoKV(data, r.attrs, 0)
		case 9:
			r.traceID = hex.EncodeToString(data)
		case 10:
			r.spanID = hex.EncodeToString(data)
		case 12:
			r.eventName = string(data)
		}
		return err
	})
	return r, err
}

const maxDepth = 16

func (d *decoder) protoKV(b []byte, into map[string]any, depth int) error {
	var key string
	var val any
	err := d.fields(b, func(num, wire int, _ uint64, data []byte) error {
		var err error
		switch {
		case num == 1 && wire == 2:
			key = string(data)
		case num == 2 && wire == 2:
			val, err = d.protoAny(data, depth+1)
		}
		return err
	})
	if err == nil && key != "" {
		into[key] = val
	}
	return err
}

func (d *decoder) protoAny(b []byte, depth int) (any, error) {
	if depth > maxDepth {
		return nil, ErrBad
	}
	var v any
	err := d.fields(b, func(num, wire int, n uint64, data []byte) error {
		switch num {
		case 1:
			v = string(data)
		case 2:
			v = n != 0
		case 3:
			v = int64(n)
		case 4:
			v = math.Float64frombits(n)
		case 5: // ArrayValue
			var arr []any
			err := d.fields(data, func(num, wire int, _ uint64, data []byte) error {
				if num != 1 || wire != 2 {
					return nil
				}
				x, err := d.protoAny(data, depth+1)
				arr = append(arr, x)
				return err
			})
			v = arr
			return err
		case 6: // KeyValueList
			m := map[string]any{}
			err := d.fields(data, func(num, wire int, _ uint64, data []byte) error {
				if num == 1 && wire == 2 {
					return d.protoKV(data, m, depth+1)
				}
				return nil
			})
			v = m
			return err
		case 7:
			v = append([]byte(nil), data...)
		}
		return nil
	})
	return v, err
}

// ---------- JSON ----------

type jsonRequest struct {
	ResourceLogs []struct {
		Resource struct {
			Attributes []jsonKV `json:"attributes"`
		} `json:"resource"`
		ScopeLogs []struct {
			Scope struct {
				Name string `json:"name"`
			} `json:"scope"`
			LogRecords []struct {
				TimeUnixNano         flexInt  `json:"timeUnixNano"`
				ObservedTimeUnixNano flexInt  `json:"observedTimeUnixNano"`
				SeverityNumber       int      `json:"severityNumber"`
				SeverityText         string   `json:"severityText"`
				Body                 jsonAny  `json:"body"`
				Attributes           []jsonKV `json:"attributes"`
				TraceID              string   `json:"traceId"`
				SpanID               string   `json:"spanId"`
				EventName            string   `json:"eventName"`
			} `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

type jsonKV struct {
	Key   string  `json:"key"`
	Value jsonAny `json:"value"`
}

type jsonAny struct {
	StringValue *string  `json:"stringValue"`
	BoolValue   *bool    `json:"boolValue"`
	IntValue    *flexInt `json:"intValue"`
	DoubleValue *float64 `json:"doubleValue"`
	BytesValue  *string  `json:"bytesValue"`
	ArrayValue  *struct {
		Values []jsonAny `json:"values"`
	} `json:"arrayValue"`
	KvlistValue *struct {
		Values []jsonKV `json:"values"`
	} `json:"kvlistValue"`
}

func (a jsonAny) value() any {
	switch {
	case a.StringValue != nil:
		return *a.StringValue
	case a.BoolValue != nil:
		return *a.BoolValue
	case a.IntValue != nil:
		return int64(*a.IntValue)
	case a.DoubleValue != nil:
		return *a.DoubleValue
	case a.BytesValue != nil:
		b, _ := base64.StdEncoding.DecodeString(*a.BytesValue)
		return b
	case a.ArrayValue != nil:
		out := make([]any, len(a.ArrayValue.Values))
		for i, v := range a.ArrayValue.Values {
			out[i] = v.value()
		}
		return out
	case a.KvlistValue != nil:
		return kvMap(a.KvlistValue.Values)
	}
	return nil
}

func kvMap(kvs []jsonKV) map[string]any {
	m := make(map[string]any, len(kvs))
	for _, kv := range kvs {
		if kv.Key != "" {
			m[kv.Key] = kv.Value.value()
		}
	}
	return m
}

// flexInt accepts the 64-bit integers OTLP/JSON sends as strings, and
// plain numbers from clients that don't.
type flexInt uint64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		*f = flexInt(n)
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt(n)
		return nil
	}
	x, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexInt(x)
	return nil
}

// checkJSONSize refuses a JSON body with more than maxJSONTokens tokens,
// before json.Unmarshal builds all of it in memory. Counting tokens keeps
// little in memory at once.
func checkJSONSize(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	for n := 0; ; n++ {
		if n > maxJSONTokens {
			return ErrTooBig
		}
		if _, err := dec.Token(); err == io.EOF {
			return nil
		} else if err != nil {
			return ErrBad
		}
	}
}

func decodeJSON(b []byte) ([]resourceLogs, error) {
	if err := checkJSONSize(b); err != nil {
		return nil, err
	}
	var req jsonRequest
	if err := json.Unmarshal(b, &req); err != nil {
		return nil, errors.Join(ErrBad, err)
	}
	var out []resourceLogs
	for _, rl := range req.ResourceLogs {
		r := resourceLogs{attrs: kvMap(rl.Resource.Attributes)}
		for _, sl := range rl.ScopeLogs {
			sc := scopeLogs{name: sl.Scope.Name}
			for _, lr := range sl.LogRecords {
				sc.records = append(sc.records, record{
					timeNano:     uint64(lr.TimeUnixNano),
					observedNano: uint64(lr.ObservedTimeUnixNano),
					severity:     lr.SeverityNumber,
					severityText: lr.SeverityText,
					body:         lr.Body.value(),
					attrs:        kvMap(lr.Attributes),
					traceID:      strings.ToLower(lr.TraceID),
					spanID:       strings.ToLower(lr.SpanID),
					eventName:    lr.EventName,
				})
			}
			r.scopes = append(r.scopes, sc)
		}
		out = append(out, r)
	}
	return out, nil
}
