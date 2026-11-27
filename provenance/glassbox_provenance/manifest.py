"""Model manifests (specs/model-manifest.schema.json) and inference receipts (specs/inference-receipt.schema.json).

Signing is plain ed25519 over the JCS of the document. OpenSSF model-signing and Sigstore are not
used yet: `signed_with` records which scheme was used so that is never hidden.
"""

from __future__ import annotations

import re
from pathlib import Path

from .cli_digest import digest_dir
from .records import Signer, jcs, new_record, now_ts, pub_from_did, sha256_hex, sign_record, verify_sig

HASH = re.compile(r"^sha256:[0-9a-f]{64}$")
SCHEME = "ed25519-jcs"

# Bounds that apply when the signer is a KMS key (an AWS KMS Ed25519 key signs at most 4096 bytes of
# message; see kms.py and docs/kms.md). With a local key there are no bounds, as before. The limits
# are chosen so that the largest legal manifest, receipt and their log records all stay under 4096
# bytes, which tests/test_kms.py checks.
KMS_MAX_MODEL = 128
KMS_MAX_SOURCE = 256
KMS_MAX_LICENSE = 64
KMS_MAX_CHANGES = 16
KMS_MAX_CHANGE_TEXT = 32  # a change's "type" and "tool"
KMS_MAX_ATTESTATION = 2048  # bytes of canonical JSON
KMS_MAX_PROMPT_VERSION = 64
KMS_LIMIT = 4096


def _remote(signer) -> bool:
    return bool(getattr(signer, "is_remote", False))


def check_manifest_fits_kms(m: dict) -> None:
    """Refuse a manifest that a KMS key could not sign, naming the limit and what to shorten."""
    for field, limit in (("model", KMS_MAX_MODEL), ("source", KMS_MAX_SOURCE), ("license", KMS_MAX_LICENSE)):
        if len(m[field]) > limit:
            raise ValueError(f"manifest {field} is {len(m[field])} characters; with KMS signing it may be at most {limit}: shorten it")
    if len(m["changes"]) > KMS_MAX_CHANGES:
        raise ValueError(
            f"manifest has {len(m['changes'])} changes; with KMS signing it may have at most {KMS_MAX_CHANGES} "
            f"(AWS KMS signs at most {KMS_LIMIT} bytes): merge steps or keep the full change list in a separate file and record its hash"
        )
    for i, c in enumerate(m["changes"]):
        for k in ("type", "tool"):
            if len(str(c[k])) > KMS_MAX_CHANGE_TEXT:
                raise ValueError(f"manifest change {i} {k} is {len(str(c[k]))} characters; with KMS signing it may be at most {KMS_MAX_CHANGE_TEXT}: shorten it")
        extra = set(c) - {"type", "tool", "output_digest"}
        if extra:
            raise ValueError(f"manifest change {i} has extra fields {sorted(extra)}; with KMS signing a change is only type, tool and output_digest")
    n = len(jcs({k: v for k, v in m.items() if k not in ("signature", "signer")}).encode())
    if n > KMS_LIMIT:
        raise ValueError(f"manifest signs {n} bytes; AWS KMS signs at most {KMS_LIMIT}: shorten model, source, license or the changes")


def check_receipt_fits_kms(r: dict) -> None:
    """Refuse a receipt that a KMS key could not sign (the attestation is the only large part)."""
    att = r.get("attestation")
    if att is not None:
        n = len(jcs(att).encode())
        if n > KMS_MAX_ATTESTATION:
            raise ValueError(
                f"receipt attestation is {n} bytes; with KMS signing it may be at most {KMS_MAX_ATTESTATION} "
                f"(AWS KMS signs at most {KMS_LIMIT} bytes in total): store the quote elsewhere and put only its hash and location in attestation"
            )
    if len(r["prompt_template_version"]) > KMS_MAX_PROMPT_VERSION:
        raise ValueError(f"prompt_template_version is {len(r['prompt_template_version'])} characters; with KMS signing it may be at most {KMS_MAX_PROMPT_VERSION}: shorten it")
    n = len(jcs({k: v for k, v in r.items() if k != "sig"}).encode())
    if n > KMS_LIMIT:
        raise ValueError(f"receipt signs {n} bytes; AWS KMS signs at most {KMS_LIMIT}: shorten the attestation or the prompt template version")


PCR_HEX = re.compile(r"^[0-9a-f]{96}$")
MAX_AGE_LIMIT = 30 * 24 * 3600


