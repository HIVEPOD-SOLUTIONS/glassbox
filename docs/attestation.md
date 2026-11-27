# Hardware attestation of model inference (AWS Nitro Enclaves)

Until now every inference receipt was `mode: "unattested"`: it names the model and code that were
*claimed*, and nothing proves which machine ran them. This document describes the `aws-nitro` mode,
which lets a receipt carry proof that a specific, published enclave image produced a specific output.

**Read "Status" first.** The verifiers, the API ingestion check and the browser check are
implemented and were exercised here on *synthetic* attestation documents. No real Nitro enclave, no
real Nitro Secure Module and no AWS account were available, so nothing on the real-hardware side has
run.

## The trust chain

```
AWS Nitro Enclaves root certificate (G1)   pinned in every verifier, SHA-256 641a0321...bb5b (published by AWS)
  -> cabundle (intermediates)              in the attestation document, ordered [root, intermediate 1..N]
    -> leaf certificate                    the hypervisor's signing certificate (short-lived, about three hours)
      -> attestation document              COSE_Sign1, ES384, a CBOR map:
           module_id, timestamp, digest = "SHA384", pcrs {0..31 -> 48 bytes},
           certificate, cabundle, public_key, user_data, nonce
        -> public_key                      the enclave's ephemeral ed25519 key (raw 32 bytes)
          -> enclave signature             over  "glassbox-nitro-receipt-v1 \n model_digest \n input_hash \n output_hash"
            -> inference.receipt           mode aws-nitro, on the log
```

and, side by side, the policy that says which image is acceptable:

```
model.manifest (on the log)  --attestation_policy-->  { type: aws-nitro, pcr0, pcr1, pcr2, [pcr8], max_age_seconds }
```

A verifier accepts a receipt only if *all* of these hold (the same checks in Rust, Go and Python):

