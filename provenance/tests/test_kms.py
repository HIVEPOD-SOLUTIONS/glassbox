import base64
import json
import sys

import pytest
from fakes import FakeKms

from glassbox_provenance import kms, manifest
from glassbox_provenance.cli import main
from glassbox_provenance.manifest import (KMS_LIMIT, KMS_MAX_ATTESTATION, KMS_MAX_CHANGES, KMS_MAX_CHANGE_TEXT, KMS_MAX_LICENSE, KMS_MAX_MODEL,
                                          KMS_MAX_SOURCE, build_manifest, build_receipt, manifest_record, receipt_record, sign_manifest,
                                          verify_manifest, verify_receipt)
from glassbox_provenance.records import Signer, did_from_pub, jcs, new_record, sign_record, verify_record, verify_sig

KMS_ENV = {"GLASSBOX_KEY_PROVIDER": "aws-kms"}
H = "sha256:" + "ab" * 32


def kms_signer(role="publisher"):
    f = FakeKms()
    k = f.add_ed25519("pub-key")
    s = kms.signer_from_env(role, {**KMS_ENV, f"GLASSBOX_{role.upper()}_KMS_KEY": "pub-key"}, f)
    return f, k, s


def test_kms_signer_did_and_signatures_verify_with_the_existing_verifier():
    f, k, s = kms_signer()
    assert s.did == did_from_pub(k.public_key().public_bytes_raw())
    rec = sign_record(new_record("donation.received", s.did, "don_1", {"amount": 5}), s)
    assert verify_record(rec)
    sig = s.sign(b"hello")
    assert verify_sig(s.did, sig, b"hello") and not verify_sig(s.did, sig, b"hellO")
    m = sign_manifest(build_manifest(model="m", digest=H, source="s", license="l"), s)
    assert verify_manifest(m) and m["signer"] == s.did
    assert f.calls["get_public_key"] == 1  # the identity is fetched once, not per signature


def test_provider_selection_and_mixing_rules():
    assert kms.signer_from_env("log", {}) is None
    assert kms.signer_from_env("log", {"GLASSBOX_KEY_PROVIDER": "local"}) is None
    with pytest.raises(kms.KmsError, match="must be"):
        kms.signer_from_env("log", {"GLASSBOX_KEY_PROVIDER": "aws"})
    # KMS key without the provider: refused, not ignored.
    with pytest.raises(kms.KmsError, match="GLASSBOX_LOG_KMS_KEY is set"):
        kms.signer_from_env("log", {"GLASSBOX_LOG_KMS_KEY": "k"})
    f = FakeKms()
    f.add_ed25519("k")
    seed = base64.b64encode(bytes(32)).decode()
    with pytest.raises(kms.KmsError, match="GLASSBOX_DEV_KEYS=1 is refused"):
        kms.signer_from_env("log", {**KMS_ENV, "GLASSBOX_LOG_KMS_KEY": "k", "GLASSBOX_DEV_KEYS": "1"}, f)
    with pytest.raises(kms.KmsError, match="GLASSBOX_LOG_KEY is set"):
        kms.signer_from_env("log", {**KMS_ENV, "GLASSBOX_LOG_KMS_KEY": "k", "GLASSBOX_LOG_KEY": seed}, f)
    with pytest.raises(kms.KmsError, match="GLASSBOX_LOG_KMS_KEY is not set"):
        kms.signer_from_env("log", KMS_ENV, f)
    # None of the refusals leaked the seed.
    try:
        kms.signer_from_env("log", {**KMS_ENV, "GLASSBOX_LOG_KMS_KEY": "k", "GLASSBOX_LOG_KEY": seed}, f)
    except kms.KmsError as e:
        assert seed not in str(e)


def test_signer_from_env_routes_through_kms(monkeypatch):
    f, k, _ = kms_signer()
    kms.set_default_client(f)
    try:
        monkeypatch.setenv("GLASSBOX_KEY_PROVIDER", "aws-kms")
        monkeypatch.setenv("GLASSBOX_PUBLISHER_KMS_KEY", "pub-key")
        monkeypatch.delenv("GLASSBOX_DEV_KEYS", raising=False)
        monkeypatch.delenv("GLASSBOX_PUBLISHER_KEY", raising=False)
        s = Signer.from_env("publisher")
        assert s.is_remote and not hasattr(s, "seed")
        # With the provider set a local seed or dev keys are refused (the cli's key source).
        monkeypatch.setenv("GLASSBOX_DEV_KEYS", "1")
        with pytest.raises(kms.KmsError):
            Signer.from_env("publisher")
        monkeypatch.delenv("GLASSBOX_DEV_KEYS")
        monkeypatch.setenv("GLASSBOX_PUBLISHER_KEY", base64.b64encode(bytes(32)).decode())
        with pytest.raises(kms.KmsError):
            Signer.from_env("publisher")
    finally:
        kms.set_default_client(None)


