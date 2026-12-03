package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib/secrets"
)

func TestFXExactRoundingDown(t *testing.T) {
	now := time.Now()
	fx, err := parseFX(`{"KES":{"rate":"129.50","as_of":"`+now.Format(time.RFC3339)+`"},"UGX":{"rate":"3712.345","as_of":"`+now.Format(time.RFC3339)+`"},"GHS":"15.25"}`, now.Format(time.RFC3339), "12")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		cents int64
		cur   string
		step  int64
		want  int64
	}{
		{2000, "KES", 100, 259000}, // 20.00 * 129.50 = 2590 KES exactly
		{2001, "KES", 100, 259100}, // 2591.295 -> whole shillings, down
		{2001, "KES", 1, 259129},   // 2591.295 -> 259129 cents, down
		{29, "GHS", 1, 442},        // 0.29 * 15.25 = 4.4225 -> 4.42 (a float would risk 4.43 or 4.41)
		{1, "UGX", 1, 37},          // 0.01 * 3712.345 = 37.12 -> 37, UGX has no minor unit
		{10, "KES", 100, 1200},     // 0.10*129.5=12.95 -> 12
		{2000, "USD", 1, 2000},
	}
	for _, c := range cases {
		got, _, _, err := fx.Convert(c.cents, c.cur, c.step, now)
		if err != nil || got != c.want {
			t.Errorf("%d cents -> %s step %d: got %d (%v), want %d", c.cents, c.cur, c.step, got, err, c.want)
		}
	}
	// Never more than the approved dollars: converting back never exceeds the input.
	for cents := int64(1); cents < 5000; cents += 37 {
		got, _, _, _ := fx.Convert(cents, "KES", 100, now)
		if float64(got)/100/129.5*100 > float64(cents)+1e-9 {
			t.Fatalf("paid more than approved: %d cents -> %d", cents, got)
		}
	}
	if _, _, _, err := fx.Convert(2000, "KES", 100, now.Add(13*time.Hour)); err == nil || !strings.Contains(err.Error(), "older than") {
		t.Errorf("stale rate: %v", err)
	}
	if _, _, _, err := fx.Convert(2000, "TZS", 1, now); err == nil {
		t.Error("a currency with no rate must refuse")
	}
	_, rate, asOf, _ := fx.Convert(2000, "KES", 100, now)
	if rate != "129.50" || asOf == "" {
		t.Errorf("the applied rate is returned for storage: %q %q", rate, asOf)
	}
}

func TestFXConfigRefusesFloatsAndMissingAge(t *testing.T) {
	now := time.Now().Format(time.RFC3339)
	if _, err := parseFX(`{"KES":129.5}`, now, "24"); err == nil || !strings.Contains(err.Error(), "not a JSON number") {
		t.Errorf("JSON number accepted: %v", err)
	}
	if _, err := parseFX(`{"KES":"1e3"}`, now, "24"); err == nil {
		t.Error("exponent form accepted")
	}
	if _, err := parseFX(`{"KES":"129.5"}`, now, ""); err == nil || !strings.Contains(err.Error(), "PAYOUT_FX_MAX_AGE_HOURS") {
		t.Errorf("no max age: %v", err)
	}
	if _, err := parseFX(`{"KES":"129.5"}`, "", "24"); err == nil || !strings.Contains(err.Error(), "as_of") {
		t.Errorf("no as_of: %v", err)
	}
	if _, err := parseFX(`{"KES":"-1"}`, now, "24"); err == nil {
		t.Error("negative rate")
	}
}

