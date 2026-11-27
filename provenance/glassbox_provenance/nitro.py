"""AWS Nitro Enclaves attestation, Python side: verify a document and an aws-nitro receipt.

This is the third implementation of the same checks (after crates/attest in Rust and lib/attest in
Go). It exists so the agents can verify what an enclave returned before they publish it, and it is
tested against the same cross-language vectors (lib/testdata/attest-vectors.json). It uses the
`cryptography` package for X.509 and ECDSA; the CBOR reader below is deliberately small and strict.

Everything is a pure function of its arguments (time is a parameter). Failures raise AttestError
with a stable `code` shared with the Go and Rust verifiers. See docs/attestation.md.
"""

from __future__ import annotations

import base64
import hashlib
import struct
from dataclasses import dataclass, field

from cryptography import x509
from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives import hashes
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
from cryptography.hazmat.primitives.asymmetric.utils import encode_dss_signature
from cryptography.x509.oid import ExtensionOID

from .records import pub_from_did

# SHA-256 of the DER of the AWS Nitro Enclaves root (G1), as published by AWS at
# https://docs.aws.amazon.com/enclaves/latest/user/verify-root.html (colons removed).
AWS_ROOT_SHA256 = "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b"
AWS_ROOT_PEM = """-----BEGIN CERTIFICATE-----
MIICETCCAZagAwIBAgIRAPkxdWgbkK/hHUbMtOTn+FYwCgYIKoZIzj0EAwMwSTEL
MAkGA1UEBhMCVVMxDzANBgNVBAoMBkFtYXpvbjEMMAoGA1UECwwDQVdTMRswGQYD
VQQDDBJhd3Mubml0cm8tZW5jbGF2ZXMwHhcNMTkxMDI4MTMyODA1WhcNNDkxMDI4
MTQyODA1WjBJMQswCQYDVQQGEwJVUzEPMA0GA1UECgwGQW1hem9uMQwwCgYDVQQL
DANBV1MxGzAZBgNVBAMMEmF3cy5uaXRyby1lbmNsYXZlczB2MBAGByqGSM49AgEG
BSuBBAAiA2IABPwCVOumCMHzaHDimtqQvkY4MpJzbolL//Zy2YlES1BR5TSksfbb
48C8WBoyt7F2Bw7eEtaaP+ohG2bnUs990d0JX28TcPQXCEPZ3BABIeTPYwEoCWZE
h8l5YoQwTcU/9KNCMEAwDwYDVR0TAQH/BAUwAwEB/zAdBgNVHQ4EFgQUkCW1DdkF
R+eWw5b6cp3PmanfS5YwDgYDVR0PAQH/BAQDAgGGMAoGCCqGSM49BAMDA2kAMGYC
MQCjfy+Rocm9Xue4YnwWmNJVA44fA0P5W2OpYow9OYCVRaEevL8uO1XYru5xtMPW
rfMCMQCi85sWBbJwKKXdS6BptQFuZbT73o/gBh1qUxl/nNr12UO8Yfwr6wPLb+6N
IwLz3/Y=
-----END CERTIFICATE-----"""

MAX_BLOB, MAX_CABUNDLE, MAX_MODULE_ID, MAX_DOCUMENT, PCR_LEN = 1024, 8, 256, 64 * 1024, 48
MAX_FUTURE_SKEW_SECS = 300
RECEIPT_DOMAIN = "glassbox-nitro-receipt-v1"
_KNOWN_CRITICAL = {"2.5.29.19", "2.5.29.15", "2.5.29.14", "2.5.29.35", "2.5.29.37"}


class AttestError(Exception):
    def __init__(self, code: str, detail: str = ""):
        super().__init__(f"{code}: {detail}")
        self.code, self.detail = code, detail


def _fail(code: str, detail: str):
    raise AttestError(code, detail)


def pem_to_der(pem: str) -> bytes:
    lines = pem.strip().splitlines()
    try:
        body = lines[lines.index("-----BEGIN CERTIFICATE-----") + 1 : lines.index("-----END CERTIFICATE-----")]
        return base64.b64decode("".join(l.strip() for l in body), validate=True)
    except (ValueError, base64.binascii.Error):
        raise AttestError("bad_request", "root_pem is not a PEM certificate") from None


def pinned_root_der() -> bytes:
    der = pem_to_der(AWS_ROOT_PEM)
    if hashlib.sha256(der).hexdigest() != AWS_ROOT_SHA256:
        _fail("root_pin_failed", "embedded root does not match the published fingerprint")
    return der


