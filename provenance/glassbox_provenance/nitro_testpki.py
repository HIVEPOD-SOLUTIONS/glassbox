"""SYNTHETIC AWS-Nitro-shaped attestation documents, for tests and local development only.

Documents built here chain to a TEST root (committed in lib/attest/attesttest/testroot.crt, whose
key is derived from a public seed), never to AWS. The API, the browser and every verifier trust it
only when explicitly told to (ATTEST_TEST_ROOT_PEM, refused in production), and a production
deployment rejects these documents with chain_root_mismatch. Nothing here talks to AWS or to a
Nitro Secure Module: FakeNSM is what the enclave code calls instead of /dev/nsm in tests.
"""

from __future__ import annotations

import datetime as dt
import hashlib

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature
from cryptography.x509.oid import NameOID

from .nitro import cbor_encode

TEST_ROOT_PEM = """-----BEGIN CERTIFICATE-----
MIICFjCCAZygAwIBAgIBATAKBggqhkjOPQQDAzBTMRYwFAYDVQQKEw1HbGFzc2Jv
eCB0ZXN0MTkwNwYDVQQDEzBnbGFzc2JveC50ZXN0LWVuY2xhdmVzLXJvb3QgKFNZ
TlRIRVRJQywgTk9UIEFXUykwIBcNMjAwMTAxMDAwMDAwWhgPMjEyMDAxMDEwMDAw
MDBaMFMxFjAUBgNVBAoTDUdsYXNzYm94IHRlc3QxOTA3BgNVBAMTMGdsYXNzYm94
LnRlc3QtZW5jbGF2ZXMtcm9vdCAoU1lOVEhFVElDLCBOT1QgQVdTKTB2MBAGByqG
SM49AgEGBSuBBAAiA2IABFuwXC0w0mR2buDpFIOizguE1xiZ/vYb0Xzzj05kY2iT
HpKlmJqnPhSNpmEU2auZJiDbw9BrI8GEg/8+bzlsLeLSb/lH7B+DCLR7uW9Ty0gD
porQ9rvt7dXTkbulSbIVu6NCMEAwDgYDVR0PAQH/BAQDAgEGMA8GA1UdEwEB/wQF
MAMBAf8wHQYDVR0OBBYEFNL6ihatUMH3bo24oXgwLb4MMhUTMAoGCCqGSM49BAMD
A2gAMGUCMBZUMb1pDgBQvZG/O2UTZsxj3L0dvGQWRC1wMm4qLNH2TwUWRQIsOgt8
9ywaxBJMgQIxAPbptjtsD/HWXCoWuCfU16vgkduK8J9xv1wgMEm7FE3bsbK6Jpj4
l+Pmxb6adruMtA==
-----END CERTIFICATE-----"""


def _derive(label: str) -> ec.EllipticCurvePrivateKey:
    n = 0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFC7634D81F4372DDF581A0DB248B0A77AECEC196ACCC52973
    d = int.from_bytes(hashlib.sha512(label.encode()).digest(), "big") % (n - 1) + 1
    return ec.derive_private_key(d, ec.SECP384R1())


def _name(cn: str) -> x509.Name:
    return x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, cn)])


class TestPKI:
    """root (committed) -> intermediate -> leaf. The leaf key signs documents."""

    __test__ = False  # not a pytest class

    def __init__(self, now: dt.datetime | None = None):
        now = now or dt.datetime.now(dt.timezone.utc)
        self.root_pem = TEST_ROOT_PEM
        root = x509.load_pem_x509_certificate(TEST_ROOT_PEM.encode())
        self.root_der = root.public_bytes(serialization.Encoding.DER)
        mid_key, self.leaf_key = ec.generate_private_key(ec.SECP384R1()), ec.generate_private_key(ec.SECP384R1())
        mid = (x509.CertificateBuilder().subject_name(_name("glassbox.test-intermediate-1 (SYNTHETIC)")).issuer_name(root.subject)
               .public_key(mid_key.public_key()).serial_number(x509.random_serial_number())
               .not_valid_before(now - dt.timedelta(days=1)).not_valid_after(now + dt.timedelta(days=3650))
               .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
               .add_extension(x509.KeyUsage(False, False, False, False, False, True, True, False, False), critical=True)
               .sign(_derive("glassbox-attest-test-root-v1"), hashes.SHA384()))
        leaf = (x509.CertificateBuilder().subject_name(_name("i-0synthetic0000000.enclave (SYNTHETIC)")).issuer_name(mid.subject)
                .public_key(self.leaf_key.public_key()).serial_number(x509.random_serial_number())
                .not_valid_before(now - dt.timedelta(hours=1)).not_valid_after(now + dt.timedelta(days=3650))
                .add_extension(x509.BasicConstraints(ca=False, path_length=None), critical=True)
                .add_extension(x509.KeyUsage(True, False, False, False, False, False, False, False, False), critical=True)
                .sign(mid_key, hashes.SHA384()))
        self.cabundle = [self.root_der, mid.public_bytes(serialization.Encoding.DER)]
        self.leaf_der = leaf.public_bytes(serialization.Encoding.DER)

    def document(self, *, timestamp_ms: int, pcrs: dict[int, bytes], public_key: bytes | None, user_data: bytes | None,
                 nonce: bytes | None = None, module_id: str = "i-0synthetic0000000-enc0synthetic00000000") -> bytes:
        payload = cbor_encode({"module_id": module_id, "digest": "SHA384", "timestamp": timestamp_ms, "pcrs": pcrs,
                               "certificate": self.leaf_der, "cabundle": self.cabundle, "public_key": public_key,
                               "user_data": user_data, "nonce": nonce})
        protected = cbor_encode({1: -35})
        to_sign = b"\x84\x6aSignature1" + cbor_encode(protected) + cbor_encode(b"") + cbor_encode(payload)
        r, s = decode_dss_signature(self.leaf_key.sign(to_sign, ec.ECDSA(hashes.SHA384())))
        sig = r.to_bytes(48, "big") + s.to_bytes(48, "big")
        return b"\xd2" + cbor_encode([protected, {}, payload, sig])


def synthetic_pcrs(label: str = "glassbox-synthetic-image") -> dict[int, bytes]:
    """PCR0, PCR1, PCR2 (measured) and PCR3 (zero), as 48-byte values derived from a label."""
    h = lambda s: hashlib.sha384(f"{label}/{s}".encode()).digest()  # noqa: E731
    return {0: h("image"), 1: h("kernel"), 2: h("app"), 3: bytes(48)}


class FakeNSM:
    """Stands in for the Nitro Secure Module (/dev/nsm) in tests: signs synthetic documents with a test chain."""

    def __init__(self, pcrs: dict[int, bytes] | None = None, pki: TestPKI | None = None, clock=None):
        import time

        self.pki = pki or TestPKI()
        self.pcrs = pcrs or synthetic_pcrs()
        self.clock = clock or time.time
        self.calls: list[dict] = []

    def attest(self, *, user_data: bytes | None, nonce: bytes | None, public_key: bytes | None) -> bytes:
        self.calls.append({"user_data": user_data, "nonce": nonce, "public_key": public_key})
        return self.pki.document(timestamp_ms=int(self.clock() * 1000), pcrs=self.pcrs, public_key=public_key, user_data=user_data, nonce=nonce)
