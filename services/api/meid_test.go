package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// liveShape is the exact JSON the ME Hub returned on 2026-11-27 (read-only query), with the
// address, status and level filled in.
func liveShape(address, status, kyc string) string {
	return `{"info":{"did":"2611255912050","address":"` + address + `","pubkey":"{\"@type\":\"/cosmos.crypto.secp256k1.PubKey\",\"key\":\"A9E0wO8B8qDvymhjRdzUnC8daZjn0DbfUzrhGjTnVcgu\"}","status":"` + status + `","regionId":"me_earth","kycLevel":"` + kyc + `","sub_account":""}}`
}

const liveAddr = "me1r7ssfwrhreafc8fvctqewntmgf42djdk7ldhuq"

// fakeME serves /metaearth/did/did like the hub; the answer is whatever the test sets.
type fakeME struct {
	mu     sync.Mutex
	status int
	body   string
	last   string // last request URI
	calls  int
}

func (f *fakeME) set(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *fakeME) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.last = r.URL.RequestURI()
	if r.URL.Path != "/metaearth/did/did" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.status)
	w.Write([]byte(f.body))
}

func checker(t *testing.T, url, min string) *MEIDChecker {
	t.Helper()
	m := map[string]string{"ME_ID_REQUIRED": "1", "ME_REST_URL": url, "ME_ID_MIN_KYC": min}
	c, err := MEIDFromEnv(func(k string) string { return m[k] })
	if err != nil || c == nil {
		t.Fatalf("%v %v", c, err)
	}
	return c
}

func outcomeOf(t *testing.T, err error) (meIDOutcome, string) {
	t.Helper()
	var me *meIDError
	if !errors.As(err, &me) {
		t.Fatalf("want a *meIDError, got %v", err)
	}
	return me.outcome, me.msg
}

