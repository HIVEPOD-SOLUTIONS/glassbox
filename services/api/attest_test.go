package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/attest"
	"glassbox/lib/attest/attesttest"
)

const (
	attModel = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	attInput = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// attestEnv is the API with a TEST attestation root enabled (ATTEST_TEST_ROOT_PEM), a fake log that
// accepts the publisher and inference keys, and helpers that act like the enclave and the agent.
type attestEnv struct {
	*env
	pki *attesttest.PKI
	enc *attesttest.Enclave
}

func newAttestEnv(t *testing.T, withTestRoot bool) *attestEnv {
	t.Helper()
	if withTestRoot {
		t.Setenv(attest.TestRootEnv, attesttest.TestRootPEM())
	}
	e := setup(t)
	for _, r := range []string{lib.RolePublisher, lib.RoleInference} {
		e.log.signers[lib.DevSigner(r).DID] = true
	}
	return &attestEnv{env: e, pki: attesttest.NewPKI(attesttest.PKIOptions{}), enc: attesttest.NewEnclave()}
}

func (e *attestEnv) manifest(policy *attest.Policy) {
	body := map[string]any{"model": "m", "model_digest": attModel, "source": "s", "license": "l", "parent": nil, "manifest_hash": "sha256:" + strings.Repeat("0", 64), "changes": 0}
	if policy != nil {
		var m map[string]any
		raw, _ := json.Marshal(policy)
		_ = json.Unmarshal(raw, &m)
		body["attestation_policy"] = m
	}
	rec := lib.NewRecord("model.manifest", e.app.charityDID, "model_"+attModel[7:19], body)
	if err := rec.Sign(lib.DevSigner(lib.RolePublisher)); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.app.ledger.Append(context.Background(), rec); err != nil {
		e.t.Fatal(err)
	}
}

func (e *attestEnv) raw(method, path string, body []byte, auth bool) (int, []byte, http.Header) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(body))
	if auth {
		req.Header.Set("Authorization", "Bearer int")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// receipt builds a signed inference.receipt record for the inference, mode aws-nitro.
func (e *attestEnv) receipt(inf attesttest.Inference, ts time.Time, mutate func(map[string]any)) lib.Record {
	r := inf.Receipt
	var att map[string]any
	raw, _ := json.Marshal(r.Attestation)
	_ = json.Unmarshal(raw, &att)
	body := map[string]any{"model_digest": r.ModelDigest, "code_digest": "sha256:" + strings.Repeat("c", 64), "prompt_template_version": "v1",
		"input_hash": r.InputHash, "output_hash": r.OutputHash, "attestation": att, "attestation_ref": "/v1/attestations/" + r.Attestation.Digest,
		"mode": "aws-nitro", "ts": ts.UTC().Format(time.RFC3339)}
	if mutate != nil {
		mutate(body)
	}
	rec := lib.NewRecord("inference.receipt", e.app.charityDID, "case_1", body)
	if err := rec.Sign(lib.DevSigner(lib.RoleInference)); err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func (e *attestEnv) post(rec lib.Record) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(rec)
	code, out, _ := e.raw("POST", "/internal/receipts", b, true)
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	return code, m
}

func (e *attestEnv) inference(ago time.Duration, mutate func(*attesttest.DocOptions)) attesttest.Inference {
	return attesttest.BuildInference(e.pki, e.enc, time.Now().Add(-ago), attModel, attInput, []byte("extracted facts"), mutate)
}

func (e *attestEnv) upload(inf attesttest.Inference) int {
	code, _, _ := e.raw("PUT", "/internal/attestations", inf.Document, true)
	return code
}

func TestAttestedReceiptAcceptedAndStored(t *testing.T) {
	e := newAttestEnv(t, true)
	inf := e.inference(5*time.Second, nil)
	e.manifest(&inf.Policy)

	if code := e.upload(inf); code != 201 {
		t.Fatalf("first upload = %d", code)
	}
	if code := e.upload(inf); code != 200 { // idempotent
		t.Fatalf("second upload = %d", code)
	}
	code, doc, hdr := e.raw("GET", "/v1/attestations/"+inf.Receipt.Attestation.Digest, nil, false) // public
	if code != 200 || !bytes.Equal(doc, inf.Document) || !strings.Contains(hdr.Get("Cache-Control"), "immutable") {
		t.Fatalf("GET = %d, cache %q", code, hdr.Get("Cache-Control"))
	}
	if code, _ := e.post(e.receipt(inf, time.Now(), nil)); code != 201 {
		t.Fatalf("receipt = %d", code)
	}
	if got := e.log.types("case_1"); len(got) != 1 || got[0] != "inference.receipt" {
		t.Fatalf("log has %v", got)
	}
}

func TestAttestedReceiptRefusals(t *testing.T) {
	e := newAttestEnv(t, true)
	good := e.inference(5*time.Second, nil)
	now := time.Now()

	// No manifest at all.
	e.upload(good)
	if code, out := e.post(e.receipt(good, now, nil)); code != 422 || out["code"] != "no_manifest" {
		t.Fatalf("no manifest: %d %v", code, out)
	}
	// A manifest with no attestation policy.
	e.manifest(nil)
	if code, out := e.post(e.receipt(good, now, nil)); code != 422 || out["code"] != "no_policy" {
		t.Fatalf("no policy: %d %v", code, out)
	}
	// Now a manifest that names a different enclave image: the receipt must be refused.
	other := good.Policy
	other.PCR0 = hex.EncodeToString(attesttest.PCR("a different image"))
	e.manifest(&other)
	if code, out := e.post(e.receipt(good, now, nil)); code != 422 || out["code"] != "pcr_mismatch" || !strings.Contains(out["error"].(string), "measurement") {
		t.Fatalf("wrong image: %d %v", code, out)
	}
	// The right image again (latest manifest wins).
	e.manifest(&good.Policy)
	if code, out := e.post(e.receipt(good, now, nil)); code != 201 {
		t.Fatalf("right image: %d %v", code, out)
	}

	// An old document, newer manifest: refused as stale at ingestion.
	old := e.inference(10*time.Minute, nil)
	tight := old.Policy
	tight.MaxAgeSeconds = 60
	e.manifest(&tight)
	e.upload(old)
	if code, out := e.post(e.receipt(old, now, nil)); code != 422 || out["code"] != "stale" {
		t.Fatalf("stale: %d %v", code, out)
	}
	e.manifest(&good.Policy)

	// The receipt names a document that was never uploaded.
	missing := e.inference(5*time.Second, nil)
	if code, out := e.post(e.receipt(missing, now, nil)); code != 422 || out["code"] != "no_document" {
		t.Fatalf("not uploaded: %d %v", code, out)
	}
	// Output swapped after attestation: the attested user_data no longer matches.
	swap := e.receipt(good, now, func(b map[string]any) { b["output_hash"] = "sha256:" + strings.Repeat("e", 64) })
	if code, out := e.post(swap); code != 422 || out["code"] != "user_data_mismatch" {
		t.Fatalf("swapped output: %d %v", code, out)
	}
	// Another enclave key: the attested public key is not the one in the receipt.
	foreign := e.inference(5*time.Second, func(o *attesttest.DocOptions) { o.PublicKey = attesttest.NewEnclave().Pub })
	e.upload(foreign)
	if code, out := e.post(e.receipt(foreign, now, nil)); code != 422 || out["code"] != "public_key_mismatch" {
		t.Fatalf("foreign key: %d %v", code, out)
	}
	// Backdated receipt.
	if code, out := e.post(e.receipt(good, now.Add(-time.Hour), nil)); code != 422 || !strings.Contains(out["error"].(string), "ts") {
		t.Fatalf("backdated: %d %v", code, out)
	}
	// attestation_ref pointing elsewhere.
	if code, _ := e.post(e.receipt(good, now, func(b map[string]any) { b["attestation_ref"] = "/v1/attestations/sha256:" + strings.Repeat("0", 64) })); code != 422 {
		t.Fatalf("bad ref accepted: %d", code)
	}
	// A record whose signature was tampered with.
	bad := e.receipt(good, now, nil)
	bad.Body["prompt_template_version"] = "v2"
	if code, _ := e.post(bad); code != 422 {
		t.Fatalf("tampered record accepted: %d", code)
	}
	// Nothing refused reached the log: only the one good receipt above.
	if got := e.log.types("case_1"); len(got) != 1 {
		t.Fatalf("log has %d receipts, want 1: %v", len(got), got)
	}
}

func TestUnattestedReceiptsStillWork(t *testing.T) {
	e := newAttestEnv(t, false)
	body := map[string]any{"model_digest": attModel, "code_digest": "sha256:" + strings.Repeat("c", 64), "prompt_template_version": "v1",
		"input_hash": attInput, "output_hash": attInput, "attestation": nil, "mode": "unattested", "ts": time.Now().UTC().Format(time.RFC3339)}
	rec := lib.NewRecord("inference.receipt", e.app.charityDID, "case_u", body)
	_ = rec.Sign(lib.DevSigner(lib.RoleInference))
	if code, out := e.post(rec); code != 201 {
		t.Fatalf("unattested receipt: %d %v", code, out)
	}
	// ... but an unattested receipt may not smuggle an attestation in.
	body["attestation"] = map[string]any{"type": "aws-nitro"}
	rec = lib.NewRecord("inference.receipt", e.app.charityDID, "case_u2", body)
	_ = rec.Sign(lib.DevSigner(lib.RoleInference))
	if code, _ := e.post(rec); code != 422 {
		t.Fatalf("unattested receipt with an attestation accepted: %d", code)
	}
}

func TestAttestationUploadChecks(t *testing.T) {
	e := newAttestEnv(t, true)
	if code, _, _ := e.raw("PUT", "/internal/attestations", []byte("x"), false); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, out, _ := e.raw("PUT", "/internal/attestations", []byte("not cbor"), true); code != 422 || !strings.Contains(string(out), "cbor_malformed") {
		t.Fatalf("garbage: %d %s", code, out)
	}
	if code, _, _ := e.raw("PUT", "/internal/attestations", make([]byte, 64<<10+1), true); code != 413 {
		t.Fatalf("oversize: %d", code)
	}
	// A document from a chain that is not the configured root's.
	foreign := attesttest.NewPKI(attesttest.PKIOptions{FreshRoot: true})
	inf := attesttest.BuildInference(foreign, e.enc, time.Now(), attModel, attInput, []byte("o"), nil)
	if code, out, _ := e.raw("PUT", "/internal/attestations", inf.Document, true); code != 422 || !strings.Contains(string(out), "chain_root_mismatch") {
		t.Fatalf("foreign root: %d %s", code, out)
	}
	// A document from too long ago is not stored.
	oldDoc := e.inference(48*time.Hour, nil)
	if code, out, _ := e.raw("PUT", "/internal/attestations", oldDoc.Document, true); code != 422 || !strings.Contains(string(out), "stale") {
		t.Fatalf("old document: %d %s", code, out)
	}
	for path, want := range map[string]int{"/v1/attestations/nope": 400, "/v1/attestations/sha256:" + strings.Repeat("0", 64): 404} {
		if code, _, _ := e.raw("GET", path, nil, false); code != want {
			t.Fatalf("GET %s = %d, want %d", path, code, want)
		}
	}
}

// With no ATTEST_TEST_ROOT_PEM the API trusts only the pinned AWS root, so a synthetic chain is refused.
func TestDefaultTrustsOnlyTheAWSRoot(t *testing.T) {
	e := newAttestEnv(t, false)
	if e.app.attest.roots.Test || e.app.attest.roots.SHA256() != attest.AWSRootSHA256 {
		t.Fatal("default API does not use the pinned AWS root")
	}
	inf := e.inference(time.Second, nil)
	if code, out, _ := e.raw("PUT", "/internal/attestations", inf.Document, true); code != 422 || !strings.Contains(string(out), "chain_root_mismatch") {
		t.Fatalf("test chain accepted without the test switch: %d %s", code, out)
	}
}

func TestTestRootRefusedInProduction(t *testing.T) {
	var a App
	env := map[string]string{attest.TestRootEnv: attesttest.TestRootPEM(), "GLASSBOX_ENV": "production"}
	if err := a.initAttest(func(k string) string { return env[k] }); err == nil {
		t.Fatal("the API started with a test attestation root in production")
	}
	delete(env, "GLASSBOX_ENV")
	if err := a.initAttest(func(k string) string { return env[k] }); err != nil || !a.attest.roots.Test {
		t.Fatalf("test root outside production: %v", err)
	}
	if err := a.initAttest(func(string) string { return "" }); err != nil || a.attest.roots.Test {
		t.Fatalf("default: %v", err)
	}
}