# ---- a small strict CBOR reader ----

class _Nint(int):
    """A CBOR negative integer, kept apart from unsigned ones (no bool/int confusion)."""


def cbor_decode(b: bytes):
    pos = 0

    def take(n: int) -> bytes:
        nonlocal pos
        if n < 0 or pos + n > len(b):
            raise ValueError("truncated")
        s = b[pos : pos + n]
        pos += n
        return s

    def head():
        ib = take(1)[0]
        major, ai = ib >> 5, ib & 31
        if ai < 24:
            return major, ai
        if ai in (24, 25, 26, 27):
            n = 1 << (ai - 24)
            return major, int.from_bytes(take(n), "big")
        raise ValueError("indefinite or reserved length")

    def value(depth: int):
        if depth > 16:
            raise ValueError("nested too deeply")
        major, arg = head()
        if major == 0:
            return arg
        if major == 1:
            return _Nint(-1 - arg)
        if major == 2:
            return take(arg)
        if major == 3:
            return take(arg).decode("utf-8")
        if major == 4:
            if arg > len(b) - pos:
                raise ValueError("truncated")
            return [value(depth + 1) for _ in range(arg)]
        if major == 5:
            if arg * 2 > len(b) - pos:
                raise ValueError("truncated")
            m: dict = {}
            for _ in range(arg):
                k = value(depth + 1)
                if k in m:
                    raise ValueError("duplicate map key")
                m[k] = value(depth + 1)
            return m
        if major == 6:
            return ("tag", arg, value(depth + 1))
        if major == 7 and arg == 22:
            return None
        if major == 7 and arg in (20, 21):
            return arg == 21
        raise ValueError("unsupported simple value or float")

    v = value(0)
    if pos != len(b):
        raise ValueError("trailing bytes")
    return v


# ---- CBOR encoder (just what an NSM request or a synthetic document needs) ----

def _head(major: int, n: int) -> bytes:
    if n < 24:
        return bytes([major << 5 | n])
    if n <= 0xFF:
        return bytes([major << 5 | 24, n])
    if n <= 0xFFFF:
        return bytes([major << 5 | 25]) + struct.pack(">H", n)
    if n <= 0xFFFFFFFF:
        return bytes([major << 5 | 26]) + struct.pack(">I", n)
    return bytes([major << 5 | 27]) + struct.pack(">Q", n)


def cbor_encode(v) -> bytes:
    if v is None:
        return b"\xf6"
    if isinstance(v, bool):
        return b"\xf5" if v else b"\xf4"
    if isinstance(v, int):
        return _head(0, v) if v >= 0 else _head(1, -1 - v)
    if isinstance(v, bytes):
        return _head(2, len(v)) + v
    if isinstance(v, str):
        b = v.encode()
        return _head(3, len(b)) + b
    if isinstance(v, (list, tuple)):
        return _head(4, len(v)) + b"".join(cbor_encode(x) for x in v)
    if isinstance(v, dict):
        return _head(5, len(v)) + b"".join(cbor_encode(k) + cbor_encode(x) for k, x in v.items())
    raise TypeError(type(v))



def _bstr(b: bytes) -> bytes:
    n = len(b)
    if n < 24:
        h = bytes([0x40 | n])
    elif n <= 0xFF:
        h = bytes([0x58, n])
    elif n <= 0xFFFF:
        h = b"\x59" + struct.pack(">H", n)
    else:
        h = b"\x5a" + struct.pack(">I", n)
    return h + b


def sig_structure(protected: bytes, payload: bytes) -> bytes:
    return b"\x84\x6aSignature1" + _bstr(protected) + _bstr(b"") + _bstr(payload)


# ---- the document ----

@dataclass
class Document:
    module_id: str
    timestamp_ms: int
    pcrs: dict
    certificate: bytes
    cabundle: list
    public_key: bytes | None
    user_data: bytes | None
    nonce: bytes | None
    protected: bytes = b""
    payload: bytes = b""
    signature: bytes = b""


def _blob(m: dict, k: str, required: bool):
    v = m.get(k)
    if v is None and not required:
        return None
    if not isinstance(v, bytes):
        _fail("doc_malformed", f"{k} is missing or not a byte string")
    if len(v) > MAX_BLOB:
        _fail("doc_field_size", f"{k} is {len(v)} bytes (at most {MAX_BLOB})")
    return v