1. The COSE document parses (strict CBOR, ES384, SHA384, 1 to 32 PCRs of 48 bytes, field sizes at
   AWS's limits).
2. The chain: the first CA certificate is byte-for-byte the pinned AWS root; every certificate is
   valid at the time of judgement; no unknown critical extension; every issuer is a CA with `keyCertSign`
   (and `pathLen` respected); the leaf is an end-entity certificate with `digitalSignature`; each
   signature is ECDSA P-384 / SHA-384 by the certificate above it. Revocation is not checked (AWS
   documents that CRL checking must be disabled for Nitro). Issuer and subject *names* are not
   compared; the signature binds the key.
3. The COSE signature verifies under the leaf's key.
4. The document is not dated in the future (5 minutes of skew).
5. If a policy is given: PCR0, PCR1, PCR2 (and PCR8) equal the policy's; the policy's PCRs are not all
   zero (a debug-mode enclave reports all zeros and proves nothing); the document is no older than
   `max_age_seconds` at the time of judgement.
6. If a receipt is given: `attestation.digest` is the SHA-256 of this document; the receipt's PCRs are the
   document's; `user_data` is the receipt's `output_hash` (raw 32 bytes); `public_key` is the receipt's
   `enclave_key`; the enclave's ed25519 signature over the binding message verifies.

The "time of judgement" (`now`) is the moment the receipt was made: the API judges at ingestion, and the
browser at the receipt's own timestamp. A real Nitro leaf certificate lives for hours, so judging an
old receipt "today" would fail for a reason unrelated to the receipt. The API compensates by refusing
receipts whose `ts` is more than 10 minutes from the time it ingests them, so `ts` cannot be backdated
past ingestion.

## What each party can and cannot fake

| Party | Can | Cannot |
| --- | --- | --- |
| **AWS / the Nitro hypervisor** | Sign a document for any image; everything rests on AWS being honest and the root key being safe. | Be audited by us: it is the trust anchor. |
| **The enclave image (its author)** | Do whatever the code does, including lie in its output. | Change its PCR0 without publishing a new manifest; the measurement is of the exact image. A malicious image is visible as a *different* PCR0, and only the manifest's publisher decides which is allowed. |
| **The parent instance (root on the host)** | Drop, delay, replay, read the request and response (it forwards the applicant's text, so confidentiality from the parent is NOT provided by this design). Start an enclave in debug mode. | Read or alter enclave memory (AWS's isolation claim). Forge an enclave signature (no key). Make a debug-mode enclave look measured (its PCRs are all zero, which policies reject). Re-attach an old document to a new output (`user_data` = this output's hash; the signature covers the input hash too). |
| **The API / log operator** | Accept or refuse receipts; serve or withhold blobs. | Make a receipt verify that does not: the browser re-verifies from the bytes the receipt's hash names. It can only withhold (the page then says it could not check). |
| **A model publisher** | Publish a policy naming any image, including a bad one. | Hide it: the policy is on the log, signed, and visible beside every receipt. |
| **A person with a copy of the verifier** | Check everything offline (`attestctl verify`). | Learn anything about the enclave's *behaviour*: attestation proves what image ran and that this key produced this output, not that the model's output is correct, fair or unmanipulated by its own prompt. |

## What is verified where

| Step | Rust (`crates/attest`) | Go (`lib/attest`) | Python (`provenance`) | Where used |
| --- | --- | --- | --- | --- |
| Document, chain, signature, policy, receipt | yes | yes | yes | |
| Browser (WASM build of the Rust crate) | yes | | | Models page, per receipt |
| API ingestion (`POST /internal/receipts`, `PUT /internal/attestations`) | | yes | | before a receipt reaches the log |
| Agent, before uploading | | | yes | `AwsNitroModel.complete` |
| Offline CLI | | yes (`attestctl verify`) | | operators, auditors |

Three independent implementations, written separately (a hand-written CBOR reader and `p384`/`x509-cert`
in Rust; `fxamacker/cbor` and the standard library in Go; a small CBOR reader and `cryptography` in
Python), run against the same vectors (below): `lib/testdata/attest-vectors.json`, generated by
`GLASSBOX_WRITE_VECTORS=1 go test ./attest` in `lib/` (50 cases: 8 valid, 42 each with one fault). Every case has one fault
and one expected error code; the three implementations, and the WASM build, agree on all of them.

## Size limit: why the document is not in the record

An attestation document is about 4 to 6 KB (the sample in AWS's documentation structure holds a
leaf, a bundle of several certificates and 16 or so PCRs). An AWS KMS Ed25519 key signs at most 4096
bytes (`docs/kms.md`), and every log record is signed. So a document cannot be embedded in a signed
record. Instead:

- The receipt carries only a small, fixed-size `attestation` object: the document's SHA-256
  (`digest`), the `enclave_key` (did:key), the enclave's signature, and PCR0, PCR1, PCR2 (and PCR8). About 650
  bytes; a full `aws-nitro` receipt record signs under 1.5 KB (test: `test_nitro_receipt_record_fits_kms`).
- `attestation_ref` is `/v1/attestations/<digest>`. The API stores the document by content address
  (`PUT /internal/attestations`, INTERNAL_TOKEN, at most 64 KB, verified before it is stored, idempotent) and
  serves it publicly and immutably (`GET /v1/attestations/{digest}`, `Cache-Control: public, immutable`).
- The blob store is *not trusted*. Because the receipt (signed, on the log) names the document's hash, a
  reader who fetches different bytes sees a hash mismatch. The worst the store can do is withhold.
- The manifest's `attestation_policy` adds about 490 bytes to the largest legal manifest, which still
  signs in 3995 bytes (limit 4096; test: `test_largest_manifest_record_with_policy_fits_kms`).

## Receipts and manifests

- Receipt (`specs/inference-receipt.schema.json`): `mode: "aws-nitro"`, `attestation` as above, `attestation_ref`,
  the usual fields. `unattested` receipts are unchanged and are still marked `unattested`.
- Manifest (`specs/model-manifest.schema.json`): optional `attestation_policy`
  `{type: "aws-nitro", pcr0, pcr1, pcr2, [pcr8], max_age_seconds}`, signed with the manifest and copied
  into the `model.manifest` log record so a verifier reads it from the log.
- Which manifest applies to a receipt: the **latest `model.manifest` for the model digest published before
  the receipt**. The API uses the latest on the log at ingestion; the browser uses the latest *before the
  receipt's log index*, so a later, different manifest cannot rewrite the past.

## Ingestion in the API

`POST /internal/receipts` takes a signed `inference.receipt` record. It verifies the record's signature, and
for `aws-nitro` it also requires: a manifest with an `attestation_policy` for the model digest; the document
already uploaded; a `ts` within 10 minutes of now; and the full verification above at the current time.
It refuses with a plain-language message and a machine code (`pcr_mismatch`, `stale`, `no_policy`, ...) otherwise.
Then it appends the record to the log. An `unattested` receipt passes through, but may not carry an
attestation. **The log service itself was not changed**: an agent holding the log token could still append
an `aws-nitro` receipt directly, bypassing the API's check. That is why the browser verifies every receipt
itself, and the end-to-end test puts exactly such a receipt (from the wrong image) on the log and checks that the Models
page shows it failed. Making the log refuse `aws-nitro` receipts that did not come through the API is the
next hardening step (it needs a change in `services/log`).

## Key and PCR rotation

- **Enclave key**: ephemeral. Generated inside the enclave at start; a new enclave is a new key; nothing is
  rotated or backed up. Each receipt is self-contained, so old receipts need no key lookup.
- **Image (PCR0/1/2)**: a new image has new PCRs. Publish a new `model.manifest` with the new policy, *then*
  route traffic to it. Receipts made before keep verifying against the manifest that was latest before them.
  There is one allowed image per manifest at a time; a rolling deployment with two images live at once is
  not supported (publish the new manifest only once the old image is drained, or accept a brief window where
  old-image receipts fail against the newer policy).
- **PCR8**: pin it only if you want to rebuild under one signing certificate without changing the manifest;
  it trusts that signing key.
- **AWS root**: valid until 2049-10-28. A new AWS root would need a verifier release; the pinned fingerprint is in
  `lib/attest/attest.go`, `crates/attest/src/verify.rs` and `provenance/glassbox_provenance/nitro.py`, and tests
  assert it equals the value AWS publishes.

## Replay and freshness

- An old document cannot be attached to a new output: `user_data` is the output's hash, and the enclave's signature
  also covers the input hash and model digest.
- An old *receipt* (output and all) can be replayed to the API: it is refused because its `ts` must be within 10
  minutes of ingestion, and the log records each receipt once at its own position anyway.
- `max_age_seconds` bounds how stale the document may be relative to the receipt. The agent also sends a random
  nonce with each request and refuses an answer whose document does not carry it, which proves freshness to
  that caller (the nonce is not in the receipt, so a browser cannot check it).
- Certificates are checked at the receipt's time, not today's, so receipts stay verifiable after the leaf expires.

## Threat model

- **Compromised parent instance.** Cannot forge or re-pair outputs (above). Can read the applicant text it relays,
  withhold or delay service, and run an enclave in debug mode (rejected: zero PCRs). The ingestion check and the browser
  catch image substitution. Mitigation for confidentiality is outside this design (TLS terminated inside the enclave,
  not implemented).
- **Malicious enclave image.** It would have different PCRs. It can only be accepted if the manifest publisher
  signs a policy naming it. Reproducible builds would let others rebuild and compare PCR0; this is *untested* here.
- **Old attestation reused.** Covered above. A stolen *old leaf key* cannot be used: those keys are the hypervisor's
  and not extractable by us; if AWS were compromised, nothing here helps.
- **Malicious or wrong-policy manifest.** Visible on the log; the policy and who signed it are shown beside the receipts.
- **Test root in production.** `ATTEST_TEST_ROOT_PEM` is the only way to trust anything but AWS. The API refuses to start
  with it when `GLASSBOX_ENV` is `production`/`prod` or keys come from AWS KMS; the web page ignores it and says so; the agent
  client and `attestctl` refuse it too. Tests assert that the default trusts only the AWS root and that a synthetic chain is
  rejected without the switch.

## Who may log an attested receipt

The log never sees the attestation document, so it cannot check one. A receipt with mode `aws-nitro` is therefore
appended only when the request carries `X-Attested-By` equal to `LOG_ATTESTED_TOKEN`, a credential held by the API (which
verifies the document first) and the log, and by nothing else. Anyone holding only the shared append token can still
log unattested receipts but not claim hardware attestation. With the variable unset the log refuses `aws-nitro` receipts
outright. In Kubernetes it lives in its own Secret, `glassbox-attest`, mounted only into the api and log pods. This protects
the log against a stolen append token; the browser still re-verifies every attestation independently.

## Configuration

| Variable | Where | Meaning |
| --- | --- | --- |
| `ATTEST_TEST_ROOT_PEM` | API, web server, agents, `attestctl` | PEM of a TEST root that REPLACES the AWS root. Default unset. Refused when `GLASSBOX_ENV` is production/prod or `GLASSBOX_KEY_PROVIDER=aws-kms`. Tests and local development only. |
| `LOG_ATTESTED_TOKEN` | API and log only | Credential the log requires (header `X-Attested-By`) before it appends an `aws-nitro` receipt. Same value in both; unset on the log means such receipts are refused. |
| `GLASSBOX_ENV` | API, web, agents | `production` or `prod` marks production for the refusal above. |
| `MODEL_BACKEND=aws-nitro` | agents | use the enclave: also `ENCLAVE_URL` (default `http://127.0.0.1:8088`), `MODEL_NAME`, `MODEL_DIGEST`, `API_URL`, `INTERNAL_TOKEN`. |
| `ENCLAVE_CID`, `ENCLAVE_PORT`, `PROXY_HOST`, `PROXY_PORT` | proxy on the parent | vsock peer and local listen address. |

## Status: what ran, and what did not

**Ran here, on synthetic documents (a test root, never AWS):**

- Rust verifier, Go verifier and Python verifier against the same 50 vectors, and the WASM build in a browser
  (vitest and Playwright). The pinned AWS root's fingerprint was checked against AWS's published value in all three languages.
- API ingestion with Postgres: upload, content addressing, idempotence, the public GET, acceptance of a good receipt,
  and refusal of wrong image, stale, no manifest, no policy, document not uploaded, swapped output, foreign key,
  backdated `ts`, bad reference, tampered record; unattested receipts still accepted; the test root is refused in production.
- The Models page, end to end through the real services: a verified receipt (described as *test root, not AWS*), a
  wrong-image receipt shown as failed with the reason, an unattested receipt, a document altered in transit, a document that cannot be fetched.
- The enclave service, framing, proxy and NSM wire format against a fake NSM; the agent client against a fake enclave.
- `terraform fmt` and `terraform validate` on `infra/terraform/enclave`.

**A real Nitro document: none was validated.** I searched public test data. Candidates exist: the Sui/fastcrypto
test file `fastcrypto/src/tests/nitro_attestation_tests.rs` embeds `FIXED_VALID_ATTESTATION` (a debug-mode enclave's
document, timestamp about 1731627987000 ms (14 November 2024), as one line of about 9,000 hex characters), and `evervault/attestation-doc-validation`
and `libsignal` ship documents too. The only fetch tool available returns summaries rather than bytes, so a
~4.5 KB document could not be copied faithfully (a partial attempt was abandoned after the output was visibly unreliable on long hex runs; a
single wrong byte would be indistinguishable from a verifier bug). **The strongest test is therefore still missing.** To add one:
put `{"cases":[{"name","source","document_b64","now"}]}` (document from a real enclave, `now` = the document's own timestamp in seconds)
in `lib/testdata/attest-real.json`; `go test ./attest` (`TestRealDocuments`) and `cargo test -p glassbox-attest`
(`real_documents_verify_against_the_aws_root`) pick it up and verify it against the *real pinned AWS root*; both skip
when the file is absent. Until that passes, "the verifier accepts what real AWS produces" is unconfirmed (for example
that real certificates have no critical extension this verifier rejects, or encodings it reads differently).

**Never ran, only a real Nitro instance and real AWS can confirm:**

- `/dev/nsm`: the ioctl framing (`_IOWR(0x0A, 0, struct nsm_message)`, request and response CBOR, 4096 / 12288 byte buffers) is implemented from AWS's open-source NSM driver and API, untested on a device.
- `AF_VSOCK` between the proxy and the enclave, `nitro-cli build-enclave` and `run-enclave` with this Dockerfile, the image's actual PCRs, and whether the build is reproducible.
- That real attestation documents from a real enclave pass these verifiers; that a real leaf certificate lifetime, extensions and chain length fit the rules above.
- The latency and cost of one NSM attestation per request.
- Terraform `plan`/`apply`; that AWS accepts the KMS key policy and releases Decrypt only to the measured enclave.
- Everything about a real enclave's isolation: that is AWS's claim, not something this repository demonstrates.
