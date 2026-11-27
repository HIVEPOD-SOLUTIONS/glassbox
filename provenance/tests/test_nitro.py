"""The Python verifier must agree with Go and Rust on every cross-language vector (all synthetic: a test root)."""

import base64
import hashlib
import json
from pathlib import Path

import pytest

from glassbox_provenance import nitro

VECTORS = Path(__file__).resolve().parents[2] / "lib" / "testdata" / "attest-vectors.json"
vectors = json.loads(VECTORS.read_text())


def run(req: dict):
    return nitro.verify_attestation(
        base64.b64decode(req["document_b64"], validate=True) if _b64ok(req["document_b64"]) else None,
        now=req["now"], policy=req.get("policy"), receipt=req.get("receipt"), expect=req.get("expect"), root_pem=req.get("root_pem"))


def _b64ok(s: str) -> bool:
    try:
        base64.b64decode(s, validate=True)
        return True
    except ValueError:
        return False


def test_pinned_root_matches_the_published_fingerprint():
    assert nitro.AWS_ROOT_SHA256 == "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b"
    assert hashlib.sha256(nitro.pinned_root_der()).hexdigest() == nitro.AWS_ROOT_SHA256
    # and it is the same certificate Go and Rust embed
    go_pem = (VECTORS.parent.parent / "attest" / "aws_nitro_root_g1.crt").read_text()
    assert nitro.pem_to_der(go_pem) == nitro.pinned_root_der()


@pytest.mark.parametrize("case", vectors["cases"], ids=lambda c: c["name"])
def test_agrees_with_go_and_rust(case):
    want = case["expect"]
    if case["name"] == "not_base64":
        return  # the request layer (JSON in Go and Rust) rejects it; Python callers pass bytes
    if want["ok"]:
        s = run(case["request"])
        assert s["chain_checked"] and s["policy_checked"] == (case["request"].get("policy") is not None)
    else:
        with pytest.raises(nitro.AttestError) as e:
            run(case["request"])
        assert e.value.code == want["error"], e.value


def test_cbor_reader_is_strict():
    assert nitro.cbor_decode(bytes([0xA1, 0x61, 0x61, 0x01])) == {"a": 1}
    for bad in (b"\x44\x01", b"\x01\x02", b"\x9f\xff", b"\xf9\x3c\x00", b"\xa2\x01\x01\x01\x02", b"\x81" * 40):
        with pytest.raises((ValueError, RecursionError)):
            nitro.cbor_decode(bad)
