package otlp

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/model"
)

var spanKinds = []string{"internal", "internal", "server", "client", "producer", "consumer"}

const statusError = 2

type rawSpan struct {
	traceID, spanID, parentID string // hex
	name                      string
	kind                      int
	start, end                uint64 // unix nanoseconds
	attrs                     map[string]any
	events                    []rawEvent
	statusCode                int
	statusMsg                 string
}

type rawEvent struct {
	time  uint64
	name  string
	attrs map[string]any
}

type resourceSpans struct {
	attrs map[string]any
	spans []rawSpan
}

// DecodeTraces reads an ExportTraceServiceRequest, in protobuf or (with a
// JSON content type) OTLP/JSON.
func DecodeTraces(body []byte, contentType string) ([]model.Span, error) {
	var rss []resourceSpans
	var err error
	if strings.Contains(contentType, "json") {
		rss, err = decodeTracesJSON(body)
	} else {
		rss, err = newDecoder().decodeTracesProto(body)
	}
	if err != nil {
		return nil, err
	}
	var out []model.Span
	for _, rs := range rss {
		service := str(rs.attrs["service.name"])
		host := ""
		if _, ok := rs.attrs["host.name"]; ok {
			host = hostName(rs.attrs)
		} else if _, ok := rs.attrs["k8s.node.name"]; ok {
			host = hostName(rs.attrs)
		}
		// Resource attributes say where a span ran, such as the pod and
		// version; SDK details are left out.
		base := map[string]any{}
		for k, v := range rs.attrs {
			if k != "service.name" && !strings.HasPrefix(k, "telemetry.") && !strings.HasPrefix(k, "process.command") {
				base[k] = v
			}
		}
		for _, r := range rs.spans {
			sp := model.Span{
				TraceID: r.traceID, SpanID: r.spanID, ParentID: r.parentID,
				Service: service, Host: host, Name: r.name, Kind: "internal",
				Start: int64(r.start / 1000), Error: r.statusCode == statusError, Status: r.statusMsg,
				Attrs: map[string]string{},
			}
			if r.kind > 0 && r.kind < len(spanKinds) {
				sp.Kind = spanKinds[r.kind]
			}
			if r.end > r.start {
				sp.Duration = int64((r.end - r.start) / 1000)
			}
			if sp.ParentID == strings.Repeat("0", 16) {
				sp.ParentID = ""
			}
			flatten(sp.Attrs, "", base)
			flatten(sp.Attrs, "", r.attrs)
			for _, e := range r.events {
				ev := model.SpanEvent{Time: int64(e.time / 1000), Name: e.name, Attrs: map[string]string{}}
				flatten(ev.Attrs, "", e.attrs)
				// An exception says best what went wrong.
				if sp.Error && sp.Status == "" && e.name == "exception" {
					sp.Status = strings.TrimPrefix(ev.Attrs["exception.type"]+": "+ev.Attrs["exception.message"], ": ")
				}
				sp.Events = append(sp.Events, ev)
			}
			out = append(out, sp)
		}
	}
	return out, nil
}

// ---------- protobuf ----------

func (d *decoder) decodeTracesProto(b []byte) ([]resourceSpans, error) {
	var out []resourceSpans
	err := d.fields(b, func(num, wire int, _ uint64, data []byte) error {
		if num != 1 || wire != 2 {
			return nil
		}
		rs := resourceSpans{attrs: map[string]any{}}
		err := d.fields(data, func(num, wire int, _ uint64, data []byte) error {
			switch {
			case num == 1 && wire == 2: // Resource
				return d.fields(data, func(num, wire int, _ uint64, data []byte) error {
					if num == 1 && wire == 2 {
						return d.protoKV(data, rs.attrs, 0)
					}
					return nil
				})
			case num == 2 && wire == 2: // ScopeSpans
				return d.fields(data, func(num, wire int, _ uint64, data []byte) error {
					if num != 2 || wire != 2 {
						return nil
					}
					sp, err := d.protoSpan(data)
					rs.spans = append(rs.spans, sp)
					return err
				})
			}
			return nil
		})
		out = append(out, rs)
		return err
	})
	return out, err
}

