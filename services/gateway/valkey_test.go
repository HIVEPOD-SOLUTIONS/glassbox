package main

import (
	"encoding/base64"

	"glassbox/lib"
	"glassbox/lib/delegation"
	"strings"
	"testing"
	"time"

	"glassbox/lib/cache"
	"glassbox/lib/cache/cachetest"
)

var com = "sha256:" + strings.Repeat("c", 64)

func cacheOn(t *testing.T, srv *cachetest.Server) *cache.Client {
	t.Helper()
	c, err := cache.New(cache.Config{Enabled: true, URL: srv.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// A token the API published as revoked is refused by the gateway even though the gateway's own
// cache is cold and the (fake) API has not been asked to say so.
func TestValkeyRevocationPublishedByTheAPIDeniesAtTheGateway(t *testing.T) {
	srv := cachetest.New(t, "")
	r := newRig(t, payCaps)
	r.g.cache = cacheOn(t, srv)
	ap := r.approve("case_1", 100, com)
	srv.Put(cache.RevokedKey(r.g.cache, r.hash), "1")
	if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_revoked" {
		t.Fatalf("%d %v", code, out)
	}
}

// A gateway that learns of a revocation from the API publishes it, and another replica then refuses
// the token without asking the API.
func TestValkeyRevocationIsSharedBetweenReplicas(t *testing.T) {
	srv := cachetest.New(t, "")
	r := newRig(t, payCaps)
	r.g.cache = cacheOn(t, srv)
	ap := r.approve("case_1", 100, com)
	r.api.delegations[r.hash].revoked = true
	if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_revoked" {
		t.Fatalf("%d %v", code, out)
	}
	if !srv.Has(cache.RevokedKey(r.g.cache, r.hash)) {
		t.Fatal("the revocation was not published")
	}
	if srv.TTL(cache.RevokedKey(r.g.cache, r.hash)) < 24*60*60*1e9 {
		t.Fatal("a published revocation must outlive any token")
	}
	other := &Gateway{cache: cacheOn(t, srv), revoked: map[string]time.Time{}, revokeTTL: r.g.revokeTTL, now: r.g.now}
	if !other.knownRevoked(r.hash) {
		t.Fatal("a second replica did not see the revocation")
	}
	if other.knownRevoked(r.hash + "x") {
		t.Fatal("an unrelated token was reported revoked")
	}
}

// Switched off, or down, the cache changes nothing: a key in it is ignored, and the API still
// refuses a revoked token.
func TestValkeyOffOrDownBehavesLikeNoCache(t *testing.T) {
	for _, mode := range []string{"disabled", "down", "nil"} {
		t.Run(mode, func(t *testing.T) {
			srv := cachetest.New(t, "")
			r := newRig(t, payCaps)
			switch mode {
			case "disabled":
				r.g.cache, _ = cache.New(cache.Config{Enabled: false, URL: srv.URL()})
			case "down":
				r.g.cache = cacheOn(t, srv)
				srv.SetDown(true)
			}
			ap := r.approve("case_1", 100, com)
			srv.Put(cache.RevokedKey(cacheOn(t, srv), r.hash), "1")
			if mode == "down" {
				srv.SetDown(true)
			}
			// The key must not matter: not revoked at the API, so the call is not refused as revoked.
			if code, out := r.call(r.token, "treasury", payArgs(ap)); out["failed_check"] == "token_revoked" {
				t.Fatalf("the cache decided a payout: %d %v", code, out)
			}
			// Revoked at the API: refused whatever the cache is doing.
			r.api.delegations[r.hash].revoked = true
			if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_revoked" {
				t.Fatalf("%d %v", code, out)
			}
		})
	}
}

// ---- the delegation status cache (sms.send and other non-payout tools only) ----

func vkSMS(r *rig, token []byte) (int, map[string]any) {
	return r.call(base64.URLEncoding.EncodeToString(token), "sms", map[string]any{"tool": "sms.send", "args": map[string]any{"to": "+254700000000", "text": "Hello"}})
}

