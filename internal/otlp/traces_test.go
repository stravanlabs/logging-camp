package otlp

import (
	"testing"
)

func TestDecodeTracesProto(t *testing.T) {
	resource := pb{}.
		msg(1, kv("service.name", strVal("checkout"))).
		msg(1, kv("host.name", strVal("web-1"))).
		msg(1, kv("k8s.pod.name", strVal("checkout-7d9f"))).
		msg(1, kv("telemetry.sdk.language", strVal("php")))
	tid := []byte{0xde, 0xad, 0xbe, 0xef, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	root := pb{}.bytes(1, tid).bytes(2, []byte{1, 2, 3, 4, 5, 6, 7, 8}).str(5, "POST /checkout").varint(6, 2).
		fixed64(7, 1_792_000_000_000_000_000).fixed64(8, 1_792_000_000_250_000_000).
		msg(9, kv("http.route", strVal("/checkout"))).msg(9, kv("http.response.status_code", intVal(502))).
		msg(11, pb{}.fixed64(1, 1_792_000_000_200_000_000).str(2, "exception").
			msg(3, kv("exception.type", strVal("CardDeclined"))).msg(3, kv("exception.message", strVal("insufficient funds")))).
		msg(15, pb{}.varint(3, 2))
	child := pb{}.bytes(1, tid).bytes(2, []byte{9, 9, 9, 9, 9, 9, 9, 9}).bytes(4, []byte{1, 2, 3, 4, 5, 6, 7, 8}).str(5, "SELECT").varint(6, 3).
		fixed64(7, 1_792_000_000_010_000_000).fixed64(8, 1_792_000_000_012_500_000)
	scope := pb{}.msg(1, pb{}.str(1, "app")).msg(2, root).msg(2, child)
	req := pb{}.msg(1, pb{}.msg(1, resource).msg(2, scope))

	spans, err := DecodeTraces(req, "application/x-protobuf")
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 2 {
		t.Fatalf("spans = %+v", spans)
	}
	r := spans[0]
	if r.TraceID != "deadbeef000000000000000000000001" || r.SpanID != "0102030405060708" || r.ParentID != "" || r.Service != "checkout" ||
		r.Host != "web-1" || r.Name != "POST /checkout" || r.Kind != "server" || r.Start != 1_792_000_000_000_000 || r.Duration != 250_000 {
		t.Errorf("root = %+v", r)
	}
	if !r.Error || r.Status != "CardDeclined: insufficient funds" || len(r.Events) != 1 || r.Events[0].Time != 1_792_000_000_200_000 {
		t.Errorf("root status = %v %q, events %+v", r.Error, r.Status, r.Events)
	}
	if r.Attrs["http.route"] != "/checkout" || r.Attrs["http.response.status_code"] != "502" || r.Attrs["k8s.pod.name"] != "checkout-7d9f" ||
		r.Attrs["telemetry.sdk.language"] != "" || r.Attrs["service.name"] != "" {
		t.Errorf("root attrs = %v", r.Attrs)
	}
	if c := spans[1]; c.ParentID != "0102030405060708" || c.Kind != "client" || c.Duration != 2500 || c.Error {
		t.Errorf("child = %+v", c)
	}
	if _, err := DecodeTraces([]byte{0x0a, 0xff}, "application/x-protobuf"); err == nil {
		t.Error("truncated message accepted")
	}
}

func TestDecodeTracesJSON(t *testing.T) {
	body := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"worker"}}]},
	  "scopeSpans":[{"spans":[
	    {"traceId":"5B8EFFF798038103D269B633813FC60C","spanId":"EEE19B7EC3C1B174","parentSpanId":"","name":"send-email",
	     "kind":"SPAN_KIND_CONSUMER","startTimeUnixNano":"1792000000000000000","endTimeUnixNano":"1792000001500000000",
	     "attributes":[{"key":"messaging.system","value":{"stringValue":"sqs"}}],
	     "status":{"code":"STATUS_CODE_ERROR","message":"SMTP timeout"}},
	    {"traceId":"5b8efff798038103d269b633813fc60c","spanId":"aaaaaaaaaaaaaaaa","parentSpanId":"eee19b7ec3c1b174","name":"smtp","kind":3,
	     "startTimeUnixNano":1792000000100000000,"endTimeUnixNano":1792000001400000000,"status":{"code":1}}]}]}]}`
	spans, err := DecodeTraces([]byte(body), "application/json")
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 2 {
		t.Fatalf("spans = %+v", spans)
	}
	s := spans[0]
	if s.TraceID != "5b8efff798038103d269b633813fc60c" || s.SpanID != "eee19b7ec3c1b174" || s.Kind != "consumer" || s.Host != "" ||
		!s.Error || s.Status != "SMTP timeout" || s.Duration != 1_500_000 || s.Attrs["messaging.system"] != "sqs" {
		t.Errorf("span = %+v", s)
	}
	if c := spans[1]; c.Kind != "client" || c.Error || c.ParentID != "eee19b7ec3c1b174" || c.Duration != 1_300_000 {
		t.Errorf("child = %+v", c)
	}
	if _, err := DecodeTraces([]byte(`{"resourceSpans":[`), "application/json"); err == nil {
		t.Error("bad JSON accepted")
	}
}
