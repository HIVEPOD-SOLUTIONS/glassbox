package attest_test

// Cross-language vectors. crates/attest loads testdata/attest-vectors.json and must agree with this
// Go code on every case.
//
//	GLASSBOX_WRITE_VECTORS=1 go test ./attest -run TestVectors   # (re)generate ../testdata/attest-vectors.json
//	go test ./attest -run TestVectors                            # assert Go reproduces the stored verdicts
//
// Certificates and signatures are random per generation (ECDSA), so regenerating changes the file;
// the cases themselves are fixed. Everything is synthetic: a test root, never AWS.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"glassbox/lib/attest"
	"glassbox/lib/attest/attesttest"
)

const (
	vectorsPath = "../testdata/attest-vectors.json"
	realPath    = "../testdata/attest-real.json"
	model       = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	input       = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

var fixedNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type verdict struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type vcase struct {
	Name    string         `json:"name"`
	Request attest.Request `json:"request"`
	Expect  verdict        `json:"expect"`
}

type vectorFile struct {
	Description   string  `json:"description"`
	TestRootPEM   string  `json:"test_root_pem"`
	AWSRootSHA256 string  `json:"aws_root_sha256"`
	Cases         []vcase `json:"cases"`
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestPinnedRootFingerprint(t *testing.T) {
	// The literal below is copied from AWS's documentation, not from the code under test:
	// https://docs.aws.amazon.com/enclaves/latest/user/verify-root.html (SHA-256, colons removed)
	const published = "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b"
	der, err := attest.PinnedRootDER()
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(der); hex.EncodeToString(sum[:]) != published {
		t.Fatalf("embedded root fingerprint %x != published %s", sum, published)
	}
	if attest.AWSRootSHA256 != published {
		t.Fatal("AWSRootSHA256 constant differs from the published fingerprint")
	}
}

func TestRootsFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	// Default: the pinned AWS root, not a test root.
	r, err := attest.RootsFromEnv(env(nil))
	if err != nil || r.Test || r.SHA256() != attest.AWSRootSHA256 || r.PEM != "" {
		t.Fatalf("default roots = %+v, %v", r, err)
	}
	// The test root needs the explicit variable.
	r, err = attest.RootsFromEnv(env(map[string]string{attest.TestRootEnv: attesttest.TestRootPEM()}))
	if err != nil || !r.Test || r.SHA256() == attest.AWSRootSHA256 {
		t.Fatalf("test roots = %+v, %v", r, err)
	}
	// Refused in production, whichever way production is signalled.
	for _, prod := range []map[string]string{{"GLASSBOX_ENV": "production"}, {"GLASSBOX_ENV": " Prod "}, {"GLASSBOX_KEY_PROVIDER": "aws-kms"}} {
		prod[attest.TestRootEnv] = attesttest.TestRootPEM()
		if _, err := attest.RootsFromEnv(env(prod)); err == nil {
			t.Fatalf("test root accepted in %v", prod)
		}
	}
	// Junk is refused, not ignored.
	if _, err := attest.RootsFromEnv(env(map[string]string{attest.TestRootEnv: "junk"})); err == nil {
		t.Fatal("junk PEM accepted")
	}
	// A chain from the test root does not verify against the default (AWS) root.
	p := attesttest.NewPKI(attesttest.PKIOptions{Now: fixedNow})
	inf := attesttest.BuildInference(p, attesttest.NewEnclave(), fixedNow, model, input, []byte("out"), nil)
	_, err = attest.Verify(attest.Request{DocumentB64: b64(inf.Document), Now: fixedNow.Unix()})
	if e, ok := err.(*attest.Error); !ok || e.Code != "chain_root_mismatch" {
		t.Fatalf("test chain under the AWS root: %v", err)
	}
}

func TestTestRootIsDeterministic(t *testing.T) {
	// The committed test root must be the one the derived key signs for, or no synthetic chain verifies.
	p := attesttest.NewPKI(attesttest.PKIOptions{Now: fixedNow})
	if p.RootPEM != attesttest.TestRootPEM() {
		t.Fatal("PKI does not use the committed test root")
	}
	inf := attesttest.BuildInference(p, attesttest.NewEnclave(), fixedNow, model, input, []byte("out"), nil)
	root := p.RootPEM
	if _, err := attest.Verify(attest.Request{DocumentB64: b64(inf.Document), RootPEM: &root, Now: fixedNow.Unix(), Policy: &inf.Policy, Receipt: &inf.Receipt}); err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T) []vcase {
	t.Helper()
	now := fixedNow.Unix()
	root := attesttest.TestRootPEM()
	enclave := attesttest.NewEnclave()
	out := []byte("the model said this")
	var cases []vcase
	add := func(name string, req attest.Request, want string) {
		if req.RootPEM == nil {
			req.RootPEM = &root
		}
		cases = append(cases, vcase{Name: name, Request: req, Expect: verdict{OK: want == "", Error: want}})
	}
	pki := func(o attesttest.PKIOptions) *attesttest.PKI { o.Now = fixedNow; return attesttest.NewPKI(o) }
	inf := func(p *attesttest.PKI, m func(*attesttest.DocOptions)) attesttest.Inference {
		return attesttest.BuildInference(p, enclave, fixedNow.Add(-60*time.Second), model, input, out, m)
	}
	// reqFull: document + policy + receipt.
	full := func(i attesttest.Inference) attest.Request {
		pol, rc := i.Policy, i.Receipt
		return attest.Request{DocumentB64: b64(i.Document), Now: now, Policy: &pol, Receipt: &rc}
	}
	docOnly := func(i attesttest.Inference) attest.Request {
		return attest.Request{DocumentB64: b64(i.Document), Now: now}
	}
	good := pki(attesttest.PKIOptions{})
	g := inf(good, nil)

	add("valid_document_only", docOnly(g), "")
	add("valid_with_policy", func() attest.Request { r := docOnly(g); p := g.Policy; r.Policy = &p; return r }(), "")
	add("valid_receipt_with_policy", full(g), "")
	add("valid_two_intermediates", full(inf(pki(attesttest.PKIOptions{Intermediates: 2}), nil)), "")
	add("valid_no_intermediates", full(inf(pki(attesttest.PKIOptions{NoIntermediates: true}), nil)), "")
	add("valid_untagged_cose", full(inf(good, func(o *attesttest.DocOptions) { o.NoTag = true })), "")
	add("valid_policy_with_pcr8", func() attest.Request {
		r := full(g)
		p8 := hex.EncodeToString(attesttest.DefaultPCRs()[8])
		pol := g.Policy
		pol.PCR8 = &p8
		r.Policy = &pol
		return r
	}(), "")
	add("valid_expect_nonce", func() attest.Request {
		i := inf(good, func(o *attesttest.DocOptions) { o.Nonce = []byte("nonce-123") })
		r := docOnly(i)
		n := hex.EncodeToString([]byte("nonce-123"))
		r.Expect = &attest.Expect{NonceHex: &n}
		return r
	}(), "")

	// Cryptographic faults.
	add("wrong_signer", full(inf(good, func(o *attesttest.DocOptions) { o.SignWith = good.OtherKey })), "cose_signature_invalid")
	add("tampered_payload", full(inf(good, func(o *attesttest.DocOptions) { o.TamperPayload = true })), "cose_signature_invalid")
	add("wrong_root", func() attest.Request {
		return full(inf(pki(attesttest.PKIOptions{FreshRoot: true}), nil)) // chain to another root, trusted root is the test root
	}(), "chain_root_mismatch")
	add("production_root_rejects_test_chain", full(g), "chain_root_mismatch")
	cases[len(cases)-1].Request.RootPEM = nil // the default: the pinned AWS root
	add("expired_leaf", full(inf(pki(attesttest.PKIOptions{LeafNotBefore: fixedNow.Add(-48 * time.Hour), LeafNotAfter: fixedNow.Add(-time.Hour)}), nil)), "chain_expired")
	add("leaf_not_yet_valid", full(inf(pki(attesttest.PKIOptions{LeafNotBefore: fixedNow.Add(time.Hour), LeafNotAfter: fixedNow.Add(48 * time.Hour)}), nil)), "chain_not_yet_valid")
	add("intermediate_not_signed_by_root", func() attest.Request {
		other := pki(attesttest.PKIOptions{FreshRoot: true})
		i := inf(good, func(o *attesttest.DocOptions) {
			o.Mutate = func(m map[string]any) { m["cabundle"] = [][]byte{good.CABundle[0], other.CABundle[1]} }
		})
		return full(i)
	}(), "chain_signature")
	add("leaf_key_not_p384", full(inf(pki(attesttest.PKIOptions{LeafP256: true}), nil)), "chain_alg")
	add("leaf_unknown_critical_extension", full(inf(pki(attesttest.PKIOptions{LeafCritical: true}), nil)), "chain_critical_extension")
	add("leaf_is_ca", full(inf(pki(attesttest.PKIOptions{LeafIsCA: true}), nil)), "chain_not_ca")
	add("intermediate_not_ca", full(inf(pki(attesttest.PKIOptions{MidNotCA: true}), nil)), "chain_not_ca")
	add("intermediate_no_certsign", full(inf(pki(attesttest.PKIOptions{MidNoCertSign: true}), nil)), "chain_key_usage")
	add("leaf_no_digital_signature", full(inf(pki(attesttest.PKIOptions{LeafNoSig: true}), nil)), "chain_key_usage")
	add("path_len_violated", full(inf(pki(attesttest.PKIOptions{Intermediates: 2, MidPathLen0: true}), nil)), "chain_path_len")
	add("garbage_cabundle_certificate", full(inf(good, func(o *attesttest.DocOptions) {
		o.Mutate = func(m map[string]any) { m["cabundle"] = [][]byte{good.CABundle[0], []byte("not a certificate")} }
	})), "cert_parse")

	// Policy and freshness.
	add("wrong_pcr0", func() attest.Request {
		r := full(g)
		pol := g.Policy
		pol.PCR0 = hex.EncodeToString(attesttest.PCR("some other image"))
		r.Policy = &pol
		return r
	}(), "pcr_mismatch")
	add("policy_requires_missing_pcr8", func() attest.Request {
		i := inf(good, func(o *attesttest.DocOptions) {
			o.PCRs = attesttest.DefaultPCRs()
			delete(o.PCRs, 8)
		})
		r := full(i)
		p8 := hex.EncodeToString(attesttest.DefaultPCRs()[8])
		pol := i.Policy
		pol.PCR8 = &p8
		r.Policy = &pol
		return r
	}(), "pcr_missing")
	add("stale_timestamp", func() attest.Request {
		r := full(g)
		pol := g.Policy
		pol.MaxAgeSeconds = 30 // the document is 60 s old
		r.Policy = &pol
		return r
	}(), "stale")
	add("future_timestamp", full(attesttest.BuildInference(good, enclave, fixedNow.Add(time.Hour), model, input, out, nil)), "timestamp_future")
	add("policy_type_unsupported", func() attest.Request {
		r := full(g)
		pol := g.Policy
		pol.Type = "tdx"
		r.Policy = &pol
		return r
	}(), "policy_type")
	add("policy_pcr_not_hex", func() attest.Request {
		r := full(g)
		pol := g.Policy
		pol.PCR1 = "zz"
		r.Policy = &pol
		return r
	}(), "policy_invalid")
	add("policy_pcr_all_zeros_debug_mode", func() attest.Request {
		r := full(g)
		pol := g.Policy
		pol.PCR2 = strings.Repeat("0", 96)
		r.Policy = &pol
		return r
	}(), "policy_invalid")
	add("policy_max_age_zero", func() attest.Request {
		r := full(g)
		pol := g.Policy
		pol.MaxAgeSeconds = 0
		r.Policy = &pol
		return r
	}(), "policy_invalid")

	// Receipt binding.
	add("wrong_user_data", func() attest.Request {
		i := inf(good, func(o *attesttest.DocOptions) { o.UserData = attesttest.OutputHashRaw([]byte("a different output")) })
		return full(i)
	}(), "user_data_mismatch")
	add("wrong_public_key", full(inf(good, func(o *attesttest.DocOptions) { o.PublicKey = attesttest.NewEnclave().Pub })), "public_key_mismatch")
	add("bad_enclave_signature", func() attest.Request {
		r := full(g)
		rc := g.Receipt
		rc.InputHash = "sha256:3333333333333333333333333333333333333333333333333333333333333333" // not what the enclave signed
		r.Receipt = &rc
		return r
	}(), "enclave_sig_invalid")
	add("receipt_names_other_document", func() attest.Request {
		r := full(g)
		rc := g.Receipt
		rc.Attestation.Digest = "sha256:" + hex.EncodeToString(make([]byte, 32))
		r.Receipt = &rc
		return r
	}(), "receipt_digest_mismatch")
	add("receipt_pcr_differs_from_document", func() attest.Request {
		r := full(g)
		rc := g.Receipt
		rc.Attestation.PCR2 = hex.EncodeToString(attesttest.PCR("other"))
		r.Receipt = &rc
		return r
	}(), "receipt_pcr_mismatch")
	add("receipt_wrong_type", func() attest.Request {
		r := full(g)
		rc := g.Receipt
		rc.Attestation.Type = "tdx"
		r.Receipt = &rc
		return r
	}(), "receipt_type")
	add("expect_nonce_mismatch", func() attest.Request {
		r := docOnly(g)
		n := hex.EncodeToString([]byte("other"))
		r.Expect = &attest.Expect{NonceHex: &n}
		return r
	}(), "nonce_mismatch")

	// Malformed documents.
	add("truncated_cbor", func() attest.Request {
		r := full(g)
		r.DocumentB64 = b64(g.Document[:len(g.Document)/2])
		return r
	}(), "cbor_malformed")
	add("trailing_bytes", func() attest.Request {
		r := full(g)
		r.DocumentB64 = b64(append(append([]byte{}, g.Document...), 0x00))
		return r
	}(), "cbor_malformed")
	add("not_base64", func() attest.Request { r := full(g); r.DocumentB64 = "!!!"; return r }(), "bad_request")
	add("not_an_array", func() attest.Request { r := full(g); r.DocumentB64 = b64([]byte{0x05}); return r }(), "cose_malformed")
	add("wrong_cbor_tag", func() attest.Request {
		b, _ := cbor.Marshal(cbor.Tag{Number: 19, Content: []any{[]byte{}, map[int]int{}, []byte{}, []byte{}}})
		r := full(g)
		r.DocumentB64 = b64(b)
		return r
	}(), "cose_malformed")
	add("wrong_cose_algorithm", full(inf(good, func(o *attesttest.DocOptions) { o.Alg = -7 })), "cose_alg")
	add("wrong_digest_field", full(inf(good, func(o *attesttest.DocOptions) { o.Digest = "SHA256" })), "doc_digest")
	add("pcr_wrong_length", full(inf(good, func(o *attesttest.DocOptions) {
		o.PCRs = attesttest.DefaultPCRs()
		o.PCRs[3] = make([]byte, 32)
	})), "doc_pcrs")
	add("too_many_pcrs", full(inf(good, func(o *attesttest.DocOptions) {
		o.PCRs = attesttest.DefaultPCRs()
		o.Mutate = func(m map[string]any) {
			p := map[uint64][]byte{}
			for i := uint64(0); i < 33; i++ {
				p[i] = attesttest.PCR("x")
			}
			m["pcrs"] = p
		}
	})), "doc_pcrs")
	add("user_data_too_large", full(inf(good, func(o *attesttest.DocOptions) { o.UserData = make([]byte, 1025) })), "doc_field_size")
	add("missing_cabundle", full(inf(good, func(o *attesttest.DocOptions) { o.Mutate = func(m map[string]any) { delete(m, "cabundle") } })), "doc_malformed")
	add("zero_timestamp", full(inf(good, func(o *attesttest.DocOptions) { o.Mutate = func(m map[string]any) { m["timestamp"] = uint64(0) } })), "doc_timestamp")
	return cases
}

func TestVectors(t *testing.T) {
	if os.Getenv("GLASSBOX_WRITE_VECTORS") == "1" {
		vf := vectorFile{
			Description:   "Synthetic AWS-Nitro-shaped attestation documents signed by a TEST root (never AWS). Generated by lib/attest; crates/attest must give the same verdict for every case.",
			TestRootPEM:   attesttest.TestRootPEM(),
			AWSRootSHA256: attest.AWSRootSHA256,
			Cases:         build(t),
		}
		raw, err := json.MarshalIndent(vf, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vectorsPath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(vectorsPath)
	if err != nil {
		t.Fatalf("%v (generate with GLASSBOX_WRITE_VECTORS=1)", err)
	}
	var vf vectorFile
	if err := json.Unmarshal(raw, &vf); err != nil {
		t.Fatal(err)
	}
	if len(vf.Cases) < 40 {
		t.Fatalf("only %d cases", len(vf.Cases))
	}
	for _, c := range vf.Cases {
		t.Run(c.Name, func(t *testing.T) {
			sum, err := attest.Verify(c.Request)
			if c.Expect.OK {
				if err != nil {
					t.Fatalf("want ok, got %v", err)
				}
				if !sum.ChainChecked || sum.PolicyChecked != (c.Request.Policy != nil) || sum.ReceiptChecked != (c.Request.Receipt != nil) {
					t.Fatalf("summary claims the wrong checks: %+v", sum)
				}
				return
			}
			e, ok := err.(*attest.Error)
			if !ok || e.Code != c.Expect.Error {
				t.Fatalf("want %s, got %v", c.Expect.Error, err)
			}
		})
	}
}

// TestRealDocuments verifies genuine Nitro documents against the real pinned AWS root, at the
// document's own time. The file is optional: it is only present if someone adds a document that
// came from a real enclave, with its provenance. See docs/attestation.md.
func TestRealDocuments(t *testing.T) {
	raw, err := os.ReadFile(realPath)
	if os.IsNotExist(err) {
		t.Skip("no real Nitro document vector present (lib/testdata/attest-real.json)")
	}
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Name        string `json:"name"`
			Source      string `json:"source"`
			DocumentB64 string `json:"document_b64"`
			Now         int64  `json:"now"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		sum, err := attest.Verify(attest.Request{DocumentB64: c.DocumentB64, Now: c.Now})
		if err != nil {
			t.Errorf("%s (%s): %v", c.Name, c.Source, err)
			continue
		}
		t.Logf("%s: real document verified against the pinned AWS root; module %s, PCR0 %s", c.Name, sum.ModuleID, sum.PCRs["0"])
	}
}
