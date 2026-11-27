# Glassbox enclave: hardware-attested model inference on AWS Nitro Enclaves

**Status: written and unit-tested against a FAKE Nitro Secure Module. It has never run inside a real
enclave, and nothing in this directory has touched AWS.** What only a real Nitro instance can confirm
is listed in `docs/attestation.md` ("Status"). Read that before trusting any claim here.

## What it is

| Piece | File | Runs |
| --- | --- | --- |
| Enclave service | `glassbox_enclave/server.py`, `app.py`, `models.py` | inside the enclave |
| NSM client (`/dev/nsm`) | `glassbox_enclave/nsm.py` | inside the enclave |
| vsock-to-HTTP proxy | `glassbox_enclave/proxy.py` | on the parent instance |
| Image recipe | `Dockerfile`, `config.example.json` | build host |
| Agents' client | `agents/glassbox_agents/model.py` (`AwsNitroModel`, `MODEL_BACKEND=aws-nitro`) | wherever the agents run |

Why Python: the inference stack (llama.cpp bindings, the extraction prompts) and the receipt code
(`glassbox_provenance`) are Python already, so the enclave reuses one canonical JCS, one `did:key`
encoder, one digest routine, and the unit tests run here against `FakeNSM`. The price is a larger
measured image than a static Go binary would be. If the image size or attack surface matters more
than reuse, a Go enclave (for example on `github.com/hf/nsm` and `github.com/mdlayher/vsock`) is the
natural rewrite; the wire format (`handle_frame`) and the receipt format would not change.

## Per request, one attestation (and why)

Each response carries its own attestation document, with `user_data` = SHA-256 of the output and
`public_key` = the enclave's ed25519 key, plus an ed25519 signature by that key over
`glassbox-nitro-receipt-v1 \n model_digest \n input_hash \n output_hash`. One document per request,
not per batch, because it makes every receipt stand alone and stops a compromised parent from
re-attaching an old document to a new output. The cost is one NSM call (a hypervisor-signed document)
per request, which is **unmeasured here**, and 4 to 6 KB of stored document per receipt. That is fine
for an extraction service handling a few requests per case; for high volume, attest a Merkle root of
a batch instead (not implemented).

## Build, measure, publish, run

All of these are the documented AWS commands; none was executed for this repository.

1. **Weights and digest.** Put the weights in `models/<name>/` and compute their digest:
   `glassbox-provenance digest models/<name>` (prints `sha256:...`). Copy it into
   `config.example.json` as `model_digest`. At start-up the enclave hashes `/model` again and refuses
   to run if the digest differs.
2. **Build the Docker image** (from the repository root): `docker build -f enclave/Dockerfile -t glassbox-enclave:latest .`
3. **Build the enclave image file and read the measurements**
   (<https://docs.aws.amazon.com/enclaves/latest/user/cmd-nitro-build-enclave.html>):

   ```
   nitro-cli build-enclave --docker-uri glassbox-enclave:latest --output-file glassbox-enclave.eif | tee build.out
   ```

   It prints `Measurements` with `PCR0`, `PCR1`, `PCR2` (SHA-384, 96 hex characters each; `PCR8` too if
   you pass `--private-key` and `--signing-certificate`).
4. **Publish the measurements in the model manifest** (this is what lets any verifier know which image
   may serve the model):

   ```
   glassbox-provenance manifest models/<name> --model <name> --source <publisher/repo@rev> --license <spdx> \
       --enclave-measurements build.out --max-age-seconds 900 -o manifest.json
   glassbox-provenance sign manifest.json -o manifest.signed.json
   glassbox-provenance publish manifest.signed.json
   ```

   `--enclave-measurements` reads the JSON that `nitro-cli` printed (it skips the leading status line)
   and refuses all-zero PCRs: **an enclave started with `--debug-mode` reports all-zero PCRs and its
   attestation documents prove nothing** (AWS), so never publish measurements from one.
5. **Run the enclave on the parent instance** (`infra/terraform/enclave` makes an enclave-enabled
   parent; install `aws-nitro-enclaves-cli` and reserve CPU and memory in
   `/etc/nitro_enclaves/allocator.yaml` first):

   ```
   nitro-cli run-enclave --cpu-count 2 --memory 4096 --enclave-cid 16 --eif-path glassbox-enclave.eif
   ```

   **No `--debug-mode`.** Check with `nitro-cli describe-enclaves` (`State: RUNNING`, no `DEBUG_MODE` flag).
6. **Start the proxy on the parent:** `ENCLAVE_CID=16 python -m glassbox_enclave.proxy` (listens on
   `127.0.0.1:8088`; `ENCLAVE_PORT`, `PROXY_HOST`, `PROXY_PORT` override).
7. **Point the agents at it:**

   ```
   MODEL_BACKEND=aws-nitro  ENCLAVE_URL=http://127.0.0.1:8088  MODEL_NAME=<name>
   MODEL_DIGEST=sha256:<the manifested digest>  API_URL=...  INTERNAL_TOKEN=...
   ```

   Do not set `ATTEST_TEST_ROOT_PEM` outside tests: it makes the client trust a synthetic root.

Rotating the image (new code, new weights, new base image) means rebuilding, publishing a new
manifest with the new PCRs, and only then routing traffic to it. Receipts are judged against the
manifest in force when they were logged, so old receipts keep verifying against the old measurements.

## Tests

```
cd enclave && ../.venv/bin/python -m pytest -q
```

They run the enclave service, the framing, the proxy (over a TCP socket standing in for vsock) and the
NSM wire format against `glassbox_provenance.nitro_testpki.FakeNSM`, which signs documents with a
**synthetic** chain (a test root that production verifiers reject). They do not exercise `/dev/nsm`,
`AF_VSOCK` or `nitro-cli`.
