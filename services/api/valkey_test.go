package main

import (
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/cache"
	"glassbox/lib/cache/cachetest"
)

func cacheOn(t *testing.T, srv *cachetest.Server) *cache.Client {
	t.Helper()
	c, err := cache.New(cache.Config{Enabled: true, URL: srv.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// Two replicas share one count through Valkey, so the limit holds across them.
func TestSharedRateLimitHoldsAcrossReplicas(t *testing.T) {
	srv := cachetest.New(t, "")
	c := cacheOn(t, srv)
	a, b := newRateLimiter(3, time.Minute), newRateLimiter(3, time.Minute)
	for _, l := range []*rateLimiter{a, b} {
		l.shared, l.scope = c, "t"
	}
	allowed := 0
	for i := 0; i < 6; i++ {
		l := a
		if i%2 == 1 {
			l = b
		}
		if l.allow("203.0.113.9") {
			allowed++
		}
	}
	if allowed != 3 {
		t.Fatalf("3 allowed in all, got %d (each replica alone would have allowed 3)", allowed)
	}
	if !a.allow("203.0.113.10") {
		t.Fatal("another caller must not share the count")
	}
}

// Valkey can only tighten the limit. Down, off or absent, the in-memory limit applies exactly as before.
func TestSharedRateLimitNeverLoosensTheLocalOne(t *testing.T) {
	srv := cachetest.New(t, "")
	down := cacheOn(t, srv)
	srv.SetDown(true)
	off, _ := cache.New(cache.Config{})
	for name, shared := range map[string]*cache.Client{"down": down, "off": off, "nil": nil} {
		l := newRateLimiter(2, time.Minute)
		l.shared, l.scope = shared, "t"
		if !l.allow("k") || !l.allow("k") || l.allow("k") {
			t.Errorf("%s: the local limit of two was not enforced", name)
		}
	}
	// And a roomy shared count does not lift the local limit.
	srv.SetDown(false)
	l := newRateLimiter(2, time.Minute)
	l.shared, l.scope = cacheOn(t, srv), "t"
	l2 := newRateLimiter(100, time.Minute)
	l2.shared, l2.scope = l.shared, "other"
	if !l.allow("k") || !l.allow("k") || l.allow("k") {
		t.Error("a working cache loosened the local limit")
	}
}

// A revoked delegation is published to Valkey after the commit, keyed by its token hash, and a failed
// or absent cache does not stop the revoke.
func TestRevokePublishesToValkey(t *testing.T) {
	for _, mode := range []string{"on", "down", "off"} {
		t.Run(mode, func(t *testing.T) {
			e := setup(t)
			srv := cachetest.New(t, "")
			switch mode {
			case "on", "down":
				e.app.cache = cacheOn(t, srv)
			}
			agent := lib.DevSigner("payout-agent")
			code, dlg := e.call("POST", "/v1/delegations", staffH("stf_admin"), map[string]any{"agent_did": agent.DID, "tools": []string{"treasury.pay"}, "per_tx_usd": 100, "per_period_usd": 500, "period_secs": 3600})
			e.expect(201, code, dlg, "issue")
			th, _ := dlg["token_hash"].(string)
			key := cache.RevokedKey(e.app.cache, th)
			if mode == "on" && srv.Has(key) {
				t.Fatal("published before the revoke")
			}
			dkey := cache.DelegationKey(e.app.cache, th)
			srv.Put(dkey, dlg["id"].(string)) // a gateway's cached "active" answer
			if mode == "down" {
				srv.SetDown(true)
			}
			code, out := e.call("POST", "/v1/delegations/"+dlg["id"].(string)+"/revoke", staffH("stf_admin"), nil)
			e.expect(200, code, out, "revoke")
			if mode == "on" && srv.Has(dkey) {
				t.Fatal("the gateways' cached active answer was not cleared")
			}
			if mode == "on" && (!srv.Has(key) || srv.TTL(key) < 24*time.Hour) {
				t.Fatalf("the revocation was not published for long enough (ttl %v)", srv.TTL(key))
			}
			// The database says revoked whatever the cache did.
			_, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": "case_none", "token_hash": th})
			if pc["revoked"] != true {
				t.Fatalf("revoked flag: %v", pc)
			}
			// A second revoke is refused and publishes nothing new.
			if code, _ := e.call("POST", "/v1/delegations/"+dlg["id"].(string)+"/revoke", staffH("stf_admin"), nil); code != 409 {
				t.Fatalf("second revoke: %d", code)
			}
		})
	}
}
