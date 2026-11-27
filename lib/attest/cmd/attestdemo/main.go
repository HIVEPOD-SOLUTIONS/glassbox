// Command attestdemo publishes a deterministic demo for the Models page and the Playwright suite:
// three models whose receipts the browser must judge differently. EVERYTHING IT ATTESTS IS
// SYNTHETIC: the "enclave" is this program and the chain is the committed TEST root. The API must
// have been started with ATTEST_TEST_ROOT_PEM (scripts/e2e.sh does), which it refuses in production.
//
//	e2e-attested-model    manifest with an attestation_policy; a receipt the API accepted
//	e2e-wrong-image-model manifest with a policy; a receipt from ANOTHER enclave image, which the API
//	                      refuses (checked here) and which is therefore put on the log directly, as a
//	                      compromised ingestion path could, to show the browser catches it anyway
//	e2e-unattested-model  manifest without a policy; an unattested receipt
//
// Needs GLASSBOX_DEV_KEYS=1 (it signs with the dev publisher and inference keys), LOG_URL, API_URL,
// INTERNAL_TOKEN (default dev-internal-token).
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/attest"
	"glassbox/lib/attest/attesttest"
)

func main() {
	if os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		die("attestdemo signs with the insecure dev keys: set GLASSBOX_DEV_KEYS=1 (it is a development tool)")
	}
	if r, err := attest.RootsFromEnv(os.Getenv); err != nil || !r.Test {
		die("set ATTEST_TEST_ROOT_PEM to the test root (lib/attest/attesttest/testroot.crt) for this process too, and outside production")
	}
	api := lib.EnvOr("API_URL", "http://localhost:8080")
	token := lib.EnvOr("INTERNAL_TOKEN", "dev-internal-token")
	ledger := lib.NewLogClient(lib.EnvOr("LOG_URL", "http://localhost:8081"), token)
	charity := lib.DevSigner(lib.RoleCharity).DID
	ctx := context.Background()

	pki := attesttest.NewPKI(attesttest.PKIOptions{})
	digest := func(s string) string { h := sha256.Sum256([]byte(s)); return "sha256:" + hex.EncodeToString(h[:]) }
	pcrsFor := func(image string) map[uint8][]byte {
		p := attesttest.DefaultPCRs()
		p[0], p[1], p[2] = attesttest.PCR(image+"/0"), attesttest.PCR(image+"/1"), attesttest.PCR(image+"/2")
		return p
	}
	policyFor := func(image string) map[string]any {
		p := pcrsFor(image)
		return map[string]any{"type": "aws-nitro", "pcr0": hex.EncodeToString(p[0]), "pcr1": hex.EncodeToString(p[1]), "pcr2": hex.EncodeToString(p[2]), "max_age_seconds": 3600}
	}
	manifest := func(name string, policy map[string]any) string {
		d := digest(name)
		body := map[string]any{"model": name, "model_digest": d, "source": "glassbox/e2e@synthetic", "license": "Apache-2.0", "parent": nil,
			"manifest_hash": digest("manifest/" + name), "changes": 0}
		if policy != nil {
			body["attestation_policy"] = policy
		}
		rec := lib.NewRecord("model.manifest", charity, "model_"+d[7:19], body)
		must(rec.Sign(lib.DevSigner(lib.RolePublisher)))
		_, err := ledger.Append(ctx, rec)
		must(err)
		return d
	}
	receiptBody := func(model string, inf attesttest.Inference, att bool) map[string]any {
		r := inf.Receipt
		b := map[string]any{"model_digest": model, "code_digest": digest("e2e-code"), "prompt_template_version": "e2e-v1", "input_hash": r.InputHash,
			"output_hash": r.OutputHash, "attestation": nil, "mode": "unattested", "ts": time.Now().UTC().Format(time.RFC3339)}
		if att {
			var a map[string]any
			raw, _ := json.Marshal(r.Attestation)
			must(json.Unmarshal(raw, &a))
			b["attestation"], b["attestation_ref"], b["mode"] = a, "/v1/attestations/"+r.Attestation.Digest, "aws-nitro"
		}
		return b
	}
	sign := func(subject string, body map[string]any) lib.Record {
		rec := lib.NewRecord("inference.receipt", charity, subject, body)
		must(rec.Sign(lib.DevSigner(lib.RoleInference)))
		return rec
	}
	call := func(method, path string, payload []byte, ctype string) (int, string) {
		req, _ := http.NewRequest(method, api+path, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", ctype)
		resp, err := http.DefaultClient.Do(req)
		must(err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	enclave := attesttest.NewEnclave()
	output := []byte(`{"arrears_months":2}`)
	input := digest("e2e-input")

	// 1. The good one: the right image, accepted by the API.
	a := manifest("e2e-attested-model", policyFor("image-v1"))
	infA := attesttest.BuildInference(pki, enclave, time.Now(), a, input, output, func(o *attesttest.DocOptions) { o.PCRs = pcrsFor("image-v1") })
	if c, b := call("PUT", "/internal/attestations", infA.Document, "application/octet-stream"); c/100 != 2 {
		die("attestation upload refused: %d %s", c, b)
	}
	recA, _ := json.Marshal(sign("case_e2e_attested", receiptBody(a, infA, true)))
	if c, b := call("POST", "/internal/receipts", recA, "application/json"); c != 201 {
		die("the API refused the good receipt: %d %s", c, b)
	}

	// 2. The wrong image: the API must refuse it; it then goes onto the log directly.
	w := manifest("e2e-wrong-image-model", policyFor("image-v1"))
	infW := attesttest.BuildInference(pki, enclave, time.Now(), w, input, output, func(o *attesttest.DocOptions) { o.PCRs = pcrsFor("image-EVIL") })
	if c, b := call("PUT", "/internal/attestations", infW.Document, "application/octet-stream"); c/100 != 2 {
		die("attestation upload refused: %d %s", c, b)
	}
	recW := sign("case_e2e_wrong_image", receiptBody(w, infW, true))
	raw, _ := json.Marshal(recW)
	if c, b := call("POST", "/internal/receipts", raw, "application/json"); c != 422 {
		die("the API accepted a receipt from the wrong enclave image: %d %s", c, b)
	} else {
		fmt.Println("API refused the wrong-image receipt, as it must:", b)
	}
	// The log itself refuses an aws-nitro receipt from a caller without the API's vouching credential.
	if _, err := ledger.Append(ctx, recW); err == nil || !strings.Contains(err.Error(), "403") {
		die("the log accepted an aws-nitro receipt without the API's credential: %v", err)
	}
	fmt.Println("log refused the same receipt without the API's credential, as it must")
	// The browser must not rely on that: to show it re-verifies, the demo plays a log whose vouching
	// credential was compromised, and puts the bad receipt on the log anyway.
	ledger.AttestedBy = os.Getenv("LOG_ATTESTED_TOKEN")
	_, err := ledger.Append(ctx, recW)
	must(err)

	// 3. Unattested.
	u := manifest("e2e-unattested-model", nil)
	infU := attesttest.BuildInference(pki, enclave, time.Now(), u, input, output, nil)
	_, err = ledger.Append(ctx, sign("case_e2e_unattested", receiptBody(u, infU, false)))
	must(err)
	fmt.Println("attestdemo: published 3 manifests and 3 receipts (attested, wrong image, unattested)")
}

func must(err error) {
	if err != nil {
		die("%v", err)
	}
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "attestdemo: "+format+"\n", args...)
	os.Exit(1)
}
