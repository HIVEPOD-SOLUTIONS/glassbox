"""The enclave application: an ephemeral key, one attestation per request, and the response a caller turns into a receipt.

Design choices (docs/attestation.md explains the trade-offs):

* The ed25519 key is generated inside the enclave at start-up, from the enclave's own entropy, and
  never leaves it. A new enclave means a new key; there is nothing to rotate or back up.
* ONE attestation document PER REQUEST, with user_data = SHA-256 of the output. This binds each
  output to the measured image and the key on its own, so a receipt stands alone and a compromised
  parent cannot re-attach an old document to a new output (the user_data would not match). The cost
  is one NSM call per request (a hypervisor-signed document, a few milliseconds in AWS's description
  of NSM, UNMEASURED here) and 4 to 6 KB of storage per receipt, which suits a low-volume
  extraction service. For high volume, attest a Merkle root of a batch instead; not implemented.
* The enclave key signs ("glassbox-nitro-receipt-v1", model digest, input hash, output hash), so
  the document attests the key and the key attests the inference, including which input produced it.
* The caller may pass a nonce, which goes into the document's nonce field and proves freshness to
  that caller.
"""

from __future__ import annotations

import base64
import hashlib
import json
from typing import Any

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

from glassbox_provenance.nitro import RECEIPT_DOMAIN
from glassbox_provenance.records import did_from_pub

MAX_REQUEST = 1 << 20  # 1 MiB of JSON
MAX_FIELD_CHARS = 200_000


class BadRequest(ValueError):
    pass


class EnclaveApp:
    def __init__(self, nsm, model, model_digest: str):
        self.nsm, self.model, self.model_digest = nsm, model, model_digest
        self._key = Ed25519PrivateKey.generate()
        self.public_key = self._key.public_key().public_bytes_raw()
        self.enclave_key = did_from_pub(self.public_key)

    def infer(self, req: dict[str, Any]) -> dict[str, Any]:
        system, user = req.get("system"), req.get("user")
        schema = req.get("schema") or {}
        if not isinstance(system, str) or not isinstance(user, str) or not isinstance(schema, dict):
            raise BadRequest("system and user must be strings and schema an object")
        if len(system) + len(user) > MAX_FIELD_CHARS:
            raise BadRequest("input too large")
        nonce = None
        if req.get("nonce") is not None:
            try:
                nonce = bytes.fromhex(req["nonce"])
            except (TypeError, ValueError):
                raise BadRequest("nonce must be hex") from None
            if not 1 <= len(nonce) <= 64:
                raise BadRequest("nonce must be 1 to 64 bytes")

        output = self.model.complete(system, user, schema)
        out_hash_raw = hashlib.sha256(output.encode()).digest()
        input_hash = "sha256:" + hashlib.sha256((system + "\n" + user).encode()).hexdigest()
        output_hash = "sha256:" + out_hash_raw.hex()
        msg = f"{RECEIPT_DOMAIN}\n{self.model_digest}\n{input_hash}\n{output_hash}".encode()
        sig = "ed25519:" + base64.b64encode(self._key.sign(msg)).decode()
        doc = self.nsm.attest(user_data=out_hash_raw, nonce=nonce, public_key=self.public_key)
        return {"output": output, "model_digest": self.model_digest, "prompt_template_version": self.model.prompt_version,
                "input_hash": input_hash, "output_hash": output_hash, "enclave_key": self.enclave_key, "enclave_sig": sig,
                "attestation_b64": base64.b64encode(doc).decode()}

    def handle_frame(self, raw: bytes) -> bytes:
        """One request frame in, one response frame out (JSON). Errors are answered, never raised, so the server keeps running."""
        try:
            if len(raw) > MAX_REQUEST:
                raise BadRequest("request too large")
            req = json.loads(raw)
            if not isinstance(req, dict):
                raise BadRequest("request must be a JSON object")
            if req.get("op") == "health":
                return json.dumps({"ok": True, "enclave_key": self.enclave_key, "model_digest": self.model_digest}).encode()
            return json.dumps({"ok": True, **self.infer(req)}).encode()
        except BadRequest as e:
            return json.dumps({"ok": False, "error": str(e)}).encode()
        except json.JSONDecodeError:
            return json.dumps({"ok": False, "error": "request is not JSON"}).encode()
        except Exception as e:  # noqa: BLE001  (the enclave must keep serving; the parent sees only the class name)
            return json.dumps({"ok": False, "error": f"inference failed: {type(e).__name__}"}).encode()
