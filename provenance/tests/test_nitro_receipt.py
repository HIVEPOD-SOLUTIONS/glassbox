"""aws-nitro receipts and manifest policies in Python, end to end with a SYNTHETIC enclave chain."""

import base64
import hashlib
import time

import pytest
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

from glassbox_provenance import nitro
from glassbox_provenance.manifest import (KMS_LIMIT, KMS_MAX_CHANGE_TEXT, KMS_MAX_CHANGES, KMS_MAX_LICENSE, KMS_MAX_MODEL, KMS_MAX_SOURCE,
                                          attestation_policy, build_manifest, build_receipt, manifest_record, nitro_attestation,
                                          receipt_record, sign_manifest, verify_manifest, verify_nitro_receipt, verify_receipt)
from glassbox_provenance.nitro_testpki import TEST_ROOT_PEM, FakeNSM, synthetic_pcrs
from glassbox_provenance.records import Signer, did_from_pub, jcs, sha256_hex, verify_record
from tests.fakes import FakeKms  # noqa: F401  (shared fake KMS)

H = "sha256:" + "a" * 64
CODE = "sha256:" + "b" * 64


def enclave_receipt(signer=None, *, output=b"out", nsm=None, ts_skew=0):
    """What an enclave does for one call, then what the agent does with it. Returns (receipt, document, policy)."""
    signer = signer or Signer.dev("inference")
    nsm = nsm or FakeNSM()
    key = Ed25519PrivateKey.generate()
    pub = key.public_key().public_bytes_raw()
    input_bytes = b"in"
    out_hash, in_hash = sha256_hex(output), sha256_hex(input_bytes)
    msg = f"{nitro.RECEIPT_DOMAIN}\n{H}\n{in_hash}\n{out_hash}".encode()
    sig = "ed25519:" + base64.b64encode(key.sign(msg)).decode()
    doc = nsm.attest(user_data=hashlib.sha256(output).digest(), nonce=None, public_key=pub)
    att, ref = nitro_attestation(document=doc, enclave_key=did_from_pub(pub), enclave_sig=sig, pcrs={i: v.hex() for i, v in nsm.pcrs.items()})
    r = build_receipt(signer=signer, model_digest=H, code_digest=CODE, prompt_template_version="v1", input_bytes=input_bytes, output_bytes=output,
                      mode="aws-nitro", attestation=att, attestation_ref=ref)
    pcrs = nsm.pcrs
    pol = attestation_policy(pcr0=pcrs[0].hex(), pcr1=pcrs[1].hex(), pcr2=pcrs[2].hex(), max_age_seconds=600)
    return r, doc, pol


def test_aws_nitro_receipt_verifies_against_the_test_root_only():
    r, doc, pol = enclave_receipt()
    assert r["mode"] == "aws-nitro" and r["attestation_ref"] == "/v1/attestations/" + r["attestation"]["digest"] and verify_receipt(r)
    s = verify_nitro_receipt(r, doc, now=int(time.time()), policy=pol, root_pem=TEST_ROOT_PEM)
    assert s["chain_checked"] and s["policy_checked"] and s["receipt_checked"]
    # The default root is AWS's: a synthetic chain must not pass it.
    with pytest.raises(nitro.AttestError) as e:
        verify_nitro_receipt(r, doc, now=int(time.time()), policy=pol)
    assert e.value.code == "chain_root_mismatch"


def test_receipt_failures_are_specific():
    r, doc, pol = enclave_receipt()
    now = int(time.time())
    kw = dict(now=now, root_pem=TEST_ROOT_PEM)

    def code(rr=r, dd=doc, pp=pol, **over):
        with pytest.raises(nitro.AttestError) as e:
            verify_nitro_receipt(rr, dd, **{**kw, "policy": pp, **over})
        return e.value.code

    assert code(pp={**pol, "pcr0": "7" * 96}) == "pcr_mismatch"
    assert code(now=now + 3600) == "stale"
    other, doc2, _ = enclave_receipt()
    assert code(rr=other) == "receipt_digest_mismatch"  # receipt of another call, this document
    swapped = {**r, "output_hash": sha256_hex(b"something else")}
    # the receipt's own signature covers output_hash, so a swapped hash fails before the attestation is read
    assert code(rr=swapped) == "receipt_invalid"
    assert code(dd=doc[:-5]) == "cbor_malformed"


def test_unattested_receipts_are_unchanged():
    inf = Signer.dev("inference")
    r = build_receipt(signer=inf, model_digest=H, code_digest=CODE, prompt_template_version="v1", input_bytes=b"i", output_bytes=b"o")
    assert r["mode"] == "unattested" and r["attestation"] is None and "attestation_ref" not in r
    with pytest.raises(ValueError):
        build_receipt(signer=inf, model_digest=H, code_digest=CODE, prompt_template_version="v1", input_bytes=b"i", output_bytes=b"o",
                      attestation_ref="/v1/attestations/x")


