package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A Paystack confirmation that carries an amount but no currency says nothing about what was paid:
// the gateway only compares a currency the provider names, so it must not be confirmed.
func TestPaystackConfirmationNeedsACurrency(t *testing.T) {
	answer := func(body string) StatusResult {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
		}))
		defer srv.Close()
		p := &Paystack{Base: srv.URL, Env: "sandbox", SecretKey: src("sk_test_x")}
		return p.Status(context.Background(), StatusQuery{WireRef: "ref1"})
	}
	if r := answer(`{"status":true,"data":{"status":"success","reference":"ref1","amount":12950,"currency":"KES"}}`); r.State != StConfirmed || !r.HasAmount || r.AmountMinor != 12950 || r.Currency != "KES" {
		t.Fatalf("a complete confirmation: %+v", r)
	}
	if r := answer(`{"status":true,"data":{"status":"success","reference":"ref1","amount":12950}}`); r.State != StUnknown || r.HasAmount {
		t.Fatalf("no currency must not confirm: %+v", r)
	}
	if r := answer(`{"status":true,"data":{"status":"success","reference":"ref1","amount":"x","currency":"KES"}}`); r.State != StUnknown {
		t.Fatalf("an unreadable amount must not confirm: %+v", r)
	}
}
