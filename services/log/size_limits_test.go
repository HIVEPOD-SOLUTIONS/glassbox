package main

import (
	"context"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/kms/kmstest"
)

// A checkpoint for the longest allowed LOG_ID, at the largest tree size, signs through KMS.
func TestCheckpointFitsKMSLimit(t *testing.T) {
	f := kmstest.New()
	f.AddEd25519("k")
	s, err := lib.NewKMSSigner(context.Background(), f, "k")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := lib.SignCheckpointE(s, strings.Repeat("l", maxLogIDLen), 1<<63-1, lib.EmptyRoot(), "2026-12-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cp.Note); n > 4096/2 {
		t.Fatalf("checkpoint note is %d bytes", n)
	}
	t.Logf("checkpoint note %d bytes", len(cp.Note))
}