func TestRoutesLongestPrefixAndValidation(t *testing.T) {
	rs, err := parseRoutes(`[{"prefix":"+2","provider":"a","currency":"KES"},{"prefix":"+254","provider":"mpesa","currency":"KES","network":"MPESA"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := routeFor(rs, "+254712345678"); !ok || r.Provider != "mpesa" {
		t.Fatal("longest prefix wins")
	}
	if _, ok := routeFor(rs, "+447911123456"); ok {
		t.Fatal("no route for +44")
	}
	for _, bad := range []string{`[]`, `[{"prefix":"254","provider":"x","currency":"KES"}]`, `[{"prefix":"+254","provider":"x","currency":"KE"}]`, `[{"prefix":"+254","provider":"x","currency":"KES","extra":1}]`,
		`[{"prefix":"+254","provider":"x","currency":"KES"},{"prefix":"+254","provider":"y","currency":"KES"}]`} {
		if _, err := parseRoutes(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestScrubRemovesNumbers(t *testing.T) {
	got := scrub("Invalid MSISDN 254712345678 and +233 551 234 987 for 0712345678, code 2001")
	if strings.Contains(got, "2547") || strings.Contains(got, "551") || strings.Contains(got, "0712") || !strings.Contains(got, "2001") {
		t.Fatal(got)
	}
	if !e164.MatchString("+254712345678") || e164.MatchString("254712345678") || e164.MatchString("+0712345678") || e164.MatchString("+254 712345678") {
		t.Fatal("E.164 validation")
	}
}

func TestMpesaTokenIsCachedAndRefreshed(t *testing.T) {
	f := newFakeMpesa(t)
	r := provRig(t, f)
	for _, c := range []string{"case_1", "case_2"} {
		ap := r.newCase(c, 20, phoneFor(f))
		out, err := r.pay(ap)
		mustPending(t, out, err)
	}
	if f.tokens != 1 {
		t.Fatalf("token fetched %d times for two payouts", f.tokens)
	}
	r.advance(2 * time.Hour)
	ap := r.newCase("case_3", 20, phoneFor(f))
	out, err := r.pay(ap)
	mustPending(t, out, err)
	if f.tokens != 2 {
		t.Fatalf("expired token must be refreshed once, fetched %d", f.tokens)
	}
}

func TestMpesaSourceAllowlistAndStatusPathSecret(t *testing.T) {
	f := newFakeMpesa(t)
	r := provRig(t, f)
	ap := r.newCase("case_1", 20, phoneFor(f))
	out, err := r.pay(ap)
	mustPending(t, out, err)
	f.finish(true)
	o := f.last()
	// A status-result body on a wrong secret is refused, and so is a result callback from outside the allowlist.
	body := f.statusResult(o, o.minor)
	if code := r.post("/webhooks/mpesa/status/wrong-secret-0000000000000/"+o.wire, nil, body); code < 400 {
		t.Fatalf("status callback on a wrong secret: %d", code)
	}
	if r.api.status("case_1") != "pending" {
		t.Fatal("forged status callback settled")
	}
	_, nets := parseCIDRs("203.0.113.0/24, 198.51.100.7")
	_ = nets
	allowed, err := parseCIDRs("203.0.113.0/24,198.51.100.7")
	if err != nil || len(allowed) != 2 {
		t.Fatal(err)
	}
	r.mr.providers["mpesa"].(*MPesa).AllowedNets = allowed
	if code := r.deliver(f, o, true, o.minor, true); code < 400 {
		t.Fatalf("callback from a source outside MPESA_CALLBACK_IPS answered %d", code)
	}
	if r.api.status("case_1") != "pending" {
		t.Fatal("a callback from outside the allowlist settled")
	}
	// The authentic status result (right secret, our reference) settles.
	r.mr.providers["mpesa"].(*MPesa).AllowedNets = nil
	r.reconcile()
	if r.api.status("case_1") != "sent" {
		t.Fatalf("authentic status result did not settle: %+v", r.api.lastEvent("case_1"))
	}
}

func TestMpesaTimeoutCallbackLeavesPaymentUnresolvedUntilQueried(t *testing.T) {
	f := newFakeMpesa(t)
	r := provRig(t, f)
	ap := r.newCase("case_1", 20, phoneFor(f))
	out, err := r.pay(ap)
	mustPending(t, out, err)
	o := f.last()
	body := jsonBody(map[string]any{"Result": map[string]any{"ResultCode": 1, "OriginatorConversationID": o.wire}})
	r.advance(10 * time.Second)
	if code := r.post("/webhooks/mpesa/timeout/"+mpesaURLSecret("timeout", ""), nil, body); code != 200 {
		t.Fatalf("timeout callback: %d", code)
	}
	if r.api.status("case_1") != "pending" || r.api.payoutSent() != 0 {
		t.Fatal("a timeout is not a failure and not a success")
	}
	f.finish(true)
	r.reconcile()
	if r.api.status("case_1") != "sent" {
		t.Fatal("the status query resolves it")
	}
}

// ---- configuration ----

func mobileEnv(extra map[string]string) func(string) string {
	m := map[string]string{"PAYOUT_RAIL": "paystack", "PAYSTACK_ENV": "sandbox", "PAYSTACK_SECRET_KEY": "sk_test_x",
		"PAYOUT_ROUTES":   `[{"prefix":"+233","provider":"paystack","currency":"GHS","network":"MTN"}]`,
		"PAYOUT_FX_RATES": `{"GHS":{"rate":"15.25","as_of":"2026-11-27T00:00:00Z"}}`, "PAYOUT_FX_MAX_AGE_HOURS": "24",
		"PAYOUT_LIMITS": `{"paystack:GHS":{"min":"1","max":"500"}}`}
	for k, v := range extra {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func TestMobileConfigNamesTheMissingVariable(t *testing.T) {
	build := func(get func(string) string) error {
		res, err := secrets.NewResolver(context.Background(), get, nil)
		if err != nil {
			return err
		}
		_, err = mobileRailFromEnv(context.Background(), get, res, &Gateway{}, secrets.Static("tok"))
		return err
	}
	if err := build(mobileEnv(nil)); err != nil {
		t.Fatalf("a complete configuration: %v", err)
	}
	cases := []struct {
		name string
		set  map[string]string
		want string
	}{
		{"no environment switch", map[string]string{"PAYSTACK_ENV": ""}, "PAYSTACK_ENV"},
		{"bad environment switch", map[string]string{"PAYSTACK_ENV": "live"}, "sandbox or production"},
		{"key and switch disagree", map[string]string{"PAYSTACK_ENV": "production"}, "disagree"},
		{"no secret key", map[string]string{"PAYSTACK_SECRET_KEY": ""}, "PAYSTACK_SECRET_KEY"},
		{"no routes", map[string]string{"PAYOUT_ROUTES": ""}, "PAYOUT_ROUTES"},
		{"no fx", map[string]string{"PAYOUT_FX_RATES": ""}, "PAYOUT_FX_RATES"},
		{"no max age", map[string]string{"PAYOUT_FX_MAX_AGE_HOURS": ""}, "PAYOUT_FX_MAX_AGE_HOURS"},
		{"no limits", map[string]string{"PAYOUT_LIMITS": ""}, "PAYOUT_LIMITS"},
		{"limits miss the route", map[string]string{"PAYOUT_LIMITS": `{"paystack:KES":{"min":"1","max":"5"}}`}, "paystack:GHS"},
		{"route to a disabled provider", map[string]string{"PAYOUT_ROUTES": `[{"prefix":"+233","provider":"flutterwave","currency":"GHS"}]`}, "does not enable"},
		{"unsupported currency for the provider", map[string]string{"PAYOUT_ROUTES": `[{"prefix":"+233","provider":"paystack","currency":"UGX","network":"MTN"}]`, "PAYOUT_FX_RATES": `{"UGX":{"rate":"1","as_of":"2026-11-27T00:00:00Z"}}`}, "Paystack"},
		{"unsafe base URL", map[string]string{"PAYSTACK_BASE_URL": "http://paystack.example.com"}, "https"},
		{"mixed with a synchronous rail", map[string]string{"PAYOUT_RAIL": "paystack,me"}, "cannot be combined"},
	}
	for _, c := range cases {
		err := build(mobileEnv(c.set))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error naming %q, got %v", c.name, c.want, err)
		} else if strings.Contains(err.Error(), "sk_test_x") {
			t.Errorf("%s: the error repeats the key", c.name)
		}
	}
}

func TestMobileConfigPerProvider(t *testing.T) {
	dir := t.TempDir()
	f := newFakeMpesa(t)
	certPath := filepath.Join(dir, "cert.pem")
	os.WriteFile(certPath, []byte(f.cert), 0o600)
	base := map[string]string{
		"PAYOUT_RAIL":             "mpesa,mtn-momo,flutterwave",
		"PAYOUT_ROUTES":           `[{"prefix":"+254","provider":"mpesa","currency":"KES","network":"MPESA"},{"prefix":"+256","provider":"mtn-momo","currency":"UGX"},{"prefix":"+233","provider":"flutterwave","currency":"GHS","network":"MTN"}]`,
		"PAYOUT_FX_RATES":         `{"KES":{"rate":"129.5","as_of":"2026-11-27T00:00:00Z"},"UGX":{"rate":"3700","as_of":"2026-11-27T00:00:00Z"},"GHS":{"rate":"15","as_of":"2026-11-27T00:00:00Z"}}`,
		"PAYOUT_FX_MAX_AGE_HOURS": "24",
		"PAYOUT_LIMITS":           `{"mpesa:KES":{"min":"10","max":"1000"},"mtn-momo:UGX":{"min":"500","max":"9999"},"flutterwave:GHS":{"min":"1","max":"99"}}`,
		"MPESA_ENV":               "sandbox", "MPESA_CONSUMER_KEY": "k", "MPESA_CONSUMER_SECRET": "s", "MPESA_SHORTCODE": "600123", "MPESA_INITIATOR_NAME": "op", "MPESA_INITIATOR_PASSWORD": "pw",
		"MPESA_CERT_PATH": certPath, "MPESA_CALLBACK_BASE_URL": "https://gw.example.com", "MPESA_CALLBACK_SECRET": mpesaSecret, "MPESA_CALLBACK_IPS": "196.201.214.0/24",
		"MTN_ENV": "sandbox", "MTN_TARGET_ENV": "sandbox", "MTN_SUBSCRIPTION_KEY": "sk", "MTN_API_USER": "u", "MTN_API_KEY": "k", "MTN_CALLBACK_KEY": mtnKey, "MTN_CALLBACK_BASE_URL": "https://gw.example.com",
		"FLW_ENV": "sandbox", "FLW_SECRET_KEY": "FLWSECK_TEST-abc", "FLW_WEBHOOK_HASH": "h",
	}
	build := func(over map[string]string) error {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range over {
			m[k] = v
		}
		get := func(k string) string { return m[k] }
		res, _ := secrets.NewResolver(context.Background(), get, nil)
		_, err := mobileRailFromEnv(context.Background(), get, res, &Gateway{}, secrets.Static("tok"))
		return err
	}
	if err := build(nil); err != nil {
		t.Fatalf("complete configuration: %v", err)
	}
	for name, c := range map[string]struct {
		over map[string]string
		want string
	}{
		"mpesa env":                    {map[string]string{"MPESA_ENV": ""}, "MPESA_ENV"},
		"mpesa consumer":               {map[string]string{"MPESA_CONSUMER_KEY": ""}, "MPESA_CONSUMER_KEY"},
		"mpesa secret":                 {map[string]string{"MPESA_CALLBACK_SECRET": "short"}, "at least 24"},
		"mpesa cert":                   {map[string]string{"MPESA_CERT_PATH": ""}, "MPESA_CERT"},
		"mpesa shortcode":              {map[string]string{"MPESA_SHORTCODE": ""}, "MPESA_SHORTCODE"},
		"mpesa ips":                    {map[string]string{"MPESA_CALLBACK_IPS": "not-an-ip"}, "MPESA_CALLBACK_IPS"},
		"mpesa production without ips": {map[string]string{"MPESA_ENV": "production", "MPESA_CALLBACK_IPS": ""}, "MPESA_CALLBACK_IPS is required"},
		"mtn env":                      {map[string]string{"MTN_ENV": ""}, "MTN_ENV"},
		"mtn target":                   {map[string]string{"MTN_TARGET_ENV": "mtnghana"}, "disagree"},
		"mtn sub key":                  {map[string]string{"MTN_SUBSCRIPTION_KEY": ""}, "MTN_SUBSCRIPTION_KEY"},
		"flw env":                      {map[string]string{"FLW_ENV": ""}, "FLW_ENV"},
		"flw live key":                 {map[string]string{"FLW_SECRET_KEY": "FLWSECK-live"}, "disagree"},
		"flw hash":                     {map[string]string{"FLW_WEBHOOK_HASH": ""}, "FLW_WEBHOOK_HASH"},
		"secret id local":              {map[string]string{"MPESA_CONSUMER_KEY_SECRET_ID": "arn:x"}, "MPESA_CONSUMER_KEY_SECRET_ID"},
	} {
		if err := build(c.over); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error naming %q, got %v", name, c.want, err)
		}
	}
}

func TestPayoutPausedFileAndDailyCapParsing(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "500": 50000, "12.5": 1250, "0.01": 1} {
		if got, err := parseDailyCap(in); err != nil || got != want {
			t.Errorf("%q -> %d %v", in, got, err)
		}
	}
	for _, bad := range []string{"0", "-5", "1.005", "abc", "1e3"} {
		if _, err := parseDailyCap(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	g := &Gateway{}
	if g.isPaused() {
		t.Fatal("no file configured: not paused")
	}
	g.pausedFile = filepath.Join(t.TempDir(), "p")
	if g.isPaused() {
		t.Fatal("file absent")
	}
	os.WriteFile(g.pausedFile, nil, 0o600)
	if !g.isPaused() {
		t.Fatal("file present: paused")
	}
}

// The kill switch and daily cap also guard the synchronous rails, through the real handlers.
func TestKillSwitchAndCapOnTheSimulatedRailThroughTheGateway(t *testing.T) {
	r := newRig(t, payCaps)
	ap := r.approve("case_1", 180, "sha256:"+strings.Repeat("c", 64))
	r.g.pausedFile = filepath.Join(t.TempDir(), "paused")
	os.WriteFile(r.g.pausedFile, nil, 0o600)
	if code, out := r.call(r.token, "treasury", payArgs(ap)); code != http.StatusServiceUnavailable {
		t.Fatalf("paused: %d %v", code, out)
	}
	if r.api.payouts["case_1"] != "" {
		t.Fatal("no payout row may be reserved while paused")
	}
	os.Remove(r.g.pausedFile)
	if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 200 || out["status"] != "sent" {
		t.Fatalf("resumed: %d %v", code, out)
	}
}

var _ = httptest.NewServer

// With PAYOUT_TOKEN set the gateway presents it to change payout state, and only for that: every
// other call keeps using the internal token.
func TestGatewayUsesThePayoutTokenOnlyForPayoutWrites(t *testing.T) {
	seen := map[string]string{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	g := &Gateway{apiURL: srv.URL, internal: "int", payoutToken: "pay", httpc: http.DefaultClient}
	ctx := context.Background()
	_ = g.post(ctx, "/internal/payouts/reserve", map[string]any{}, nil)
	_ = g.post(ctx, "/internal/payouts/pay_1/complete", map[string]any{}, nil)
	_ = g.get(ctx, "/internal/payouts/chain-recipient?case_id=c", nil)
	_ = g.post(ctx, "/internal/delegation-status", map[string]any{}, nil)
	want := map[string]string{
		"POST /internal/payouts/reserve":        "Bearer pay",
		"POST /internal/payouts/pay_1/complete": "Bearer pay",
		"GET /internal/payouts/chain-recipient": "Bearer int",
		"POST /internal/delegation-status":      "Bearer int",
	}
	for k, v := range want {
		if seen[k] != v {
			t.Errorf("%s: presented %q, want %q", k, seen[k], v)
		}
	}
}

// The status callback is the one M-Pesa webhook whose body is believed, so its URL secret is derived
// from the payout reference: a URL seen in a log confirms nothing else, and the secret shared with
// the other callbacks never appears in it.
func TestMPesaStatusCallbackSecretIsPerReference(t *testing.T) {
	f := newFakeMpesa(t)
	p := f.newProvider("https://gw.example.com", time.Now).(*MPesa)
	body := []byte(`{"Result":{"ResultCode":0,"OriginatorConversationID":"w1","TransactionID":"T1"}}`)
	status := func(secret, ref string) error {
		r := httptest.NewRequest("POST", "/webhooks/mpesa/status/"+secret+"/"+ref, nil)
		r.SetPathValue("secret", secret)
		r.SetPathValue("ref", ref)
		_, err := p.Webhook("status", r, body)
		return err
	}
	good := p.statusSecret("ref-A")
	if err := status(good, "ref-A"); err != nil {
		t.Fatalf("the derived secret for its own reference: %v", err)
	}
	if err := status(good, "ref-B"); err == nil {
		t.Error("a URL for one reference confirmed another")
	}
	if err := status(mpesaSecret, "ref-A"); err == nil {
		t.Error("the secret shared with the other callbacks must not authenticate a status callback")
	}
	if err := status("", "ref-A"); err == nil {
		t.Error("an empty secret")
	}
	if u := p.url("status", "ref-A"); strings.Contains(u, mpesaSecret) || !strings.HasSuffix(u, "/"+good+"/ref-A") {
		t.Errorf("the status URL must carry the derived secret and not the shared one: %s", u)
	}
	// The raw secret appears in no URL, and the result and timeout tokens are one-way: they cannot be used to
	// compute a status secret (the status callback is the one whose body is believed).
	for _, kind := range []string{"result", "timeout", "status"} {
		if u := p.url(kind, "ref-A"); strings.Contains(u, mpesaSecret) {
			t.Errorf("%s URL carries the raw callback secret: %s", kind, u)
		}
	}
	if u := p.url("result", ""); !strings.HasSuffix(u, "/"+mpesaURLSecret("result", "")) {
		t.Errorf("result URL: %s", u)
	}
	if p.url("result", "") == p.url("timeout", "") || strings.Contains(p.url("timeout", ""), p.urlSecret("result", "")) {
		t.Error("each kind of callback has its own token")
	}
	// A token seen in a result or timeout URL does not authenticate any other callback.
	for _, other := range []string{p.urlSecret("result", ""), p.urlSecret("timeout", "")} {
		if err := status(other, "ref-A"); err == nil {
			t.Error("a result or timeout token confirmed a status callback")
		}
	}
}
