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

	subStatus, subCalls int // the sub-account query's answer; 0 = not served (404)
	subBody             string
}

func (f *fakeME) setSub(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subStatus, f.subBody = status, body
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
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/metaearth/did/did":
		w.WriteHeader(f.status)
		w.Write([]byte(f.body))
	case "/metaearth/kyc/QuerySubAccountDidResponse":
		f.subCalls++
		if f.subStatus == 0 { // a Hub that has no sub-account answer set: not there
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(f.subStatus)
		w.Write([]byte(f.subBody))
	default:
		http.NotFound(w, r)
	}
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

func TestMEIDLookupFromEnv(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, err := MEIDLookupFromEnv(get(map[string]string{})); c != nil || err != nil {
		t.Fatalf("no ME_REST_URL must leave the lookup off: %v %v", c, err)
	}
	c, err := MEIDLookupFromEnv(get(map[string]string{"ME_REST_URL": "https://rest.example/"}))
	if err != nil || c == nil || c.RESTURL != "https://rest.example" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := MEIDLookupFromEnv(get(map[string]string{"ME_REST_URL": "ftp://x"})); err == nil {
		t.Error("a non-http URL must be a startup error")
	}
}

func TestMEIDLookupReportsRegionAndNeverTheDID(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := &MEIDChecker{RESTURL: srv.URL}
	f.set(200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	info, err := c.Lookup(context.Background(), liveAddr)
	if err != nil || !info.HasID || !info.Active || info.KYCLevel != "KYC_LEVEL_TWO" || info.RegionID != "me_earth" {
		t.Fatalf("%+v %v", info, err)
	}
	f.set(200, liveShape(liveAddr, "DID_STATUS_FROZEN", "KYC_LEVEL_TWO"))
	if info, _ := c.Lookup(context.Background(), liveAddr); !info.HasID || info.Active {
		t.Errorf("an inactive ME ID is HasID and not Active: %+v", info)
	}
	f.set(404, `{"code":5,"message":"did not found"}`)
	if info, err := c.Lookup(context.Background(), liveAddr); err != nil || info.HasID {
		t.Errorf("not found is an answer, not an error: %+v %v", info, err)
	}
	// The live Hub's "no ME ID" answer: HTTP 500 with this exact body (observed 2026-12-01).
	f.set(500, `{"code":2,"message":"codespace did code 111: DID not found","details":[]}`)
	if info, err := c.Lookup(context.Background(), liveAddr); err != nil || info.HasID {
		t.Errorf("the Hub's DID-not-found 500 is 'no ME ID': %+v %v", info, err)
	}
	for _, body := range []string{`oops`, `{"code":2,"message":"internal error"}`, `{"code":2,"message":"codespace did code 999: something else"}`, `{"message":"DID not found"}`} {
		f.set(500, body)
		if _, err := c.Lookup(context.Background(), liveAddr); err == nil {
			t.Errorf("a Hub error (%s) must be an unavailable lookup, never 'no ME ID'", body)
		}
	}
	f.set(200, liveShape("me1someoneelse00000", "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	if _, err := c.Lookup(context.Background(), liveAddr); err == nil {
		t.Error("an answer about another address must not count")
	}
}

func TestMEIDStatusEndpoint(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	get := func(a *App, addr string) (int, map[string]any) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/me-id/{address}", h(a.meIDStatus))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/me-id/"+addr, nil))
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	f.set(200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))

	// Not configured: an honest "unknown", and nothing was sent to any Hub.
	if code, out := get(&App{}, liveAddr); code != 200 || out["configured"] != false || out["qualifies"] != true {
		t.Errorf("unconfigured: %d %v", code, out)
	}

	// Lookup only (payouts do not require an ME ID): status shown, everyone qualifies.
	look := &App{meLookup: &MEIDChecker{RESTURL: srv.URL}}
	code, out := get(look, liveAddr)
	if code != 200 || out["configured"] != true || out["required"] != false || out["has_id"] != true || out["active"] != true ||
		out["kyc_level"] != "KYC_LEVEL_TWO" || out["region_id"] != "me_earth" || out["qualifies"] != true {
		t.Errorf("lookup only: %d %v", code, out)
	}
	for _, leak := range []string{"did", "pubkey", "address"} {
		if _, ok := out[leak]; ok {
			t.Errorf("the reply must not carry %q", leak)
		}
	}

	// Required with a minimum above this ID's level: shown, and it does not qualify.
	req := checker(t, srv.URL, "KYC_LEVEL_THREE")
	code, out = get(&App{meID: req, meLookup: req}, liveAddr)
	if code != 200 || out["required"] != true || out["min_kyc"] != "KYC_LEVEL_THREE" || out["qualifies"] != false {
		t.Errorf("required, too low: %d %v", code, out)
	}

	// A Hub outage is a 503, never "no ME ID".
	f.set(500, "oops")
	if code, _ := get(look, liveAddr); code != http.StatusServiceUnavailable {
		t.Errorf("outage: %d", code)
	}

	// Anything that is not a plausible address is refused before any lookup; a non-me1 address is
	// not forwarded to the Hub at all.
	before := f.calls
	if code, _ := get(look, "NOT_AN_ADDRESS"); code != http.StatusBadRequest {
		t.Errorf("bad address: %d", code)
	}
	if code, out := get(look, "cosmos1abcdefghijkl"); code != 200 || out["configured"] != false {
		t.Errorf("foreign prefix: %d %v", code, out)
	}
	if f.calls != before {
		t.Error("an invalid or foreign address must not reach the Hub")
	}
}