def parse_document(b: bytes) -> Document:
    if len(b) > MAX_DOCUMENT:
        _fail("doc_field_size", f"document is {len(b)} bytes (at most {MAX_DOCUMENT})")
    try:
        top = cbor_decode(b)
    except (ValueError, UnicodeDecodeError, RecursionError) as e:
        raise AttestError("cbor_malformed", str(e)) from None
    if isinstance(top, tuple) and top[0] == "tag":
        if top[1] != 18:
            _fail("cose_malformed", f"CBOR tag {top[1]}, want 18 (COSE_Sign1) or none")
        top = top[2]
    if not isinstance(top, list):
        _fail("cose_malformed", "COSE_Sign1 must be a CBOR array")
    if not (len(top) == 4 and isinstance(top[0], bytes) and isinstance(top[1], dict) and isinstance(top[2], bytes) and isinstance(top[3], bytes)):
        _fail("cose_malformed", "COSE_Sign1 must be [protected bstr, unprotected map, payload bstr, signature bstr]")
    protected, _, payload, signature = top
    try:
        hdr = cbor_decode(protected)
    except (ValueError, UnicodeDecodeError, RecursionError) as e:
        raise AttestError("cose_malformed", f"protected header: {e}") from None
    alg = hdr.get(1) if isinstance(hdr, dict) else None
    if not (isinstance(alg, _Nint) and alg == -35):
        _fail("cose_alg", "protected header alg is not ES384 (-35)")
    if len(signature) != 96:
        _fail("cose_malformed", f"signature is {len(signature)} bytes, ES384 needs 96")
    try:
        m = cbor_decode(payload)
    except (ValueError, UnicodeDecodeError, RecursionError) as e:
        raise AttestError("doc_malformed", f"payload: {e}") from None
    if not isinstance(m, dict):
        _fail("doc_malformed", "payload is not a CBOR map")

    module_id = m.get("module_id")
    if not isinstance(module_id, str):
        _fail("doc_malformed", "module_id is missing or not text")
    digest = m.get("digest")
    if not isinstance(digest, str):
        _fail("doc_malformed", "digest is missing or not text")
    ts = m.get("timestamp")
    if not isinstance(ts, int) or isinstance(ts, (bool, _Nint)):
        _fail("doc_malformed", "timestamp is missing or not an unsigned integer")
    pcr_map = m.get("pcrs")
    if not isinstance(pcr_map, dict):
        _fail("doc_malformed", "pcrs is missing or not a map")
    cert = _blob(m, "certificate", True)
    bundle = m.get("cabundle")
    if not isinstance(bundle, list):
        _fail("doc_malformed", "cabundle is missing or not an array")
    pk, ud, nonce = _blob(m, "public_key", False), _blob(m, "user_data", False), _blob(m, "nonce", False)

    if digest != "SHA384":
        _fail("doc_digest", f'digest is "{digest}", want "SHA384"')
    if ts == 0:
        _fail("doc_timestamp", "timestamp is zero")
    if not 1 <= len(pcr_map) <= 32:
        _fail("doc_pcrs", f"{len(pcr_map)} PCRs, want 1 to 32")
    pcrs = {}
    for k, v in pcr_map.items():
        if not (isinstance(k, int) and not isinstance(k, (bool, _Nint)) and isinstance(v, bytes)):
            _fail("doc_pcrs", "a PCR entry is not (uint index, byte string)")
        if k > 31:
            _fail("doc_pcrs", f"PCR index {k} is above 31")
        if len(v) != PCR_LEN:
            _fail("doc_pcrs", f"PCR{k} is {len(v)} bytes, want {PCR_LEN}")
        pcrs[k] = v
    if not module_id or len(module_id) > MAX_MODULE_ID:
        _fail("doc_field_size", "module_id is empty or too long")
    if not 1 <= len(bundle) <= MAX_CABUNDLE:
        _fail("doc_field_size", f"cabundle has {len(bundle)} certificates, want 1 to {MAX_CABUNDLE}")
    for c in bundle:
        if not isinstance(c, bytes):
            _fail("doc_malformed", "a cabundle entry is not a byte string")
        if not 1 <= len(c) <= MAX_BLOB:
            _fail("doc_field_size", f"a cabundle certificate is {len(c)} bytes (1 to {MAX_BLOB})")
    if not cert:
        _fail("doc_field_size", "certificate is empty")
    return Document(module_id, ts, pcrs, cert, list(bundle), pk, ud, nonce, protected, payload, signature)


# ---- the certificate chain ----

def _label(i: int, n: int) -> str:
    return "root certificate" if i == 0 else "leaf certificate" if i == n - 1 else f"intermediate certificate {i}"


