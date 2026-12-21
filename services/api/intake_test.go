package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// intakeService is a stand-in for the intake service that remembers what it was asked.
type intakeService struct {
	mu     sync.Mutex
	auth   string
	text   string
	answer string
	status int
	hits   int
}

func (s *intakeService) start(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.hits++
		s.auth = r.Header.Get("Authorization")
		var in struct{ Text string }
		json.NewDecoder(r.Body).Decode(&in)
		s.text = in.Text
		w.WriteHeader(s.status)
		w.Write([]byte(s.answer))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func resetIntakeLimit(t *testing.T, n int) {
	old := intakeLimit
	intakeLimit = newRateLimiter(n, time.Hour)
	t.Cleanup(func() { intakeLimit = old })
}

func TestTheMessageReaderIsOffUntilItIsSetUp(t *testing.T) {
	e := setup(t)
	t.Setenv("INTAKE_URL", "")
	code, out := e.call("POST", "/v1/intake/suggest", nil, map[string]any{"text": "I am two months behind"})
	if code != 404 {
		t.Fatalf("with no reader: %d %v", code, out)
	}
	if _, c := e.call("GET", "/v1/charity", nil, nil); c["intake"] != false {
		t.Fatalf("charity says intake is %v", c["intake"])
	}
	t.Setenv("INTAKE_URL", "http://127.0.0.1:1")
	if _, c := e.call("GET", "/v1/charity", nil, nil); c["intake"] != true {
		t.Fatalf("charity says intake is %v", c["intake"])
	}
}

func TestOnlyWhatTheFormUnderstandsComesBackFromTheReader(t *testing.T) {
	e := setup(t)
	resetIntakeLimit(t, 100)
	svc := &intakeService{status: 200, answer: `{"facts":{"monthly_income_usd":200,"arrears_months":2,"arrears_usd":-5,"household_size":2.5,"password":"x","approved":true},"missing":["ignored"],"reader":"heuristic-v1","note":"hello"}`}
	t.Setenv("INTAKE_URL", svc.start(t).URL)

	code, out := e.call("POST", "/v1/intake/suggest", nil, map[string]any{"text": "  I earn $200 a month and am two months behind.  "})
	e.expect(200, code, out, "suggest")
	facts := out["facts"].(map[string]any)
	// A fact the form knows and in range is kept; a negative amount and a fractional head-count are dropped; unknown keys never get through.
	if len(facts) != 2 || facts["monthly_income_usd"] != float64(200) || facts["arrears_months"] != float64(2) {
		t.Fatalf("facts %v", facts)
	}
	missing := out["missing"].([]any)
	if len(missing) != 2 || missing[0] != "arrears_usd" || missing[1] != "household_size" {
		t.Fatalf("missing %v", missing)
	}
	if _, has := out["note"]; has || out["reader"] != "heuristic-v1" {
		t.Fatalf("answer %v", out)
	}
	// The service got the trimmed text and the API's internal token, and nothing else.
	if svc.text != "I earn $200 a month and am two months behind." || svc.auth != "Bearer int" {
		t.Fatalf("the service was asked %q with %q", svc.text, svc.auth)
	}
}

func TestTheMessageReaderRefusesBadInputAndNeverLeaksWhyItFailed(t *testing.T) {
	e := setup(t)
	resetIntakeLimit(t, 100)
	svc := &intakeService{status: 200, answer: `{"facts":{}}`}
	t.Setenv("INTAKE_URL", svc.start(t).URL)
	call := func(text string) (int, map[string]any) {
		return e.call("POST", "/v1/intake/suggest", nil, map[string]any{"text": text})
	}

	if code, _ := call("   "); code != 400 {
		t.Fatalf("empty text: %d", code)
	}
	if code, _ := call(strings.Repeat("a", intakeMaxRunes+1)); code != 400 {
		t.Fatalf("a long text: %d", code)
	}
	if code, _ := call(strings.Repeat("é", intakeMaxRunes)); code != 200 { // the limit counts characters, not bytes
		t.Fatalf("a text of exactly the limit: %d", code)
	}
	if svc.hits != 1 {
		t.Fatalf("the service was asked %d times for one valid text", svc.hits)
	}

	// The service failing, or answering nonsense, is a plain "please fill it in yourself" with nothing of its own error in it.
	for _, c := range []struct {
		status int
		body   string
	}{{500, `{"error":"model exploded: secret path /srv/x"}`}, {200, `not json`}} {
		svc.status, svc.answer = c.status, c.body
		code, out := call("two months behind")
		if code != 503 || strings.Contains(strings.ToLower(out["error"].(string)), "secret") || strings.Contains(out["error"].(string), "model") {
			t.Fatalf("service %d %q: %d %v", c.status, c.body, code, out)
		}
	}
	t.Setenv("INTAKE_URL", "http://127.0.0.1:1") // nothing listens
	if code, _ := call("two months behind"); code != 503 {
		t.Fatalf("service down: %d", code)
	}
}

func TestTheMessageReaderIsLimitedPerClient(t *testing.T) {
	e := setup(t)
	resetIntakeLimit(t, 3)
	svc := &intakeService{status: 200, answer: `{"facts":{}}`}
	t.Setenv("INTAKE_URL", svc.start(t).URL)
	for i := 0; i < 3; i++ {
		if code, _ := e.call("POST", "/v1/intake/suggest", nil, map[string]any{"text": "x"}); code != 200 {
			t.Fatalf("try %d: %d", i+1, code)
		}
	}
	if code, _ := e.call("POST", "/v1/intake/suggest", nil, map[string]any{"text": "x"}); code != 429 {
		t.Fatalf("the fourth try: %d", code)
	}
	// A refused or invalid request does not reach the service.
	if svc.hits != 3 {
		t.Fatalf("service hits %d", svc.hits)
	}
}
