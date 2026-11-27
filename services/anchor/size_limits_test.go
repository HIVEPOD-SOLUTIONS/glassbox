package main

import (
	"context"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/kms/kmstest"
)

func TestAnchorRecordFitsKMSLimit(t *testing.T) {
	did := lib.DevSigner("charity").DID
	cp := lib.Checkpoint{LogID: strings.Repeat("l", 64), Size: 1<<63 - 1, Root: lib.SHA256Hex([]byte("r")), Signer: lib.DevSigner("log").DID}
	rec := lib.NewRecord("checkpoint.anchor", did, "log_"+cp.LogID, anchorRecordBody(cp, "metaearth-testnet", strings.Repeat("F", 64)))
	rec.Signer = lib.DevSigner("anchor").DID
	n, err := rec.SigningSize()
	if err != nil || n > 4096/2 {
		t.Fatalf("checkpoint.anchor signs %d bytes (%v), want well under 4096", n, err)
	}
	f := kmstest.New()
	f.AddEd25519("k")
	s, err := lib.NewKMSSigner(context.Background(), f, "k")
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Sign(s); err != nil {
		t.Fatal(err)
	}
	t.Logf("checkpoint.anchor %d bytes", n)
}