func (d *decoder) protoSpan(b []byte) (rawSpan, error) {
	sp := rawSpan{attrs: map[string]any{}}
	err := d.fields(b, func(num, wire int, n uint64, data []byte) error {
		switch num {
		case 1:
			sp.traceID = hex.EncodeToString(data)
		case 2:
			sp.spanID = hex.EncodeToString(data)
		case 4:
			sp.parentID = hex.EncodeToString(data)
		case 5:
			sp.name = string(data)
		case 6:
			sp.kind = int(n)
		case 7:
			sp.start = n
		case 8:
			sp.end = n
		case 9:
			return d.protoKV(data, sp.attrs, 0)
		case 11:
			e := rawEvent{attrs: map[string]any{}}
			err := d.fields(data, func(num, wire int, n uint64, data []byte) error {
				switch num {
				case 1:
					e.time = n
				case 2:
					e.name = string(data)
				case 3:
					return d.protoKV(data, e.attrs, 0)
				}
				return nil
			})
			sp.events = append(sp.events, e)
			return err
		case 15:
			return d.fields(data, func(num, wire int, n uint64, data []byte) error {
				switch num {
				case 2:
					sp.statusMsg = string(data)
				case 3:
					sp.statusCode = int(n)
				}
				return nil
			})
		}
		return nil
	})
	return sp, err
}

// ---------- JSON ----------

type jsonTracesRequest struct {
	ResourceSpans []struct {
		Resource struct {
			Attributes []jsonKV `json:"attributes"`
		} `json:"resource"`
		ScopeSpans []struct {
			Spans []struct {
				TraceID           string   `json:"traceId"`
				SpanID            string   `json:"spanId"`
				ParentSpanID      string   `json:"parentSpanId"`
				Name              string   `json:"name"`
				Kind              jsonEnum `json:"kind"`
				StartTimeUnixNano flexInt  `json:"startTimeUnixNano"`
				EndTimeUnixNano   flexInt  `json:"endTimeUnixNano"`
				Attributes        []jsonKV `json:"attributes"`
				Events            []struct {
					TimeUnixNano flexInt  `json:"timeUnixNano"`
					Name         string   `json:"name"`
					Attributes   []jsonKV `json:"attributes"`
				} `json:"events"`
				Status struct {
					Code    jsonEnum `json:"code"`
					Message string   `json:"message"`
				} `json:"status"`
			} `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

// jsonEnum reads an enum sent as a number or by name, such as
// SPAN_KIND_SERVER or AGGREGATION_TEMPORALITY_DELTA.
type jsonEnum int

var enumNames = map[string]int{
	"SPAN_KIND_INTERNAL": 1, "SPAN_KIND_SERVER": 2, "SPAN_KIND_CLIENT": 3, "SPAN_KIND_PRODUCER": 4, "SPAN_KIND_CONSUMER": 5,
	"STATUS_CODE_OK": 1, "STATUS_CODE_ERROR": 2,
	"AGGREGATION_TEMPORALITY_DELTA": temporalityDelta, "AGGREGATION_TEMPORALITY_CUMULATIVE": temporalityCumulative,
}

func (e *jsonEnum) UnmarshalJSON(b []byte) error {
	if b[0] == '"' {
		*e = jsonEnum(enumNames[strings.Trim(string(b), `"`)])
		return nil
	}
	var n int
	err := json.Unmarshal(b, &n)
	*e = jsonEnum(n)
	return err
}

func decodeTracesJSON(b []byte) ([]resourceSpans, error) {
	if err := checkJSONSize(b); err != nil {
		return nil, err
	}
	var req jsonTracesRequest
	if err := json.Unmarshal(b, &req); err != nil {
		return nil, errors.Join(ErrBad, err)
	}
	var out []resourceSpans
	for _, rs := range req.ResourceSpans {
		r := resourceSpans{attrs: kvMap(rs.Resource.Attributes)}
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				sp := rawSpan{
					traceID: strings.ToLower(s.TraceID), spanID: strings.ToLower(s.SpanID), parentID: strings.ToLower(s.ParentSpanID),
					name: s.Name, kind: int(s.Kind), start: uint64(s.StartTimeUnixNano), end: uint64(s.EndTimeUnixNano),
					attrs: kvMap(s.Attributes), statusCode: int(s.Status.Code), statusMsg: s.Status.Message,
				}
				for _, e := range s.Events {
					sp.events = append(sp.events, rawEvent{time: uint64(e.TimeUnixNano), name: e.Name, attrs: kvMap(e.Attributes)})
				}
				r.spans = append(r.spans, sp)
			}
		}
		out = append(out, r)
	}
	return out, nil
}