// smsRig is a rig with an intake token that may send SMS, a cache on a fake server, and the status cache on.
func vkRig(t *testing.T, ttl time.Duration) (*rig, []byte, *cachetest.Server) {
	t.Helper()
	srv := cachetest.New(t, "")
	r := newRig(t, payCaps)
	r.g.cache = cacheOn(t, srv)
	r.g.delegationTTL = ttl
	intake, err := delegation.Issue(r.api.charity.Priv, "did:key:z6MkIntake", delegation.Caps{Tools: []string{"sms.send"}}, r.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r.api.delegations[lib.SHA256Hex(intake)] = &delState{id: "dlg_intake"}
	return r, intake, srv
}

func TestValkeyDelegationStatusIsReusedBriefly(t *testing.T) {
	r, intake, srv := vkRig(t, 5*time.Second)
	for i := 0; i < 3; i++ {
		if code, out := vkSMS(r, intake); code != 200 || out["queued"] != true {
			t.Fatalf("call %d: %d %v", i, code, out)
		}
	}
	if r.api.statusCalls != 1 {
		t.Fatalf("the API was asked %d times, want 1", r.api.statusCalls)
	}
	key := cache.DelegationKey(r.g.cache, lib.SHA256Hex(intake))
	if srv.Value(key) != "dlg_intake" || srv.TTL(key) != 5*time.Second {
		t.Fatalf("cached %q for %v", srv.Value(key), srv.TTL(key))
	}
	// The entry is only an id: nothing else about the delegation is kept.
	for _, c := range srv.Commands() {
		if strings.Contains(c, "caps") || strings.Contains(c, "treasury.pay") {
			t.Fatalf("more than an id reached the cache: %q", c)
		}
	}
}

// A revocation the API published stops the token at once, with no call to the API and whether or not
// the status entry was cleared.
func TestValkeyRevocationBeatsACachedActiveAnswer(t *testing.T) {
	r, intake, srv := vkRig(t, 30*time.Second)
	if code, _ := vkSMS(r, intake); code != 200 {
		t.Fatalf("first call %d", code)
	}
	calls := r.api.statusCalls
	srv.Put(cache.RevokedKey(r.g.cache, lib.SHA256Hex(intake)), "1") // the API's revoke; the active entry is still there
	if code, out := vkSMS(r, intake); code != 403 || out["failed_check"] != "token_revoked" {
		t.Fatalf("%d %v", code, out)
	}
	if r.api.statusCalls != calls {
		t.Fatal("a revoked token should be refused without asking the API")
	}
}

// If the API could not reach Valkey when it revoked, a stale "active" entry lives for at most the TTL,
// and then the API is asked and refuses.
func TestValkeyStaleActiveAnswerEndsWithItsTTL(t *testing.T) {
	r, intake, srv := vkRig(t, 5*time.Second)
	if code, _ := vkSMS(r, intake); code != 200 {
		t.Fatalf("first call %d", code)
	}
	r.api.delegations[lib.SHA256Hex(intake)].revoked = true // revoked at the API; Valkey was not told
	if code, _ := vkSMS(r, intake); code != 200 {
		t.Fatal("within the TTL the cached answer is still used")
	}
	srv.Advance(6 * time.Second)
	if code, out := vkSMS(r, intake); code != 403 || out["failed_check"] != "token_revoked" {
		t.Fatalf("after the TTL: %d %v", code, out)
	}
}

// treasury.pay never uses the status cache: a cached active entry cannot let a revoked token pay.
func TestValkeyNeverCachesPayoutDecisions(t *testing.T) {
	r, _, srv := vkRig(t, 30*time.Second)
	ap := r.approve("case_1", 100, com)
	srv.Put(cache.DelegationKey(r.g.cache, r.hash), "dlg_1")
	r.api.delegations[r.hash].revoked = true
	if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_revoked" {
		t.Fatalf("%d %v", code, out)
	}
}

func TestValkeyStatusCacheOffAndUnknownTokens(t *testing.T) {
	r, intake, srv := vkRig(t, 0) // VALKEY_DELEGATION_TTL_SECONDS=0
	vkSMS(r, intake)
	vkSMS(r, intake)
	if r.api.statusCalls != 2 || srv.Has(cache.DelegationKey(r.g.cache, lib.SHA256Hex(intake))) {
		t.Fatalf("with the TTL at 0 the API is asked every time and nothing is stored (%d calls)", r.api.statusCalls)
	}
	r2, _, srv2 := vkRig(t, 5*time.Second)
	stranger, _ := delegation.Issue(r2.api.charity.Priv, "did:key:z6MkStranger", delegation.Caps{Tools: []string{"sms.send"}}, r2.now.Add(time.Hour))
	for i := 0; i < 2; i++ {
		if code, out := vkSMS(r2, stranger); code != 403 || out["failed_check"] != "token_unknown" {
			t.Fatalf("%d %v", code, out)
		}
	}
	if r2.api.statusCalls != 2 || srv2.Has(cache.DelegationKey(r2.g.cache, lib.SHA256Hex(stranger))) {
		t.Fatal("an unknown token must never be cached")
	}
}

func TestDelegationCacheTTLSetting(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
		bad  bool
	}{{"", 5 * time.Second, false}, {"0", 0, false}, {"12", 12 * time.Second, false}, {"30", 30 * time.Second, false}, {"31", 0, true}, {"-1", 0, true}, {"soon", 0, true}} {
		got, err := delegationCacheTTL(tc.in)
		if (err != nil) != tc.bad || got != tc.want {
			t.Errorf("%q: %v, %v", tc.in, got, err)
		}
	}
}