def _parse_cert(der: bytes, what: str):
    try:
        c = x509.load_der_x509_certificate(der)
        pub = c.public_key()
    except Exception as e:  # noqa: BLE001  (any parse failure is a cert_parse)
        raise AttestError("cert_parse", f"{what}: {e}") from None
    if not (isinstance(pub, ec.EllipticCurvePublicKey) and pub.curve.name == "secp384r1"):
        _fail("chain_alg", f"{what}: public key is not ECDSA P-384")
    if c.signature_algorithm_oid.dotted_string != "1.2.840.10045.4.3.3":
        _fail("chain_alg", f"{what}: signature algorithm is not ecdsa-with-SHA384")
    return c, pub


def verify_chain(roots: list, cabundle: list, leaf: bytes, now: int):
    """Validate [root] + cabundle[1:] + [leaf] against the trusted roots (DER) at Unix time `now`; return the leaf key."""
    ders = list(cabundle) + [leaf]
    n = len(ders)
    parsed = [_parse_cert(d, _label(i, n)) for i, d in enumerate(ders)]
    if ders[0] not in roots:
        _fail("chain_root_mismatch", "the document's first CA certificate is not the pinned AWS Nitro root")
    for i, (c, _) in enumerate(parsed):
        what = _label(i, n)
        if now < int(c.not_valid_before_utc.timestamp()):
            _fail("chain_not_yet_valid", f"{what} is not valid yet")
        if now > int(c.not_valid_after_utc.timestamp()):
            _fail("chain_expired", f"{what} has expired")
        bc = ku = None
        for e in c.extensions:
            if e.critical and e.oid.dotted_string not in _KNOWN_CRITICAL:
                _fail("chain_critical_extension", f"{what} has an unknown critical extension {e.oid.dotted_string}")
            if e.oid == ExtensionOID.BASIC_CONSTRAINTS:
                bc = e.value
            elif e.oid == ExtensionOID.KEY_USAGE:
                ku = e.value
        if i < n - 1:
            if bc is None:
                _fail("chain_not_ca", f"{what} has no basicConstraints")
            if not bc.ca:
                _fail("chain_not_ca", f"{what} is not a CA")
            if ku is not None and not ku.key_cert_sign:
                _fail("chain_key_usage", f"{what} may not sign certificates")
            if bc.path_length is not None and n - 2 - i > bc.path_length:
                _fail("chain_path_len", f"{what} allows {bc.path_length} CAs below it, the chain has {n - 2 - i}")
        else:
            if bc is not None and bc.ca:
                _fail("chain_not_ca", "leaf certificate is a CA (it must be an end-entity certificate)")
            if ku is not None and not ku.digital_signature:
                _fail("chain_key_usage", "leaf certificate may not make digital signatures")
        if i > 0:
            try:
                parsed[i - 1][1].verify(c.signature, c.tbs_certificate_bytes, ec.ECDSA(hashes.SHA384()))
            except InvalidSignature:
                _fail("chain_signature", f"{what} is not signed by the certificate above it")
    return parsed[-1][1]


# ---- verifying a document, a policy and a receipt ----

def _is_hex96(v) -> bool:
    return isinstance(v, str) and len(v) == 96 and all(ch in "0123456789abcdef" for ch in v)


def receipt_message(r: dict) -> bytes:
    return f"{RECEIPT_DOMAIN}\n{r['model_digest']}\n{r['input_hash']}\n{r['output_hash']}".encode()