def test_aws_nitro_receipt_shape_is_validated_and_small():
    r, _, _ = enclave_receipt()
    bad = dict(r["attestation"], pcr0="zz")
    with pytest.raises(ValueError, match="pcr0"):
        build_receipt(signer=Signer.dev("inference"), model_digest=H, code_digest=CODE, prompt_template_version="v1", input_bytes=b"i",
                      output_bytes=b"o", mode="aws-nitro", attestation=bad, attestation_ref=r["attestation_ref"])
    with pytest.raises(ValueError, match="attestation_ref"):
        build_receipt(signer=Signer.dev("inference"), model_digest=H, code_digest=CODE, prompt_template_version="v1", input_bytes=b"i",
                      output_bytes=b"o", mode="aws-nitro", attestation=r["attestation"], attestation_ref="/elsewhere")
    with pytest.raises(ValueError):
        build_receipt(signer=Signer.dev("inference"), model_digest=H, code_digest=CODE, prompt_template_version="v1", input_bytes=b"i",
                      output_bytes=b"o", mode="aws-nitro")
    # The whole point: the receipt is a few hundred bytes though the document is kilobytes. With PCR8 too.
    assert len(jcs(r["attestation"]).encode()) < 700


def test_policy_validation():
    ok = dict(pcr0="a" * 96, pcr1="b" * 96, pcr2="c" * 96)
    assert attestation_policy(**ok)["max_age_seconds"] == 3600
    for bad in ({**ok, "pcr0": "A" * 96}, {**ok, "pcr1": "b" * 95}, {**ok, "pcr8": "x"}, {**ok, "max_age_seconds": 0}, {**ok, "max_age_seconds": 10**9}):
        with pytest.raises(ValueError):
            attestation_policy(**bad)


def test_manifest_with_policy_is_signed_and_copied_to_the_log_record(tmp_path):
    pol = attestation_policy(pcr0="a" * 96, pcr1="b" * 96, pcr2="c" * 96, pcr8="d" * 96, max_age_seconds=900)
    pub = Signer.dev("publisher")
    m = sign_manifest(build_manifest(model="m", digest=H, source="s", license="l", attestation_policy=pol), pub)
    assert verify_manifest(m) and m["attestation_policy"] == pol
    m2 = {**m, "attestation_policy": {**pol, "pcr0": "7" * 96}}
    assert not verify_manifest(m2)  # the policy is covered by the signature
    rec = manifest_record(m, Signer.dev("charity").did, pub)
    assert rec["body"]["attestation_policy"] == pol and verify_record(rec)
    # Without a policy nothing changes.
    plain = manifest_record(sign_manifest(build_manifest(model="m", digest=H, source="s", license="l"), pub), Signer.dev("charity").did, pub)
    assert "attestation_policy" not in plain["body"]


def test_largest_manifest_record_with_policy_fits_kms():
    from tests.test_kms import change, kms_signer

    _, _, s = kms_signer()
    pol = attestation_policy(pcr0="a" * 96, pcr1="b" * 96, pcr2="c" * 96, pcr8="d" * 96, max_age_seconds=900)
    big = build_manifest(model="m" * KMS_MAX_MODEL, digest=H, source="s" * KMS_MAX_SOURCE, license="l" * KMS_MAX_LICENSE, parent=H,
                         changes=[change(i, KMS_MAX_CHANGE_TEXT) for i in range(KMS_MAX_CHANGES)], attestation_policy=pol)
    signed = sign_manifest(big, s)  # the manifest itself must fit
    rec = manifest_record(signed, Signer.dev("charity").did, s)
    n = len(jcs({k: v for k, v in rec.items() if k != "sig"}).encode())
    assert n < KMS_LIMIT, n
    n2 = len(jcs({k: v for k, v in signed.items() if k not in ("signature", "signer")}).encode())
    print("largest manifest with policy signs", n2, "bytes; its record", n)


def test_nitro_receipt_record_fits_kms():
    from tests.test_kms import kms_signer

    _, _, s = kms_signer("inference")
    r, _, _ = enclave_receipt(signer=s)
    rec = receipt_record(r, Signer.dev("charity").did, "case_" + "x" * 26, s)
    n = len(jcs({k: v for k, v in rec.items() if k != "sig"}).encode())
    assert n < KMS_LIMIT, n
    print("aws-nitro receipt record signs", n, "bytes")


def test_cli_manifest_reads_nitro_cli_measurements(tmp_path, monkeypatch):
    import json

    from glassbox_provenance.cli import main

    (tmp_path / "w").mkdir()
    (tmp_path / "w" / "w.bin").write_bytes(b"weights")
    # The shape nitro-cli build-enclave prints (HashAlgorithm is a debug string there).
    meas = {"Measurements": {"HashAlgorithm": "Sha384 { ... }", "PCR0": "A" * 96, "PCR1": "b" * 96, "PCR2": "c" * 96}}
    (tmp_path / "m.json").write_text(json.dumps(meas))
    out = tmp_path / "manifest.json"
    assert main(["manifest", str(tmp_path / "w"), "--model", "m", "--source", "s", "--license", "l", "--enclave-measurements", str(tmp_path / "m.json"),
                 "--max-age-seconds", "900", "-o", str(out)]) == 0
    m = json.loads(out.read_text())
    assert m["attestation_policy"] == {"type": "aws-nitro", "pcr0": "a" * 96, "pcr1": "b" * 96, "pcr2": "c" * 96, "max_age_seconds": 900}
    (tmp_path / "bad.json").write_text(json.dumps({"Measurements": {"PCR0": "short"}}))
    with pytest.raises(ValueError):
        main(["manifest", str(tmp_path / "w"), "--model", "m", "--source", "s", "--license", "l", "--enclave-measurements", str(tmp_path / "bad.json")])
