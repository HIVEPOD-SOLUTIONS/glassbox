package main

import (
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