def verify_attestation(document: bytes, *, now: int, policy: dict | None = None, receipt: dict | None = None,
                       expect: dict | None = None, root_pem: str | None = None) -> dict:
    """Verify a COSE attestation document. Returns a summary of what was established; raises AttestError.

    Order of checks (the same in Go and Rust): structure, chain, COSE signature, timestamp, policy, receipt, expectations.
    """
    doc = parse_document(document)
    root = pem_to_der(root_pem) if root_pem else pinned_root_der()
    leaf_key = verify_chain([root], doc.cabundle, doc.certificate, now)
    r, s = int.from_bytes(doc.signature[:48], "big"), int.from_bytes(doc.signature[48:], "big")
    if r == 0 or s == 0:
        _fail("cose_signature_invalid", "malformed signature")
    try:
        leaf_key.verify(encode_dss_signature(r, s), sig_structure(doc.protected, doc.payload), ec.ECDSA(hashes.SHA384()))
    except InvalidSignature:
        _fail("cose_signature_invalid", "the document is not signed by its leaf certificate") 
    if doc.timestamp_ms > (now + MAX_FUTURE_SKEW_SECS) * 1000:
        _fail("timestamp_future", "the document is dated in the future")
    if policy is not None:
        _check_policy(policy, doc, now)
    if receipt is not None:
        _check_receipt(receipt, document, doc)
    if expect is not None:
        for key, have, code in (("user_data_hex", doc.user_data, "user_data_mismatch"), ("public_key_hex", doc.public_key, "public_key_mismatch"),
                                ("nonce_hex", doc.nonce, "nonce_mismatch")):
            if expect.get(key) is not None and (have is None or have.hex() != expect[key]):
                _fail(code, f"the document's {key[:-4]} is not the expected value")
    return {"module_id": doc.module_id, "timestamp_ms": doc.timestamp_ms, "pcrs": {str(k): v.hex() for k, v in sorted(doc.pcrs.items())},
            "public_key_hex": doc.public_key.hex() if doc.public_key is not None else None,
            "user_data_hex": doc.user_data.hex() if doc.user_data is not None else None,
            "nonce_hex": doc.nonce.hex() if doc.nonce is not None else None,
            "document_digest": "sha256:" + hashlib.sha256(document).hexdigest(), "root_sha256": hashlib.sha256(root).hexdigest(),
            "chain_checked": True, "policy_checked": policy is not None, "receipt_checked": receipt is not None}


def _check_policy(p: dict, d: Document, now: int) -> None:
    if p.get("type") != "aws-nitro":
        _fail("policy_type", f'attestation policy type {p.get("type")!r} is not supported')
    if not isinstance(p.get("max_age_seconds"), int) or p["max_age_seconds"] < 1:
        _fail("policy_invalid", "max_age_seconds must be at least 1")
    want = [(0, p.get("pcr0")), (1, p.get("pcr1")), (2, p.get("pcr2"))] + ([(8, p["pcr8"])] if p.get("pcr8") is not None else [])
    for i, v in want:
        if not _is_hex96(v):
            _fail("policy_invalid", f"policy pcr{i} must be 96 lowercase hex characters")
    for i, v in want:
        if v.strip("0") == "":
            _fail("policy_invalid", f"policy pcr{i} is all zeros (a debug-mode enclave reports zero PCRs and proves nothing)")
    for i, v in want:
        if i not in d.pcrs:
            _fail("pcr_missing", f"the document has no PCR{i}")
        if d.pcrs[i].hex() != v:
            _fail("pcr_mismatch", f"PCR{i} is not the value the manifest allows")
    if now * 1000 - d.timestamp_ms > p["max_age_seconds"] * 1000:
        _fail("stale", "the attestation document is older than the manifest allows")


def _check_receipt(r: dict, doc_bytes: bytes, d: Document) -> None:
    a = r.get("attestation") or {}
    if a.get("type") != "aws-nitro":
        _fail("receipt_type", "receipt attestation type is not aws-nitro")
    if a.get("digest") != "sha256:" + hashlib.sha256(doc_bytes).hexdigest():
        _fail("receipt_digest_mismatch", "the receipt names a different attestation document")
    echo = [(0, a.get("pcr0")), (1, a.get("pcr1")), (2, a.get("pcr2"))] + ([(8, a["pcr8"])] if a.get("pcr8") is not None else [])
    for i, v in echo:
        if i not in d.pcrs or d.pcrs[i].hex() != v:
            _fail("receipt_pcr_mismatch", f"the receipt's pcr{i} is not the document's")
    oh = r.get("output_hash", "")
    try:
        ud = bytes.fromhex(oh[7:]) if oh.startswith("sha256:") and oh[7:] == oh[7:].lower() else b""
    except ValueError:
        ud = b""
    if len(ud) != 32:
        _fail("receipt_invalid", "output_hash must be sha256:<64 hex>")
    if d.user_data is None or d.user_data != ud:
        _fail("user_data_mismatch", "the attested user_data is not this receipt's output hash")
    try:
        pk = pub_from_did(a.get("enclave_key", ""))
    except ValueError:
        _fail("receipt_invalid", "enclave_key must be an ed25519 did:key")
    if d.public_key is None or d.public_key != pk:
        _fail("public_key_mismatch", "the attested public key is not the receipt's enclave key")
    sig = a.get("enclave_sig", "")
    try:
        if not sig.startswith("ed25519:"):
            raise ValueError
        Ed25519PublicKey.from_public_bytes(pk).verify(base64.b64decode(sig[8:], validate=True), receipt_message(r))
    except (ValueError, InvalidSignature, base64.binascii.Error):
        _fail("enclave_sig_invalid", "the enclave's signature over the inference does not verify")
