package edge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/authz"
)

// TestDNSAdd adds the records Scaleway's transactional email asks for
// (SPF, DKIM, DMARC, bounce MX) and checks the guard rails.
func TestDNSAdd(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authz.With(req.Context(), &authz.Principal{UserID: "owner", Owner: true})))
		})
	})
	e.m.Routes(r)
	add := func(body string) (int, string) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/dns/example.dev/records", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	dkim := "v=DKIM1; h=sha256; k=rsa; p=" + strings.Repeat("A", 392)
	for _, b := range []string{
		`{"type":"txt","name":"@","content":"\"v=spf1 include:_spf.tem.scaleway.com -all\""}`,
		`{"type":"TXT","name":"sel-1._domainkey","content":"` + dkim + `"}`,
		`{"type":"TXT","name":"_dmarc.example.dev","content":"v=DMARC1; p=none"}`,
		`{"type":"MX","name":"@","content":"blackhole.tem.scaleway.com"}`,
	} {
		if code, body := add(b); code != 200 {
			t.Fatalf("%s: %d %s", b, code, body)
		}
	}
	if rec, ok := e.fake.FindRecord("example.dev", "TXT"); !ok || rec.Content != "v=spf1 include:_spf.tem.scaleway.com -all" {
		t.Fatalf("SPF: %+v (quotes should be stripped)", rec)
	}
	if rec, ok := e.fake.FindRecord("sel-1._domainkey.example.dev", "TXT"); !ok || rec.Content != dkim {
		t.Fatalf("DKIM: %+v", rec)
	}
	if _, ok := e.fake.FindRecord("_dmarc.example.dev", "TXT"); !ok {
		t.Fatal("DMARC missing")
	}
	if rec, ok := e.fake.FindRecord("example.dev", "MX"); !ok || rec.Priority == nil || *rec.Priority != 10 {
		t.Fatalf("MX: %+v (default priority 10)", rec)
	}
	before := e.fake.RecordCount()
	if code, body := add(`{"type":"MX","name":"@","content":"blackhole.tem.scaleway.com"}`); code != 200 || !strings.Contains(body, `"existed":true`) {
		t.Fatalf("adding the same record again: %d %s", code, body)
	}
	if e.fake.RecordCount() != before {
		t.Fatal("a duplicate was created")
	}

	for body, want := range map[string]int{
		`{"type":"CNAME","name":"console","content":"elsewhere.net"}`:      409, // the console's name
		`{"type":"SRV","name":"x","content":"y"}`:                          400,
		`{"type":"TXT","name":"bad name!","content":"x"}`:                  400,
		`{"type":"TXT","name":"x","content":"x","priority":5}`:             400,
		`{"type":"TXT","name":"x","content":"x","proxied":true}`:           400,
		`{"type":"MX","name":"@","content":"m.example.net","priority":-1}`: 400,
		`{"type":"TXT","name":"x","content":""}`:                           400,
	} {
		if code, out := add(body); code != want {
			t.Errorf("%s: %d (want %d) %s", body, code, want, out)
		}
	}
}

func TestRecordName(t *testing.T) {
	for in, want := range map[string]string{
		"@": "example.dev", "": "example.dev", "_dmarc": "_dmarc.example.dev",
		"sel._domainkey": "sel._domainkey.example.dev", "Mail.Example.dev.": "mail.example.dev",
	} {
		if got := recordName(in, "example.dev"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
