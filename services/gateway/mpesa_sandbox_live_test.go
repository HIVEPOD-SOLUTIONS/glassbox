package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/secrets"
)

// TestMpesaSandboxLive runs one KES 12 payout through the real gateway payout code and the real M-Pesa provider
// against the Daraja SANDBOX, then waits up to five minutes for Safaricom's callbacks. It is opt-in and does
// nothing by default. To run it:
//
//  1. put the MPESA_* and PAYOUT_* settings in the environment (MPESA_ENV must be sandbox);
//  2. open a public https tunnel to this machine's 127.0.0.1:8082 (use 127.0.0.1, not localhost, which may be IPv6),
//     for example: ssh -R 80:127.0.0.1:8082 nokey@localhost.run;
//  3. GB_MPESA_LIVE=1 GB_TUNNEL_URL=https://<the tunnel's address> go test -run TestMpesaSandboxLive -v .
//
// MPESA_SHORTCODE must be "Party A" from the portal's Test Credentials page, not the Business ShortCode.
// GB_WAIT_SECONDS shortens or lengthens the wait (default 300); it stops early once the gateway has a final or
// unknown answer. It uses the sandbox test phone number and a fake API, never a database or a real recipient. The log lines
// show each callback's path (with the secret hidden) and Safaricom's result code, never a credential.
func TestMpesaSandboxLive(t *testing.T) {
	if os.Getenv("GB_MPESA_LIVE") != "1" {
		t.Skip("GB_MPESA_LIVE=1 and GB_TUNNEL_URL are needed (see the comment above this test)")
	}
	if os.Getenv("MPESA_ENV") != "sandbox" {
		t.Fatal("refusing to run: MPESA_ENV is not sandbox")
	}
	tunnel := os.Getenv("GB_TUNNEL_URL")
	getenv := func(k string) string {
		if k == "MPESA_CALLBACK_BASE_URL" {
			return tunnel
		}
		return os.Getenv(k)
	}
	res, _ := secrets.NewResolver(context.Background(), getenv, nil)
	prov, err := mpesaFromEnv(railEnv{ctx: context.Background(), getenv: getenv, res: res, rail: "mpesa"})
	if err != nil {
		t.Fatal(err)
	}

	base := &fakeAPI{recipients: map[string]chainRec{}, charity: lib.DevSigner("charity"), rules: lib.DevSigner("rules"), approvals: map[string]lib.Approval{},
		delegations: map[string]*delState{}, verified: map[string]bool{}, payouts: map[string]string{}}
	api := newMobAPI(base)
	api.clock = time.Now
	as := httptest.NewServer(api)
	defer as.Close()
	r := &mrig{t: t, api: api, now: time.Now(), logs: &logBuf{}, salt: []byte("salty-salt-1234567890")}
	api.clock = r.clock
	g := &Gateway{signer: lib.DevSigner("gateway"), payer: lib.DevSigner("payout"), ledger: lib.NewLogClient(as.URL, ""), apiURL: as.URL, httpc: http.DefaultClient,
		now: r.clock, revoked: map[string]time.Time{}, revokeTTL: time.Second, charity: base.charity.DID}
	r.g = g
	r.mux = http.NewServeMux()
	ln, err := net.Listen("tcp", "127.0.0.1:8082")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		q.Body = io.NopCloser(bytes.NewReader(b))
		parts := strings.Split(strings.Trim(q.URL.Path, "/"), "/")
		shown := q.URL.Path
		if len(parts) >= 4 && parts[0] == "webhooks" {
			parts[3] = "<secret>"
			shown = "/" + strings.Join(parts, "/")
		}
		var d struct {
			Result struct {
				ResultCode any
				ResultDesc string
			}
		}
		json.Unmarshal(b, &d)
		t.Logf("HTTP IN %s %s %s (%d bytes) ResultCode=%v %q", time.Now().Format("15:04:05"), q.Method, shown, len(b), d.Result.ResultCode, d.Result.ResultDesc)
		r.mux.ServeHTTP(w, q)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	fx, _ := parseFX(`{"KES":"129.50"}`, time.Now().UTC().Format(time.RFC3339), "24")
	routes := []Route{{Prefix: "+254", Provider: "mpesa", Currency: "KES", Network: "MPESA"}}
	r.mr = NewMobileRail(g, []Provider{prov}, routes, fx, limitsFor("mpesa", "KES", "10", "250000"))
	r.mr.now = r.clock
	r.mr.Mount(r.mux)

	cid := fmt.Sprintf("case_live_%d", time.Now().Unix())
	ap := r.newCase(cid, 0.10, "+254708374149")
	out, err := r.pay(ap)
	t.Logf("pay returned: %v err=%v", out, err)
	wait := 300 * time.Second
	if n, err := strconv.Atoi(os.Getenv("GB_WAIT_SECONDS")); err == nil && n > 0 {
		wait = time.Duration(n) * time.Second
	}
	deadline := time.Now().Add(wait)
	last := ""
	for time.Now().Before(deadline) {
		st := api.status(cid)
		ev := api.lastEvent(cid)
		line := fmt.Sprintf("payout=%s events=%d state=%v", st, api.eventCount(cid), ev.State)
		if line != last {
			t.Log(line)
			last = line
		}
		if st == "sent" || st == "failed" || ev.State == "unknown" || ev.State == "failed" {
			break // settled, or Safaricom has answered and the gateway cannot tell: nothing more will come
		}
		time.Sleep(3 * time.Second)
		if time.Since(deadline.Add(-wait)) > wait/2 {
			r.mr.ReconcileOnce(context.Background())
		}
	}
	r.mr.Wait()
	ev := api.lastEvent(cid)
	t.Logf("FINAL payout=%s state=%v raw=%v provider_ref=%v local_minor=%d completes=%d", api.status(cid), ev.State, ev.RawStatus, ev.ProviderRef, ev.AmountLocalMinor, len(api.completes))
	for _, c := range api.completes {
		t.Logf("complete: status=%v tx_ref=%v", c["status"], c["tx_ref"])
	}
	if strings.Contains(fmt.Sprint(ev), os.Getenv("MPESA_CONSUMER_SECRET")) {
		t.Fatal("a secret reached the event")
	}
}
