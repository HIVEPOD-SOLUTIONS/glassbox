package main

import (
	"context"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/kms/kmstest"
)

const wellUnder = 4096 / 2

func fitsKMS(t *testing.T, name string, rec lib.Record) int {
	t.Helper()
	rec.Signer = lib.DevSigner("gateway").DID
	n, err := rec.SigningSize()
	if err != nil {
		t.Fatal(err)
	}
	if n > wellUnder {
		t.Errorf("%s: largest body signs %d bytes, over %d (KMS limit is 4096)", name, n, wellUnder)
	}
	f := kmstest.New()
	f.AddEd25519("k")
	s, err := lib.NewKMSSigner(context.Background(), f, "k")
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Sign(s); err != nil {
		t.Errorf("%s: does not sign through KMS: %v", name, err)
	}
	t.Logf("%-14s %4d bytes", name, n)
	return n
}

// The tool name and the case_id come from the agent's request. However long they are, the records
// the gateway writes stay far below the KMS signing limit.
func TestGatewayRecordsFitKMSLimitWhateverTheAgentSends(t *testing.T) {
	did := lib.DevSigner("charity").DID
	hash := lib.SHA256Hex([]byte("x"))
	for _, size := range []int{10, maxRecordField, maxRecordField + 1, 5000, 1 << 20} {
		long := strings.Repeat("a", size)
		dlg := lib.NewID("dlg")
		fitsKMS(t, "gateway.block", lib.NewRecord("gateway.block", did, boundedField(long), gatewayBlockBody(dlg, long, hash, "approval_amount_matches")))
		fitsKMS(t, "agent.action", lib.NewRecord("agent.action", did, boundedField(long), agentActionBody(dlg, long, hash, hash)))
	}
	// The largest legitimate payout.sent: real ids, a 64-hex chain hash, the largest amount.
	caseID := lib.NewID("case")
	fitsKMS(t, "payout.sent", lib.NewRecord("payout.sent", did, caseID, payoutSentBody(caseID, 999999999.99, "me-treasury", strings.Repeat("A", 64), hash)))
	// The mobile-money payout.sent carries the provider, currency, local amount and rate too.
	fitsKMS(t, "payout.sent mm", lib.NewRecord("payout.sent", did, caseID, payoutSentBodyMobile(caseID, 999999999.99, "mobile-money", strings.Repeat("A", 128), hash, "flutterwave", "KES", 9999999999999, "129.123456789012345")))
	// A reference several times longer than any chain's still fits.
	fitsKMS(t, "payout.sent+", lib.NewRecord("payout.sent", did, caseID, payoutSentBody(caseID, 999999999.99, "me-treasury", strings.Repeat("A", 512), hash)))
}

func TestBoundedField(t *testing.T) {
	if boundedField("treasury.pay") != "treasury.pay" || boundedField(strings.Repeat("x", maxRecordField)) != strings.Repeat("x", maxRecordField) {
		t.Fatal("short values must be unchanged")
	}
	long := strings.Repeat("x", maxRecordField+1)
	got := boundedField(long)
	if got != lib.SHA256Hex([]byte(long)) || got == boundedField(long+"y") {
		t.Fatalf("overlong values become their distinct hash: %s", got)
	}
}
