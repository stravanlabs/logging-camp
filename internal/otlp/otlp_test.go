package otlp

import (
	"encoding/binary"
	"math"
	"testing"
)

// A minimal protobuf writer, enough to build test requests.
type pb []byte

func (p pb) tag(num, wire int) pb { return binary.AppendUvarint(p, uint64(num<<3|wire)) }

func (p pb) bytes(num int, b []byte) pb {
	return append(binary.AppendUvarint(p.tag(num, 2), uint64(len(b))), b...)
}

func (p pb) str(num int, s string) pb    { return p.bytes(num, []byte(s)) }
func (p pb) msg(num int, m pb) pb        { return p.bytes(num, m) }
func (p pb) varint(num int, v uint64) pb { return binary.AppendUvarint(p.tag(num, 0), v) }

func (p pb) fixed64(num int, v uint64) pb {
	return binary.LittleEndian.AppendUint64(p.tag(num, 1), v)
}

func kv(key string, val pb) pb { return pb{}.str(1, key).msg(2, val) }
func strVal(s string) pb       { return pb{}.str(1, s) }
func intVal(n int64) pb        { return pb{}.varint(3, uint64(n)) }
func doubleVal(f float64) pb   { return pb{}.fixed64(4, math.Float64bits(f)) }

func kvlist(kvs ...pb) pb {
	l := pb{}
	for _, x := range kvs {
		l = l.msg(1, x)
	}
	return pb{}.msg(6, l)
}

func TestDecodeProto(t *testing.T) {
	resource := pb{}.
		msg(1, kv("service.name", strVal("checkout"))).
		msg(1, kv("k8s.namespace.name", strVal("shop"))).
		msg(1, kv("k8s.pod.name", strVal("checkout-7d9f"))).
		msg(1, kv("host.name", strVal("ip-10-0-1-5.ec2.internal"))).
		msg(1, kv("telemetry.sdk.language", strVal("php")))
	rec := pb{}.
		fixed64(1, 1_792_000_000_123_456_789).
		varint(2, 17).
		str(3, "ERROR").
		msg(5, strVal("Payment failed")).
		msg(6, kv("order_id", intVal(42))).
		msg(6, kv("http", kvlist(kv("status", intVal(502)), kv("latency", doubleVal(1.5))))).
		bytes(9, []byte{0xde, 0xad, 0xbe, 0xef, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}).
		bytes(10, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	scope := pb{}.msg(1, pb{}.str(1, "app")).msg(2, rec).msg(2, pb{}.varint(2, 9).msg(5, kvlist(kv("event", strVal("login")))))
	req := pb{}.msg(1, pb{}.msg(1, resource).msg(2, scope))

	ps, err := DecodeLogs(req, "application/x-protobuf")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Host != "ip-10-0-1-5.ec2.internal" || len(ps[0].Lines) != 2 {
		t.Fatalf("payloads = %+v", ps)
	}
	l := ps[0].Lines[0]
	if l.Ts != 1_792_000_000_123 || l.Level != "error" || l.Message != "Payment failed" || l.Source != "checkout" {
		t.Errorf("line = %+v", l)
	}
	if l.Tags["service"] != "checkout" || l.Tags["namespace"] != "shop" || l.Tags["pod"] != "checkout-7d9f" || len(l.Tags) != 3 {
		t.Errorf("tags = %v", l.Tags)
	}
	if l.Attrs["order_id"] != "42" || l.Attrs["http.status"] != "502" || l.Attrs["http.latency"] != "1.5" ||
		l.Attrs["trace_id"] != "deadbeef000000000000000000000001" || l.Attrs["span_id"] != "0102030405060708" {
		t.Errorf("attrs = %v", l.Attrs)
	}
	if l2 := ps[0].Lines[1]; l2.Level != "info" || l2.Message != `{"event":"login"}` {
		t.Errorf("structured body = %+v", l2)
	}

	if _, err := DecodeLogs([]byte{0x0a, 0xff}, "application/x-protobuf"); err == nil {
		t.Error("truncated message accepted")
	}
}

func TestDecodeJSON(t *testing.T) {
	body := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"worker"}},{"key":"deployment.environment.name","value":{"stringValue":"prod"}},{"key":"service.instance.id","value":{"stringValue":"7412c942-0214-43ab-b3e0-d0997366d033"}}]},
	  "scopeLogs":[{"scope":{"name":"celery"},"logRecords":[
	    {"timeUnixNano":"1792000000500000000","severityNumber":13,"body":{"stringValue":"retrying task"},
	     "attributes":[{"key":"attempt","value":{"intValue":"3"}}],"traceId":"5B8EFFF798038103D269B633813FC60C"},
	    {"observedTimeUnixNano":1792000001000000000,"severityText":"debug","body":{"stringValue":"tick"}}]}]}]}`
	ps, err := DecodeLogs([]byte(body), "application/json")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Host != "otlp" || len(ps[0].Lines) != 2 {
		t.Fatalf("payloads = %+v", ps)
	}
	l := ps[0].Lines[0]
	if l.Ts != 1_792_000_000_500 || l.Level != "warn" || l.Source != "worker" || l.Tags["env"] != "prod" ||
		l.Attrs["attempt"] != "3" || l.Attrs["trace_id"] != "5b8efff798038103d269b633813fc60c" {
		t.Errorf("line = %+v", l)
	}
	if l2 := ps[0].Lines[1]; l2.Ts != 1_792_000_001_000 || l2.Level != "debug" {
		t.Errorf("second line = %+v", l2)
	}
	if _, err := DecodeLogs([]byte(`{"resourceLogs":`), "application/json"); err == nil {
		t.Error("bad JSON accepted")
	}
}
