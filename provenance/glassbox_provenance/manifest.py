"""Model manifests (specs/model-manifest.schema.json) and inference receipts (specs/inference-receipt.schema.json).

Signing is plain ed25519 over the JCS of the document. OpenSSF model-signing and Sigstore are not
used yet: `signed_with` records which scheme was used so that is never hidden.
"""

from __future__ import annotations

import re
from pathlib import Path

from .cli_digest import digest_dir
from .records import Signer, jcs, new_record, now_ts, sha256_hex, sign_record, verify_sig

HASH = re.compile(r"^sha256:[0-9a-f]{64}$")
SCHEME = "ed25519-jcs"


def build_manifest(*, model: str, weights: Path | None = None, digest: str | None = None, source: str, license: str,
                   parent: str | None = None, changes: list[dict] | None = None) -> dict:
    if (weights is None) == (digest is None):
        raise ValueError("give exactly one of weights (a directory to hash) or digest")
    digest = digest or digest_dir(weights)
    m = {"model": model, "digest": digest, "source": source, "license": license, "parent": parent,
         "changes": changes or [], "signed_with": SCHEME}
    validate_manifest(m)
    return m


def validate_manifest(m: dict) -> None:
    required = {"model", "digest", "source", "license", "parent", "changes", "signed_with"}
    allowed = required | {"signature", "signer"}
    if required - m.keys() or set(m) - allowed:
        raise ValueError(f"manifest fields must be {sorted(required)} (+ signature, signer)")
    if not HASH.match(m["digest"]):
        raise ValueError("digest must be sha256:<64 hex>")
    for c in m["changes"]:
        if not {"type", "tool", "output_digest"} <= c.keys() or not HASH.match(c["output_digest"]):
            raise ValueError("each change needs type, tool and a sha256 output_digest")


def sign_manifest(m: dict, signer: Signer) -> dict:
    unsigned = {k: v for k, v in m.items() if k not in ("signature", "signer")}
    validate_manifest(unsigned)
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
    return sign_record(new_record("model.manifest", charity_did, "model_" + m["digest"][7:19], body), signer)


def build_receipt(*, signer: Signer, model_digest: str, code_digest: str, prompt_template_version: str,
                  input_bytes: bytes, output_bytes: bytes, mode: str = "unattested", attestation: dict | None = None) -> dict:
    """Receipt for one model call. Hackathon receipts are mode=unattested with attestation=None."""
    if mode == "unattested" and attestation is not None:
        raise ValueError("an unattested receipt carries no attestation")
    r = {"model_digest": model_digest, "code_digest": code_digest, "prompt_template_version": prompt_template_version,
         "input_hash": sha256_hex(input_bytes), "output_hash": sha256_hex(output_bytes), "attestation": attestation,
         "mode": mode, "ts": now_ts(), "signer": signer.did}
    r["sig"] = signer.sign(jcs({k: v for k, v in r.items() if k != "sig"}).encode())
    return r


def verify_receipt(r: dict) -> bool:
    return verify_sig(r["signer"], r["sig"], jcs({k: v for k, v in r.items() if k != "sig"}).encode())


def receipt_record(r: dict, charity_did: str, subject: str, signer: Signer) -> dict:
    body = {k: v for k, v in r.items() if k not in ("sig", "signer")}
    return sign_record(new_record("inference.receipt", charity_did, subject, body), signer)