func TestMEIDFromEnv(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, off := range []map[string]string{{}, {"ME_ID_REQUIRED": "0"}, {"ME_REST_URL": "http://x"}} {
		if c, err := MEIDFromEnv(get(off)); c != nil || err != nil {
			t.Errorf("%v must leave the check off: %v %v", off, c, err)
		}
	}
	bad := []map[string]string{
		{"ME_ID_REQUIRED": "true"}, {"ME_ID_REQUIRED": "yes", "ME_REST_URL": "http://x"},
		{"ME_ID_REQUIRED": "1"}, // no URL, and no default
		{"ME_ID_REQUIRED": "1", "ME_REST_URL": "ftp://x"},
		{"ME_ID_REQUIRED": "1", "ME_REST_URL": "http://x", "ME_ID_MIN_KYC": "KYC_LEVEL_SEVEN"},
		{"ME_ID_REQUIRED": "1", "ME_REST_URL": "http://x", "ME_ID_MIN_KYC": "two"},
		{"ME_ID_MIN_KYC": "KYC_LEVEL_ONE"}, // a minimum with the check off would be silently ignored
	}
	for _, m := range bad {
		if c, err := MEIDFromEnv(get(m)); err == nil || c != nil {
			t.Errorf("%v must be a startup error", m)
		}
	}
	c, err := MEIDFromEnv(get(map[string]string{"ME_ID_REQUIRED": "1", "ME_REST_URL": "https://rest.example/", "ME_ID_MIN_KYC": "KYC_LEVEL_ONE"}))
	if err != nil || c.RESTURL != "https://rest.example" || c.MinKYC != "KYC_LEVEL_ONE" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestParseKYCLevel(t *testing.T) {
	for s, want := range map[string]int{"KYC_LEVEL_NONE": 0, "KYC_LEVEL_ONE": 1, "KYC_LEVEL_TWO": 2, "KYC_LEVEL_THREE": 3, "KYC_LEVEL_FOUR": 4, "KYC_LEVEL_FIVE": 5} {
		if n, ok := ParseKYCLevel(s); !ok || n != want {
			t.Errorf("%s: %d %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "KYC_LEVEL_", "KYC_LEVEL_2", "kyc_level_two", "KYC_LEVEL_ZERO", "KYC_LEVEL_SIX", "KYC_LEVEL_TWO ", "LEVEL_TWO", "KYC_LEVEL_UNSPECIFIED", "DID_STATUS_ACTIVE"} {
		if _, ok := ParseKYCLevel(s); ok {
			t.Errorf("%q must not parse", s)
		}
	}
}

func TestMEIDCheckCases(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()
	live := liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")

	cases := []struct {
		name    string
		min     string
		status  int
		body    string
		want    string // "ok", "refused", "unavailable"
		contain string // plain-language fragment of the message
	}{
		{"live shape, min ONE", "KYC_LEVEL_ONE", 200, live, "ok", ""},
		{"live shape, min TWO", "KYC_LEVEL_TWO", 200, live, "ok", ""},
		{"live shape, no minimum", "", 200, live, "ok", ""},
		{"min THREE too high", "KYC_LEVEL_THREE", 200, live, "refused", "identity verification"},
		{"not found", "KYC_LEVEL_ONE", 404, `{"code":5,"message":"did not found","details":[]}`, "refused", "no ME ID"},
		{"empty info", "", 200, `{"info":{}}`, "refused", "no ME ID"},
		{"null info", "", 200, `{"info":null}`, "refused", "no ME ID"},
		{"not active", "KYC_LEVEL_ONE", 200, liveShape(liveAddr, "DID_STATUS_SUSPENDED", "KYC_LEVEL_TWO"), "refused", "not active"},
		{"empty status", "", 200, liveShape(liveAddr, "", "KYC_LEVEL_TWO"), "refused", "not active"},
		{"unknown level fails closed", "KYC_LEVEL_ONE", 200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_SEVEN"), "refused", "could not tell"},
		{"empty level fails closed", "KYC_LEVEL_ONE", 200, liveShape(liveAddr, "DID_STATUS_ACTIVE", ""), "refused", "could not tell"},
		{"lowercase level fails closed", "KYC_LEVEL_ONE", 200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "kyc_level_two"), "refused", "could not tell"},
		{"level not inspected without a minimum", "", 200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_SEVEN"), "ok", ""},
		{"server error", "", 500, `{"code":2,"message":"internal"}`, "unavailable", "try again later"},
		{"bad gateway", "", 502, `<html>`, "unavailable", "try again later"},
		{"not JSON", "", 200, `<html>ok</html>`, "unavailable", "try again later"},
		{"answer for a different address", "", 200, liveShape("me1other", "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"), "unavailable", "try again later"},
	}
	for _, tc := range cases {
		f.set(tc.status, tc.body)
		err := checker(t, srv.URL, tc.min).Check(ctx, liveAddr)
		switch tc.want {
		case "ok":
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
		default:
			if err == nil {
				t.Errorf("%s: accepted", tc.name)
				continue
			}
			out, msg := outcomeOf(t, err)
			if (tc.want == "refused") != (out == meIDRefused) {
				t.Errorf("%s: outcome %v want %s (%s)", tc.name, out, tc.want, msg)
			}
			if !strings.Contains(msg, tc.contain) {
				t.Errorf("%s: message %q lacks %q", tc.name, msg, tc.contain)
			}
			// Plain language: no raw status codes, JSON or internals in what the applicant sees.
			for _, bad := range []string{"DID_STATUS", "KYC_LEVEL", "http", "{", "500", "404"} {
				if strings.Contains(msg, bad) {
					t.Errorf("%s: message leaks %q: %s", tc.name, bad, msg)
				}
			}
		}
	}

	// The request itself: exact path and the address as the only query parameter.
	f.set(200, live)
	_ = checker(t, srv.URL, "").Check(ctx, liveAddr)
	if f.last != "/metaearth/did/did?address="+liveAddr {
		t.Fatalf("request URI %q", f.last)
	}

	// Unreachable: closed server and an unusable URL are both "unavailable", never accepted.
	url := srv.URL
	srv.Close()
	err := checker(t, url, "").Check(ctx, liveAddr)
	if err == nil {
		t.Fatal("unreachable lookup accepted")
	}
	if out, _ := outcomeOf(t, err); out != meIDUnavailable {
		t.Fatalf("unreachable must be unavailable, got %v", out)
	}
	// Cancelled context.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := checker(t, url, "").Check(cctx, liveAddr); err == nil {
		t.Fatal("cancelled lookup accepted")
	}
	// A nil checker (check off) accepts without a lookup.
	var off *MEIDChecker
	if err := off.Check(ctx, liveAddr); err != nil {
		t.Fatal(err)
	}
}

func TestMEIDOversizedAnswerFailsClosed(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	pad, _ := json.Marshal(strings.Repeat("x", 1<<17))
	// Valid JSON beyond the 64 KiB read limit is truncated, so it cannot parse: unavailable.
	f.set(200, `{"info":{"did":"1","address":"`+liveAddr+`","status":"DID_STATUS_ACTIVE","kycLevel":"KYC_LEVEL_TWO"},"pad":`+string(pad)+`}`)
	err := checker(t, srv.URL, "").Check(context.Background(), liveAddr)
	if err == nil {
		t.Fatal("oversized answer accepted")
	}
}
