package main

// Hardware attestation of model inference (AWS Nitro Enclaves). See docs/attestation.md.
//
//	PUT  /internal/attestations      store a COSE attestation document, verified, content-addressed
//	GET  /v1/attestations/{digest}   the stored document, public and immutable
//	POST /internal/receipts          verify an inference.receipt, then append it to the log
//
// A receipt with mode "aws-nitro" is appended only if the stored document chains to the pinned
// AWS root (or, with ATTEST_TEST_ROOT_PEM outside production, a test root), is fresh, names the
// PCRs the model's manifest allows, attests this output and this enclave key, and the enclave key
// signed the inference. Receipts with other modes (unattested) pass through unchanged.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/attest"
)

const (
	maxAttestationBytes = 64 << 10
	// A document is stored only while it is recent; the manifest's max_age_seconds is what a receipt
	// is judged by, this just keeps ancient documents out of the store.
	maxStoreAge = 24 * time.Hour
	// A receipt's ts must be this close to the time it is ingested, so it cannot be backdated.
	maxReceiptSkew = 10 * time.Minute
)

type attestState struct {
	roots attest.Roots
}

// initAttest picks the trust root: the pinned AWS Nitro root, unless ATTEST_TEST_ROOT_PEM is set,
// which is refused in production (and then the service does not start).
func (a *App) initAttest(getenv func(string) string) error {
	r, err := attest.RootsFromEnv(getenv)
	if err != nil {
		return err
	}
	a.attest.roots = r
	if r.Test {
		log.Printf("api: WARNING attestation trust root is a TEST root (%s set); real AWS Nitro documents are NOT accepted", attest.TestRootEnv)
	}
	return nil
}

func (a *App) attestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/attestations/{digest}", h(a.getAttestation))
	mux.HandleFunc("PUT /internal/attestations", a.internal(h(a.putAttestation)))
	mux.HandleFunc("POST /internal/receipts", a.internal(h(a.postReceipt)))
}

func (a *App) rootPEMPtr() *string {
	if a.attest.roots.PEM == "" {
		return nil
	}
	p := a.attest.roots.PEM
	return &p
}

func attestFail(err error) error {
	var ae *attest.Error
	if errors.As(err, &ae) {
		return httpErr{code: http.StatusUnprocessableEntity, msg: attest.Explain(ae.Code) + " (" + ae.Detail + ")", errCode: ae.Code}
	}
	return err
}

func (a *App) putAttestation(w http.ResponseWriter, r *http.Request) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAttestationBytes))
	if err != nil {
		return fail(http.StatusRequestEntityTooLarge, "an attestation document may be at most %d bytes", maxAttestationBytes)
	}
	if len(body) == 0 {
		return fail(http.StatusBadRequest, "send the COSE attestation document as the request body")
	}
	now := time.Now()
	sum, err := attest.Verify(attest.Request{DocumentB64: attestB64(body), RootPEM: a.rootPEMPtr(), Now: now.Unix()})
	if err != nil {
		return attestFail(err)
	}
	if age := now.Sub(time.UnixMilli(int64(sum.TimestampMS))); age > maxStoreAge {
		return httpErr{code: http.StatusUnprocessableEntity, errCode: "stale",
			msg: fmt.Sprintf("this attestation document is %s old; only documents from the last %s are stored", age.Round(time.Minute), maxStoreAge)}
	}
	digest := attest.DigestOf(body)
	tag, err := a.db.Exec(r.Context(), `INSERT INTO attestations
		(digest, doc, module_id, timestamp_ms, pcr0, pcr1, pcr2, pcr8, public_key, root_sha256, test_root)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (digest) DO NOTHING`,
		digest, body, sum.ModuleID, int64(sum.TimestampMS), sum.PCRs["0"], sum.PCRs["1"], sum.PCRs["2"], optional(sum.PCRs["8"]), sum.PublicKeyHex,
		sum.RootSHA256, a.attest.roots.Test)
	if err != nil {
		return err
	}
	status := http.StatusCreated
	if tag.RowsAffected() == 0 {
		status = http.StatusOK // the same document again: idempotent
	}
	lib.WriteJSON(w, status, map[string]any{"digest": digest, "ref": "/v1/attestations/" + digest, "module_id": sum.ModuleID,
		"timestamp_ms": sum.TimestampMS, "pcrs": sum.PCRs, "test_root": a.attest.roots.Test})
	return nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (a *App) getAttestation(w http.ResponseWriter, r *http.Request) error {
	digest := r.PathValue("digest")
	if !attestDigest.MatchString(digest) {
		return fail(http.StatusBadRequest, "an attestation digest looks like sha256:<64 hex characters>")
	}
	var doc []byte
	if err := a.db.QueryRow(r.Context(), `SELECT doc FROM attestations WHERE digest=$1`, digest).Scan(&doc); err != nil {
		return err // pgx.ErrNoRows becomes 404
	}
	// Content-addressed: these bytes can never change, so caches may keep them forever.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+digest+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(doc)))
	_, _ = w.Write(doc)
	return nil
}