def test_local_behaviour_unchanged(monkeypatch):
    monkeypatch.delenv("GLASSBOX_KEY_PROVIDER", raising=False)
    monkeypatch.setenv("GLASSBOX_DEV_KEYS", "1")
    s = Signer.from_env("publisher")
    assert s.did == Signer.dev("publisher").did and not s.is_remote


@pytest.mark.parametrize("spec,usage,why", [("ECC_SECG_P256K1", "SIGN_VERIFY", "ECC_NIST_EDWARDS25519"), ("ECC_NIST_EDWARDS25519", "ENCRYPT_DECRYPT", "usage")])
def test_wrong_key_is_refused(spec, usage, why):
    f = FakeKms()
    f.add_ed25519("k", spec=spec, usage=usage)
    with pytest.raises(kms.KmsError, match=why):
        kms.KmsSigner(f, "k")
    with pytest.raises(kms.KmsError):
        kms.KmsSigner(f, "missing")


def test_wrong_algorithms_and_bad_spki():
    class NoAlg(FakeKms):
        def get_public_key(self, key_id):
            return {**super().get_public_key(key_id), "signing_algorithms": ["ECDSA_SHA_256"]}

    f = NoAlg()
    f.add_ed25519("k")
    with pytest.raises(kms.KmsError, match="ED25519_SHA_512"):
        kms.KmsSigner(f, "k")

    class BadSpki(FakeKms):
        def get_public_key(self, key_id):
            return {**super().get_public_key(key_id), "public_key": b"\x01\x02\x03"}

    f = BadSpki()
    f.add_ed25519("k")
    with pytest.raises(kms.KmsError, match="SubjectPublicKeyInfo"):
        kms.KmsSigner(f, "k")


def test_damaged_signature_is_an_error_not_a_bad_signature():
    f, _, s = kms_signer()
    f.sign = lambda key_id, message: bytes(64)  # a wrong answer from KMS
    with pytest.raises(kms.KmsError, match="does not verify"):
        s.sign(b"x")


def test_message_over_4096_bytes_is_refused_before_calling_kms():
    f, _, s = kms_signer()
    assert s.sign(b"x" * 4096)  # exactly the limit is fine
    before = f.calls["sign"]
    with pytest.raises(kms.MessageTooLarge, match="4096") as e:
        s.sign(b"x" * 4097)
    assert "4097" in str(e.value) and f.calls["sign"] == before


def test_sign_record_names_the_record_type_when_too_large():
    f, _, s = kms_signer()
    rec = new_record("model.manifest", s.did, "model_x", {"blob": "x" * 5000})
    with pytest.raises(ValueError, match=r"model\.manifest record signs \d+ bytes.*4096") as e:
        sign_record(rec, s)
    assert f.calls["sign"] == 0
    # A local key is not bounded (unchanged behaviour).
    assert verify_record(sign_record(rec, Signer.dev("publisher")))


def change(i=0, text=1):
    return {"type": "q" * text, "tool": "t" * text, "output_digest": "sha256:" + f"{i:064x}"}


def test_manifest_bounds_with_kms():
    _, _, s = kms_signer()
    # Largest legal manifest: every bound at its maximum.
    big = build_manifest(model="m" * KMS_MAX_MODEL, digest=H, source="s" * KMS_MAX_SOURCE, license="l" * KMS_MAX_LICENSE, parent=H,
                         changes=[change(i, KMS_MAX_CHANGE_TEXT) for i in range(KMS_MAX_CHANGES)])
    signed = sign_manifest(big, s)
    assert verify_manifest(signed)
    n = len(jcs({k: v for k, v in big.items()}).encode())
    assert n < KMS_LIMIT, n
    print("largest manifest signs", n, "bytes")
    # ...and the log record for it, with the same signer.
    assert verify_record(manifest_record(signed, Signer.dev("charity").did, s))

    over = {**big, "changes": big["changes"] + [change(99)]}
    with pytest.raises(ValueError, match=rf"{KMS_MAX_CHANGES + 1} changes.*at most {KMS_MAX_CHANGES}.*{KMS_LIMIT}"):
        sign_manifest(over, s)
    with pytest.raises(ValueError, match="source is .* at most 256"):
        sign_manifest({**big, "source": "s" * (KMS_MAX_SOURCE + 1)}, s)
    with pytest.raises(ValueError, match="model is"):
        sign_manifest({**big, "model": "m" * (KMS_MAX_MODEL + 1)}, s)
    with pytest.raises(ValueError, match="license is"):
        sign_manifest({**big, "license": "l" * (KMS_MAX_LICENSE + 1)}, s)
    with pytest.raises(ValueError, match="change 0 type is"):
        sign_manifest({**big, "changes": [change(0, KMS_MAX_CHANGE_TEXT + 1)]}, s)
    with pytest.raises(ValueError, match="extra fields"):
        sign_manifest({**big, "changes": [{**change(0), "notes": "x" * 5000}]}, s)

    # The same oversized manifest signs fine with a local key: bounds apply only with KMS.
    assert verify_manifest(sign_manifest(over, Signer.dev("publisher")))


