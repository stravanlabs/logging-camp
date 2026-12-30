package license

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const org = "992fae2a-2a17-4b7a-8d9e-e287cf90131b"
const bought = "LCAMP-1C285B2D-6CE6-4BC7-B8BE-ADB6A7E304DA"

func TestPolarCheck(t *testing.T) {
	granted := `{"id":"k1","created_at":"2028-02-29T23:30:00.123456Z","organization_id":"` + org + `","status":"granted","customer":{"name":"Jo","billing_name":"Acme Ltd","email":"jo@acme.example"},"something_new":1}`
	for _, c := range []struct {
		name, body string
		code       int
		want       License
		unknown    bool // the key is bad, rather than the check failing
		fails      bool
	}{
		{name: "granted", code: 200, body: granted, want: License{ID: "k1", Name: "Acme Ltd", Kind: Company, Issued: "2028-02-29", UpdatesUntil: "2029-03-01"}},
		{name: "no billing name", code: 200, body: strings.Replace(granted, "Acme Ltd", "", 1), want: License{ID: "k1", Name: "Jo", Kind: Company, Issued: "2028-02-29", UpdatesUntil: "2029-03-01"}},
		{name: "null names", code: 200, body: strings.Replace(strings.Replace(granted, `"Acme Ltd"`, "null", 1), `"Jo"`, "null", 1), want: License{ID: "k1", Kind: Company, Issued: "2028-02-29", UpdatesUntil: "2029-03-01"}},
		{name: "refused", code: 404, body: `{"error":"ResourceNotFound","detail":"Not found"}`, unknown: true},
		{name: "address moved", code: 404, body: `{"detail":"Not Found"}`, fails: true},
		{name: "proxy page", code: 404, body: `<html>blocked</html>`, fails: true},
		{name: "outage", code: 503, body: `{}`, fails: true},
		{name: "login page", code: 200, body: `<html>Wi-Fi login</html>`, fails: true},
		{name: "another seller", code: 200, body: strings.Replace(granted, org, "00000000-0000-4000-8000-000000000000", 1), fails: true},
		{name: "not granted", code: 200, body: strings.Replace(granted, "granted", "revoked", 1), fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got map[string]string
				raw, _ := io.ReadAll(r.Body)
				json.Unmarshal(raw, &got)
				if len(got) != 2 || got["key"] != bought || got["organization_id"] != org {
					t.Errorf("sent %s", raw)
				}
				if r.URL.Path != "/v1/customer-portal/license-keys/validate" || r.Header.Get("Polar-Version") != "" {
					t.Errorf("asked %s with version %q", r.URL.Path, r.Header.Get("Polar-Version"))
				}
				w.WriteHeader(c.code)
				io.WriteString(w, c.body)
			}))
			defer srv.Close()
			l, err := Polar{API: srv.URL, Organization: org, Client: srv.Client()}.Check(context.Background(), " "+bought[:20]+"\n"+bought[20:])
			if (err == ErrUnknownKey) != c.unknown || (err != nil) != (c.unknown || c.fails) || l != c.want {
				t.Errorf("Check = %+v, %v", l, err)
			}
		})
	}
}

func TestIsBought(t *testing.T) {
	for key, want := range map[string]bool{
		bought:                               true,
		" " + bought[:9] + "\n" + bought[9:]: true,
		"":                                   false,
		"lc1.abc.def":                        false,
		"ghp_abcdefghijklmnopqrstuvwxyz0":    false,
		"LCAMP-short":                        false,
		bought + "\"}":                       false,
	} {
		if got := IsBought(key); got != want {
			t.Errorf("IsBought(%q) = %v", key, got)
		}
	}
}

// Without the seller's ID, no bought key works.
func TestPolarOrganizationIsSet(t *testing.T) {
	if p := NewPolar(); len(p.Organization) != 36 || p.API != "https://api.polar.sh" {
		t.Errorf("NewPolar = %q at %q", p.Organization, p.API)
	}
}
