package lib

import (
	"bytes"
	"crypto/sha256"
	"testing"
)

func TestJCS(t *testing.T) {
	got, err := JCS(map[string]any{"b": 1, "a": []any{true, nil, "x<y"}, "n": 4.5, "big": 1e21, "small": 0.000001, "e": 1e-7})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":[true,null,"x<y"],"b":1,"big":1e+21,"e":1e-7,"n":4.5,"small":0.000001}`
	if string(got) != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestSignVerifyRecord(t *testing.T) {
	s := DevSigner("test")
	r := NewRecord("donation.received", s.DID, "don_1", map[string]any{"amount": 500})
	if err := r.Sign(s); err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := r.VerifySignature(); err != nil {
		t.Fatal(err)
	}
	r.Body["amount"] = 501
	if r.VerifySignature() == nil {
		t.Fatal("tampered record verified")
	}
}

func TestDIDRoundTrip(t *testing.T) {
	s := DevSigner("x")
	pub, err := PubFromDID(s.DID)
	if err != nil || DIDFromPub(pub) != s.DID {
		t.Fatalf("did round trip failed: %v", err)
	}
	if s.DID[:12] != "did:key:z6Mk" {
		t.Fatalf("expected z6Mk prefix, got %s", s.DID)
	}
}

func TestMerkleAgainstRFC6962Reference(t *testing.T) {
	// Naive reference MTH over leaf hashes.
	var mth func(d [][]byte) []byte
	mth = func(d [][]byte) []byte {
		if len(d) == 0 {
			return EmptyRoot()
		}
		if len(d) == 1 {
			return d[0]
		}
		k := int(splitPoint(uint64(len(d))))
		return hashChildren(mth(d[:k]), mth(d[k:]))
	}
	tr := NewTree()
	var leaves [][]byte
	for i := 0; i < 40; i++ {
		h := sha256.Sum256([]byte{0, byte(i)})
		tr.Append(h[:])
		leaves = append(leaves, h[:])
		if !bytes.Equal(tr.Root(uint64(i+1)), mth(leaves)) {
			t.Fatalf("root mismatch at size %d", i+1)
		}
	}
	for n := uint64(1); n <= 40; n++ {
		root := tr.Root(n)
		for m := uint64(0); m < n; m++ {
			p, err := tr.InclusionProof(m, n)
			if err != nil || !VerifyInclusion(tr.Leaf(m), m, n, p, root) {
				t.Fatalf("inclusion %d/%d failed", m, n)
			}
			if VerifyInclusion(tr.Leaf((m+1)%n), m, n, p, root) && n > 1 {
				t.Fatalf("wrong leaf verified %d/%d", m, n)
			}
		}
		for m := uint64(1); m <= n; m++ {
			p, err := tr.ConsistencyProof(m, n)
			if err != nil || !VerifyConsistency(m, n, tr.Root(m), root, p) {
				t.Fatalf("consistency %d->%d failed", m, n)
			}
			if m < n && VerifyConsistency(m, n, tr.Root(m), tr.Root(n-1), p) && n-1 != n {
				// root2 mismatch must fail unless trees coincide, which they cannot here.
				t.Fatalf("consistency %d->%d verified against wrong root", m, n)
			}
		}
	}
}

func TestCheckpoint(t *testing.T) {
	s := DevSigner("log")
	cp := SignCheckpoint(s, "glassbox", 8, EmptyRoot(), "2026-12-01T00:00:00Z")
	if err := cp.Verify(); err != nil {
		t.Fatal(err)
	}
	cp.Size = 9
	if cp.Verify() == nil {
		t.Fatal("tampered checkpoint verified")
	}
}

func TestULID(t *testing.T) {
	a, b := NewULID(), NewULID()
	if len(a) != 26 || a == b {
		t.Fatalf("bad ulids %s %s", a, b)
	}
}