def test_receipt_bounds_with_kms():
    _, _, s = kms_signer("inference")
    kw = dict(signer=s, model_digest=H, code_digest=H, prompt_template_version="p" * 64, input_bytes=b"in", output_bytes=b"out")
    # An attestation right at the limit signs, as a receipt and as a log record.
    ok = {"quote": "x" * (KMS_MAX_ATTESTATION - 20)}
    assert len(jcs(ok).encode()) <= KMS_MAX_ATTESTATION
    r = build_receipt(**kw, mode="attested", attestation=ok)
    assert verify_receipt(r)
    rec = receipt_record(r, Signer.dev("charity").did, "case_" + "x" * 26, s)
    assert verify_record(rec)
    size = len(jcs({k: v for k, v in rec.items() if k != "sig"}).encode())
    assert size < KMS_LIMIT, size
    print("largest receipt record signs", size, "bytes")
    # A TEE quote of several kilobytes is refused with advice, before KMS is called.
    f = FakeKms()
    with pytest.raises(ValueError, match=rf"attestation is \d+ bytes.*at most {KMS_MAX_ATTESTATION}.*hash"):
        build_receipt(**kw, mode="attested", attestation={"quote": "x" * 6000})
    assert f.calls["sign"] == 0
    with pytest.raises(ValueError, match="prompt_template_version"):
        build_receipt(**{**kw, "prompt_template_version": "p" * 65})
    # Local keys keep accepting large attestations.
    big = build_receipt(**{**kw, "signer": Signer.dev("inference")}, mode="attested", attestation={"quote": "x" * 6000})
    assert verify_receipt(big)


def test_cli_sign_uses_kms(tmp_path, monkeypatch, capsys):
    f, k, _ = kms_signer()
    kms.set_default_client(f)
    try:
        monkeypatch.setenv("GLASSBOX_KEY_PROVIDER", "aws-kms")
        monkeypatch.setenv("GLASSBOX_PUBLISHER_KMS_KEY", "pub-key")
        monkeypatch.delenv("GLASSBOX_DEV_KEYS", raising=False)
        mf = tmp_path / "m.json"
        mf.write_text(json.dumps(build_manifest(model="m", digest=H, source="s", license="l")))
        out = tmp_path / "signed.json"
        assert main(["sign", str(mf), "-o", str(out)]) == 0
        signed = json.loads(out.read_text())
        assert signed["signer"] == did_from_pub(k.public_key().public_bytes_raw()) and verify_manifest(signed)
        assert main(["verify", str(out)]) == 0
        # Too many changes: a clear error from the CLI path, nothing signed.
        mf.write_text(json.dumps(build_manifest(model="m", digest=H, source="s", license="l", changes=[change(i) for i in range(KMS_MAX_CHANGES + 1)])))
        calls = f.calls["sign"]
        with pytest.raises(ValueError, match="at most"):
            main(["sign", str(mf)])
        assert f.calls["sign"] == calls
    finally:
        kms.set_default_client(None)


def test_boto3_adapter_with_a_stub_client():
    k = FakeKms()
    key = k.add_ed25519("kid")

    class Stub:  # a boto3-shaped client; the adapter is exercised without boto3 installed
        def __init__(self):
            self.seen = []

        def sign(self, **kw):
            self.seen.append(("sign", kw))
            return {"Signature": key.sign(kw["Message"])}

        def get_public_key(self, **kw):
            self.seen.append(("get_public_key", kw))
            i = k.get_public_key(kw["KeyId"])
            return {"KeySpec": i["key_spec"], "KeyUsage": i["key_usage"], "SigningAlgorithms": i["signing_algorithms"], "PublicKey": i["public_key"]}

    stub = Stub()
    s = kms.KmsSigner(kms.Boto3KmsClient(stub), "kid")
    assert verify_sig(s.did, s.sign(b"m"), b"m")
    sign_kw = [kw for name, kw in stub.seen if name == "sign"][0]
    assert sign_kw == {"KeyId": "kid", "Message": b"m", "MessageType": "RAW", "SigningAlgorithm": "ED25519_SHA_512"}

    class Denied(Stub):
        def sign(self, **kw):
            raise RuntimeError("AccessDeniedException")

    with pytest.raises(kms.KmsError, match="AccessDenied"):
        kms.KmsSigner(kms.Boto3KmsClient(Denied()), "kid").sign(b"m")


def test_missing_boto3_is_a_clear_error(monkeypatch):
    monkeypatch.setitem(sys.modules, "boto3", None)
    with pytest.raises(kms.KmsError, match=r"glassbox-provenance\[aws\]"):
        kms.Boto3KmsClient()