def attestation_policy(*, pcr0: str, pcr1: str, pcr2: str, pcr8: str | None = None, max_age_seconds: int = 3600) -> dict:
    """The attestation_policy of a model manifest: which AWS Nitro enclave image may serve this model.

    pcr0, pcr1, pcr2 (and optionally pcr8, the signing certificate) are the SHA-384 measurements printed
    by `nitro-cli build-enclave`, as 96 lowercase hex characters. max_age_seconds bounds how old an
    attestation document may be when a receipt is made.
    """
    p = {"type": "aws-nitro", "pcr0": pcr0, "pcr1": pcr1, "pcr2": pcr2, "max_age_seconds": max_age_seconds}
    if pcr8 is not None:
        p["pcr8"] = pcr8
    validate_attestation_policy(p)
    return p


def validate_attestation_policy(p: dict) -> None:
    if not isinstance(p, dict) or p.get("type") != "aws-nitro":
        raise ValueError('attestation_policy.type must be "aws-nitro"')
    if set(p) - {"type", "pcr0", "pcr1", "pcr2", "pcr8", "max_age_seconds"}:
        raise ValueError("attestation_policy has unknown fields")
    for k in ("pcr0", "pcr1", "pcr2") + (("pcr8",) if "pcr8" in p else ()):
        if not isinstance(p.get(k), str) or not PCR_HEX.match(p[k]):
            raise ValueError(f"attestation_policy.{k} must be 96 lowercase hex characters (a SHA-384 PCR)")
        if p[k].strip("0") == "":
            raise ValueError(f"attestation_policy.{k} is all zeros: an enclave started with --debug-mode reports zero PCRs and proves nothing")
    age = p.get("max_age_seconds")
    if isinstance(age, bool) or not isinstance(age, int) or not 1 <= age <= MAX_AGE_LIMIT:
        raise ValueError(f"attestation_policy.max_age_seconds must be an integer from 1 to {MAX_AGE_LIMIT}")


def build_manifest(*, model: str, weights: Path | None = None, digest: str | None = None, source: str, license: str,
                   parent: str | None = None, changes: list[dict] | None = None, attestation_policy: dict | None = None) -> dict:
    if (weights is None) == (digest is None):
        raise ValueError("give exactly one of weights (a directory to hash) or digest")
    digest = digest or digest_dir(weights)
    m = {"model": model, "digest": digest, "source": source, "license": license, "parent": parent,
         "changes": changes or [], "signed_with": SCHEME}
    if attestation_policy is not None:
        m["attestation_policy"] = attestation_policy
    validate_manifest(m)
    return m


def validate_manifest(m: dict) -> None:
    required = {"model", "digest", "source", "license", "parent", "changes", "signed_with"}
    allowed = required | {"signature", "signer", "attestation_policy"}
    if required - m.keys() or set(m) - allowed:
        raise ValueError(f"manifest fields must be {sorted(required)} (+ signature, signer)")
    if not HASH.match(m["digest"]):
        raise ValueError("digest must be sha256:<64 hex>")
    if "attestation_policy" in m:
        validate_attestation_policy(m["attestation_policy"])
    for c in m["changes"]:
        if not {"type", "tool", "output_digest"} <= c.keys() or not HASH.match(c["output_digest"]):
            raise ValueError("each change needs type, tool and a sha256 output_digest")


def sign_manifest(m: dict, signer: Signer) -> dict:
    unsigned = {k: v for k, v in m.items() if k not in ("signature", "signer")}
    validate_manifest(unsigned)
    if _remote(signer):
        check_manifest_fits_kms(unsigned)
    return {**unsigned, "signer": signer.did, "signature": signer.sign(jcs(unsigned).encode())}


def verify_manifest(m: dict) -> bool:
    unsigned = {k: v for k, v in m.items() if k not in ("signature", "signer")}
    validate_manifest(unsigned)
    return verify_sig(m.get("signer", ""), m.get("signature", ""), jcs(unsigned).encode())


def manifest_record(m: dict, charity_did: str, signer: Signer) -> dict:
    """The model.manifest log record: digest, source, parent and a hash of the full signed manifest."""
    if not verify_manifest(m):
        raise ValueError("refusing to log a manifest whose signature does not verify")
    body = {"model": m["model"], "model_digest": m["digest"], "source": m["source"], "license": m["license"],
            "parent": m["parent"], "manifest_hash": sha256_hex(jcs(m).encode()), "changes": len(m["changes"])}
    if "attestation_policy" in m:
        # Copied into the record so a verifier reads the allowed enclave image from the log itself.
        body["attestation_policy"] = m["attestation_policy"]
    return sign_record(new_record("model.manifest", charity_did, "model_" + m["digest"][7:19], body), signer)


