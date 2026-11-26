import json

import pytest

from glassbox_provenance.cli import main
from glassbox_provenance.manifest import (build_manifest, build_receipt, manifest_record, receipt_record, sign_manifest,
                                          verify_manifest, verify_receipt)
from glassbox_provenance.records import Signer, verify_record


def weights(tmp_path):
    (tmp_path / "w.bin").write_bytes(b"weights")
    return tmp_path


def test_manifest_sign_verify_tamper(tmp_path):
    pub = Signer.dev("publisher")
    m = sign_manifest(build_manifest(model="intake-extractor", weights=weights(tmp_path), source="acme/base@abc", license="Apache-2.0"), pub)
    assert verify_manifest(m) and m["signer"] == pub.did
    m["license"] = "Proprietary"
    assert not verify_manifest(m)


def test_manifest_validation():
    with pytest.raises(ValueError):
        build_manifest(model="x", digest="sha256:short", source="s", license="l")
    with pytest.raises(ValueError):
        build_manifest(model="x", source="s", license="l")  # neither weights nor digest


def test_manifest_record_requires_valid_signature(tmp_path):
    pub = Signer.dev("publisher")
    m = sign_manifest(build_manifest(model="x", weights=weights(tmp_path), source="s", license="l"), pub)
    rec = manifest_record(m, Signer.dev("charity").did, pub)
    assert rec["type"] == "model.manifest" and verify_record(rec)
    m["source"] = "evil"
    with pytest.raises(ValueError):
        manifest_record(m, Signer.dev("charity").did, pub)


def test_receipt_roundtrip_and_unattested_rule():
    inf = Signer.dev("inference")
    kw = dict(signer=inf, model_digest="sha256:" + "a" * 64, code_digest="sha256:" + "b" * 64, prompt_template_version="intake-v1",
              input_bytes=b"in", output_bytes=b"out")
    r = build_receipt(**kw)
    assert r["mode"] == "unattested" and r["attestation"] is None and verify_receipt(r)
    r["output_hash"] = "sha256:" + "0" * 64
    assert not verify_receipt(r)
    with pytest.raises(ValueError):
        build_receipt(**kw, attestation={"quote": "x"})
    rec = receipt_record(build_receipt(**kw), Signer.dev("charity").did, "case_1", inf)
    assert rec["type"] == "inference.receipt" and verify_record(rec) and "sig" in rec


def test_cli_manifest_sign_verify(tmp_path, monkeypatch, capsys):
    monkeypatch.setenv("GLASSBOX_DEV_KEYS", "1")
    w, out, signed = weights(tmp_path / "w") if (tmp_path / "w").mkdir() is None else None, tmp_path / "m.json", tmp_path / "s.json"
    assert main(["manifest", str(tmp_path / "w"), "--model", "m", "--source", "s", "--license", "l", "-o", str(out)]) == 0
    assert main(["sign", str(out), "-o", str(signed)]) == 0
    assert main(["verify", str(signed)]) == 0
    data = json.loads(signed.read_text()); data["model"] = "other"; signed.write_text(json.dumps(data))
    assert main(["verify", str(signed)]) == 1
