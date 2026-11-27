"""Client for the Nitro Secure Module, the device an enclave asks for an attestation document.

Protocol (from github.com/aws/aws-nitro-enclaves-nsm-api, src/driver and src/api): open /dev/nsm,
fill a `struct nsm_message { iovec request; iovec response; }`, call
ioctl(fd, _IOWR(0x0A, 0, struct nsm_message), &msg). The request is CBOR
{"Attestation": {"user_data": bstr|null, "nonce": bstr|null, "public_key": bstr|null}}, at most 4096
bytes; the response (at most 12288 bytes) is {"Attestation": {"document": bstr}} or {"Error": "<ErrorCode>"}.
The document is the COSE_Sign1 that crates/attest and lib/attest verify.

NOT TESTED ON REAL HARDWARE. The framing is implemented from the source above; tests use FakeNSM.
"""

from __future__ import annotations

import ctypes
import fcntl
import os
import struct

from glassbox_provenance.nitro import cbor_decode, cbor_encode

NSM_DEVICE = "/dev/nsm"
NSM_REQUEST_MAX = 0x1000
NSM_RESPONSE_MAX = 0x3000
_IOC_READ_WRITE = 3
_MSG_SIZE = 4 * ctypes.sizeof(ctypes.c_void_p)  # two iovecs: (base, len) each
NSM_IOCTL = (_IOC_READ_WRITE << 30) | (_MSG_SIZE << 16) | (0x0A << 8) | 0  # _IOWR(0x0A, 0, struct nsm_message); 0xC0200A00 on 64-bit

# The API bounds the optional fields; refuse early with a clear error instead of an ioctl failure.
MAX_FIELD = 1024


class NSMError(RuntimeError):
    pass


def attestation_request(user_data: bytes | None, nonce: bytes | None, public_key: bytes | None) -> bytes:
    for name, v in (("user_data", user_data), ("nonce", nonce), ("public_key", public_key)):
        if v is not None and len(v) > MAX_FIELD:
            raise NSMError(f"{name} is {len(v)} bytes; the document allows at most {MAX_FIELD}")
    req = cbor_encode({"Attestation": {"user_data": user_data, "nonce": nonce, "public_key": public_key}})
    if len(req) > NSM_REQUEST_MAX:
        raise NSMError("request too large")
    return req


def parse_attestation_response(resp: bytes) -> bytes:
    try:
        v = cbor_decode(resp)
    except (ValueError, UnicodeDecodeError) as e:
        raise NSMError(f"unreadable NSM response: {e}") from None
    if isinstance(v, dict) and "Attestation" in v and isinstance(v["Attestation"], dict) and isinstance(v["Attestation"].get("document"), bytes):
        return v["Attestation"]["document"]
    if isinstance(v, dict) and "Error" in v:
        raise NSMError(f"the Nitro Secure Module returned an error: {v['Error']}")
    raise NSMError("unexpected NSM response")


class NSM:
    """The real thing: /dev/nsm. Only works inside a Nitro enclave."""

    def __init__(self, device: str = NSM_DEVICE):
        self.fd = os.open(device, os.O_RDWR)

    def close(self) -> None:
        os.close(self.fd)

    def attest(self, *, user_data: bytes | None, nonce: bytes | None, public_key: bytes | None) -> bytes:
        req = attestation_request(user_data, nonce, public_key)
        rbuf = ctypes.create_string_buffer(req, len(req))
        obuf = ctypes.create_string_buffer(NSM_RESPONSE_MAX)
        # struct nsm_message: request {base, len}, response {base, len}
        msg = bytearray(struct.pack("@PPPP", ctypes.addressof(rbuf), len(req), ctypes.addressof(obuf), NSM_RESPONSE_MAX))
        try:
            fcntl.ioctl(self.fd, NSM_IOCTL, msg, True)
        except OSError as e:
            raise NSMError(f"NSM ioctl failed: {e}") from None
        _, _, _, out_len = struct.unpack("@PPPP", bytes(msg))
        return parse_attestation_response(obuf.raw[:out_len])