// manifestPolicy returns the attestation_policy of the latest model.manifest on the log for the
// model digest, or an error saying why there is none.
func (a *App) manifestPolicy(r *http.Request, modelDigest string) (*attest.Policy, error) {
	if len(modelDigest) < 19 {
		return nil, fail(http.StatusUnprocessableEntity, "model_digest is not sha256:<64 hex>")
	}
	entries, err := a.ledger.Entries(r.Context(), 0, 500, "model_"+modelDigest[7:19], "model.manifest")
	if err != nil {
		return nil, fail(http.StatusBadGateway, "could not read the model manifest from the log: %v", err)
	}
	var pol any
	found := false
	for _, e := range entries {
		if e.Record.Body["model_digest"] == modelDigest {
			found, pol = true, e.Record.Body["attestation_policy"]
		}
	}
	if !found {
		return nil, httpErr{code: http.StatusUnprocessableEntity, errCode: "no_manifest",
			msg: "no model manifest for this model digest is on the log, so nobody has said which enclave image may serve it"}
	}
	if pol == nil {
		return nil, httpErr{code: http.StatusUnprocessableEntity, errCode: "no_policy",
			msg: "the published manifest for this model names no attestation policy, so a hardware-attested receipt cannot be accepted for it"}
	}
	var p attest.Policy
	if err := roundTrip(pol, &p); err != nil {
		return nil, httpErr{code: http.StatusUnprocessableEntity, errCode: "policy_invalid", msg: "the manifest's attestation_policy is malformed"}
	}
	return &p, nil
}

func (a *App) postReceipt(w http.ResponseWriter, r *http.Request) error {
	var rec lib.Record
	if !lib.ReadJSON(w, r, &rec) {
		return nil // ReadJSON has already answered 400
	}
	if rec.Type != "inference.receipt" {
		return fail(http.StatusBadRequest, "this endpoint takes inference.receipt records, not %q", rec.Type)
	}
	if err := rec.Validate(); err != nil {
		return fail(http.StatusBadRequest, "%v", err)
	}
	if err := rec.VerifySignature(); err != nil {
		return fail(http.StatusUnprocessableEntity, "the record's signature does not verify")
	}
	mode, _ := rec.Body["mode"].(string)
	if mode == "aws-nitro" {
		if err := a.checkNitroReceipt(r, rec); err != nil {
			return err
		}
	} else if rec.Body["attestation"] != nil || rec.Body["attestation_ref"] != nil {
		return fail(http.StatusUnprocessableEntity, "a receipt with mode %q must not carry an attestation", mode)
	}
	res, err := a.ledger.Append(r.Context(), rec)
	if err != nil {
		return fail(http.StatusBadGateway, "the log refused the record: %v", err)
	}
	lib.WriteJSON(w, http.StatusCreated, res)
	return nil
}

func (a *App) checkNitroReceipt(r *http.Request, rec lib.Record) error {
	var rc attest.Receipt
	if err := roundTrip(rec.Body, &rc); err != nil || rc.Attestation.Type == "" {
		return fail(http.StatusUnprocessableEntity, "an aws-nitro receipt needs an attestation object")
	}
	if ts, err := time.Parse(time.RFC3339, fmt.Sprint(rec.Body["ts"])); err != nil || time.Since(ts).Abs() > maxReceiptSkew {
		return fail(http.StatusUnprocessableEntity, "the receipt's ts is not within %s of now: a receipt is checked when it is made, not later", maxReceiptSkew)
	}
	ref, _ := rec.Body["attestation_ref"].(string)
	if ref != "/v1/attestations/"+rc.Attestation.Digest {
		return fail(http.StatusUnprocessableEntity, "attestation_ref must be /v1/attestations/<the attestation digest>")
	}
	pol, err := a.manifestPolicy(r, rc.ModelDigest)
	if err != nil {
		return err
	}
	var doc []byte
	if err := a.db.QueryRow(r.Context(), `SELECT doc FROM attestations WHERE digest=$1`, rc.Attestation.Digest).Scan(&doc); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpErr{code: http.StatusUnprocessableEntity, errCode: "no_document", msg: "the attestation document was not uploaded: PUT it to /internal/attestations first"}
		}
		return err
	}
	_, err = attest.Verify(attest.Request{DocumentB64: attestB64(doc), RootPEM: a.rootPEMPtr(), Now: time.Now().Unix(), Policy: pol, Receipt: &rc})
	return attestFail(err)
}

var attestDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func attestB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// roundTrip converts a decoded JSON value (a map from a record body) into a typed struct.
func roundTrip(in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