def validate_nitro_attestation(a: dict | None, ref: str | None) -> None:
    """Shape of an aws-nitro receipt's attestation: small and fixed-size; the document itself is stored by hash."""
    if not isinstance(a, dict) or a.get("type") != "aws-nitro":
        raise ValueError('an aws-nitro receipt needs attestation {"type": "aws-nitro", ...}')
    if set(a) - {"type", "digest", "enclave_key", "enclave_sig", "pcr0", "pcr1", "pcr2", "pcr8"}:
        raise ValueError("unknown fields in the attestation")
    if not isinstance(a.get("digest"), str) or not HASH.match(a["digest"]):
        raise ValueError("attestation.digest must be sha256:<64 hex> of the COSE attestation document")
    pub_from_did(a.get("enclave_key", ""))  # raises ValueError unless an ed25519 did:key
    if not str(a.get("enclave_sig", "")).startswith("ed25519:"):
        raise ValueError("attestation.enclave_sig must be ed25519:<base64>")
    for k in ("pcr0", "pcr1", "pcr2") + (("pcr8",) if "pcr8" in a else ()):
        if not isinstance(a.get(k), str) or not PCR_HEX.match(a[k]):
            raise ValueError(f"attestation.{k} must be 96 lowercase hex characters")
    if ref != "/v1/attestations/" + a["digest"]:
        raise ValueError("attestation_ref must be /v1/attestations/<attestation.digest>")


def build_receipt(*, signer: Signer, model_digest: str, code_digest: str, prompt_template_version: str,
                  input_bytes: bytes, output_bytes: bytes, mode: str = "unattested", attestation: dict | None = None,
                  attestation_ref: str | None = None) -> dict:
    """Receipt for one model call. Without hardware this is mode=unattested with attestation=None; with an
    AWS Nitro enclave it is mode=aws-nitro (see build_nitro_receipt)."""
    if mode == "unattested" and (attestation is not None or attestation_ref is not None):
        raise ValueError("an unattested receipt carries no attestation")
    if mode == "aws-nitro":
        validate_nitro_attestation(attestation, attestation_ref)
    elif attestation_ref is not None:
        raise ValueError("attestation_ref is only for mode aws-nitro")
    r = {"model_digest": model_digest, "code_digest": code_digest, "prompt_template_version": prompt_template_version,
         "input_hash": sha256_hex(input_bytes), "output_hash": sha256_hex(output_bytes), "attestation": attestation,
         "mode": mode, "ts": now_ts(), "signer": signer.did}
    if attestation_ref is not None:
        r["attestation_ref"] = attestation_ref
    if _remote(signer):
        check_receipt_fits_kms(r)
    r["sig"] = signer.sign(jcs({k: v for k, v in r.items() if k != "sig"}).encode())
    return r


def verify_receipt(r: dict) -> bool:
    return verify_sig(r["signer"], r["sig"], jcs({k: v for k, v in r.items() if k != "sig"}).encode())


def receipt_record(r: dict, charity_did: str, subject: str, signer: Signer) -> dict:
    body = {k: v for k, v in r.items() if k not in ("sig", "signer")}
    return sign_record(new_record("inference.receipt", charity_did, subject, body), signer)


def nitro_attestation(*, document: bytes, enclave_key: str, enclave_sig: str, pcrs: dict[int, str]) -> tuple[dict, str]:
    """The receipt's `attestation` object and `attestation_ref` for an attestation document (COSE bytes)."""
    digest = sha256_hex(document)
    a = {"type": "aws-nitro", "digest": digest, "enclave_key": enclave_key, "enclave_sig": enclave_sig,
         "pcr0": pcrs[0], "pcr1": pcrs[1], "pcr2": pcrs[2]}
    if 8 in pcrs:
        a["pcr8"] = pcrs[8]
    return a, "/v1/attestations/" + digest


def verify_nitro_receipt(r: dict, document: bytes, *, now: int, policy: dict | None, root_pem: str | None = None) -> dict:
    """Full check of an aws-nitro receipt and its attestation document (chain to the AWS root, signature,
    PCRs against `policy`, freshness, user_data = output hash, enclave key, enclave signature).

    Returns the verifier's summary; raises nitro.AttestError with a specific code. `root_pem` is for tests only.
    """
    from . import nitro

    if r.get("mode") != "aws-nitro":
        raise nitro.AttestError("receipt_type", "not an aws-nitro receipt")
    if not verify_receipt(r):
        raise nitro.AttestError("receipt_invalid", "the receipt's own signature does not verify")
    return nitro.verify_attestation(document, now=now, policy=policy, receipt=r, root_pem=root_pem)