func TestMEIDCheckRefusesAnAddressTheHubSaysHasNoID(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	f.set(500, `{"code":2,"message":"codespace did code 111: DID not found","details":[]}`)
	out, msg := outcomeOf(t, checker(t, srv.URL, "").Check(context.Background(), liveAddr))
	if out != meIDRefused || !strings.Contains(msg, "no ME ID") {
		t.Errorf("a person with no ME ID must get the plain refusal, not 'unavailable': %v %q", out, msg)
	}
}

// subShape is the sub-account answer the Meta Earth JS SDK reads: `address` is the MAIN account and
// `sub_account` is the ETH-derived address that was asked about.
func subShape(main, sub, status, kyc string) string {
	return `{"info":{"did":"5010874248025","address":"` + main + `","pubkey":"k","status":"` + status + `","regionId":"me_earth","kycLevel":"` + kyc + `","sub_account":"` + sub + `"}}`
}

const subAddr = "me1z6y0zz3y8gj5tkn5lm2cqpw0lhzx8d7j3uyqe0"

func TestMEIDLookupFallsBackToSubAccounts(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := &MEIDChecker{RESTURL: srv.URL}
	ctx := context.Background()
	notFound := `{"code":2,"message":"codespace did code 111: DID not found","details":[]}`
	f.set(500, notFound)

	// bound sub-account: found, via the sub-account, level and region from the ID
	f.setSub(200, subShape(liveAddr, subAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	info, err := c.Lookup(ctx, subAddr)
	if err != nil || !info.HasID || !info.Active || !info.ViaSubAccount || info.KYCLevel != "KYC_LEVEL_TWO" || info.RegionID != "me_earth" {
		t.Fatalf("%+v %v", info, err)
	}
	// and it shows as a sub-account, which no payout rule accepts
	if err := checker(t, srv.URL, "KYC_LEVEL_THREE").Check(ctx, subAddr); err == nil {
		t.Error("a sub-account must be refused")
	}
	// ...except that a sub-account is never accepted for a payout: the contract cannot verify one
	out, msg := outcomeOf(t, checker(t, srv.URL, "KYC_LEVEL_TWO").Check(ctx, subAddr))
	if out != meIDRefused || !strings.Contains(msg, "main ME address") {
		t.Errorf("a sub-account must be refused with advice to use the main address: %v %q", out, msg)
	}

	// an answer about a different sub-account is never evidence about this one
	f.setSub(200, subShape(liveAddr, "me1someoneelse00000000", "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	if _, err := c.Lookup(ctx, subAddr); err == nil {
		t.Error("a sub-account answer for another address must not count")
	}
	// the main account's own address in the sub field is not a match either
	f.setSub(200, `{"info":{"did":"1","address":"`+subAddr+`","status":"DID_STATUS_ACTIVE","kycLevel":"KYC_LEVEL_TWO"}}`)
	if _, err := c.Lookup(ctx, subAddr); err == nil {
		t.Error("a sub-account answer that does not name the sub-account must not count")
	}

	// the live Hub's "not a bound sub-account" answer, a Hub without the query, and a 404: no ME ID
	for _, tc := range []struct {
		status int
		body   string
	}{{500, `{"code":13,"message":"failed to get DID by sub-account","details":[]}`}, {501, `Not Implemented`}, {404, `{}`}, {0, ``}} {
		f.setSub(tc.status, tc.body)
		if info, err := c.Lookup(ctx, subAddr); err != nil || info.HasID {
			t.Errorf("%d %s: %+v %v", tc.status, tc.body, info, err)
		}
	}
	// any other sub-account failure is an unavailable lookup: the address may well be a sub-account
	for _, tc := range []struct {
		status int
		body   string
	}{{500, `oops`}, {500, `{"code":13,"message":"internal"}`}, {503, ``}, {200, `{garbage`}} {
		f.setSub(tc.status, tc.body)
		if _, err := c.Lookup(ctx, subAddr); err == nil {
			t.Errorf("%d %s: a failed second query must not read as 'no ME ID'", tc.status, tc.body)
		}
	}

	// a main-account ME ID never costs a sub-account query; a main-account outage never makes one
	f.setSub(200, subShape(liveAddr, subAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	f.mu.Lock()
	f.subCalls = 0
	f.mu.Unlock()
	f.set(200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	if info, _ := c.Lookup(ctx, liveAddr); !info.HasID || info.ViaSubAccount {
		t.Fatalf("%+v", info)
	}
	f.set(500, `oops`)
	if _, err := c.Lookup(ctx, liveAddr); err == nil {
		t.Fatal("main outage must be unavailable")
	}
	if f.subCalls != 0 {
		t.Fatalf("no sub-account query expected, got %d", f.subCalls)
	}
}

func TestMEIDStatusEndpointForASubAccount(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	f.set(500, `{"code":2,"message":"codespace did code 111: DID not found","details":[]}`)
	f.setSub(200, subShape(liveAddr, subAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	get := func(a *App) map[string]any {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/me-id/{address}", h(a.meIDStatus))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/me-id/"+subAddr, nil))
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	// shown as a sub-account; when payouts need an ME ID it does not qualify, otherwise nothing is required
	look := &App{meLookup: &MEIDChecker{RESTURL: srv.URL}}
	if o := get(look); o["has_id"] != true || o["via_sub_account"] != true || o["qualifies"] != true {
		t.Errorf("not required: %v", o)
	}
	req := checker(t, srv.URL, "")
	if o := get(&App{meID: req, meLookup: req}); o["via_sub_account"] != true || o["qualifies"] != false {
		t.Errorf("required: %v", o)
	}
}

func TestMEIDRegionAllowList(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	base := map[string]string{"ME_ID_REQUIRED": "1", "ME_REST_URL": "http://x"}
	with := func(regions string) map[string]string {
		m := map[string]string{"ME_ID_REGIONS": regions}
		for k, v := range base {
			m[k] = v
		}
		return m
	}
	c, err := MEIDFromEnv(get(with(" ME_Earth , kenya ")))
	if err != nil || len(c.Regions) != 2 || c.Regions[0] != "me_earth" || c.Regions[1] != "kenya" {
		t.Fatalf("%v %+v", err, c)
	}
	ok := MEIDInfo{HasID: true, Active: true, KYCLevel: "KYC_LEVEL_ONE", RegionID: "ME_Earth"}
	if e := c.judge(ok); e != nil {
		t.Fatalf("a listed region (any case) must pass: %v", e)
	}
	for _, region := range []string{"", "usa", "me_earth2"} {
		bad := ok
		bad.RegionID = region
		if e := c.judge(bad); e == nil || e.outcome != meIDRefused {
			t.Errorf("region %q must be refused, got %v", region, e)
		}
	}
	// no list: any region passes
	open, _ := MEIDFromEnv(get(base))
	if e := open.judge(MEIDInfo{HasID: true, Active: true, RegionID: ""}); e != nil {
		t.Fatal(e)
	}
	// a stray comma or the list without the check on must not silently turn it off
	if _, err := MEIDFromEnv(get(with("me_earth,"))); err == nil {
		t.Error("an empty entry must be an error")
	}
	if c, err := MEIDFromEnv(get(map[string]string{"ME_ID_REGIONS": "me_earth"})); err == nil || c != nil {
		t.Error("ME_ID_REGIONS with the check off must be an error")
	}
}
