"""In-memory stand-ins for AWS KMS and Secrets Manager. Nothing here, or in any test that uses it,
calls AWS."""

from __future__ import annotations

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat

from glassbox_provenance import kms


class FakeKms:
    """Follows KMS's documented rules: key spec vs algorithm vs message type, the 4096-byte RAW limit."""

    def __init__(self):
        self.keys: dict[str, tuple[Ed25519PrivateKey, str, str]] = {}
        self.calls: dict[str, int] = {"sign": 0, "get_public_key": 0}
        self.max_seen = 0

    def add_ed25519(self, key_id: str, spec: str = kms.SPEC_ED25519, usage: str = kms.USAGE_SIGN_VERIFY) -> Ed25519PrivateKey:
        k = Ed25519PrivateKey.generate()
        self.keys[key_id] = (k, spec, usage)
        return k

    def get_public_key(self, key_id):
        self.calls["get_public_key"] += 1
        if key_id not in self.keys:
            raise kms.KmsError("NotFoundException")
        k, spec, usage = self.keys[key_id]
        return {"key_spec": spec, "key_usage": usage, "signing_algorithms": [kms.ALG_ED25519],
                "public_key": k.public_key().public_bytes(Encoding.DER, PublicFormat.SubjectPublicKeyInfo)}

    def sign(self, key_id, message):
        self.calls["sign"] += 1
        self.max_seen = max(self.max_seen, len(message))
        if len(message) > kms.MAX_RAW_MESSAGE:
            raise kms.KmsError("ValidationException: message too long")
        return self.keys[key_id][0].sign(message)


class FakeSecrets:
    def __init__(self):
        self.values: dict[str, str] = {}
        self.calls: dict[str, int] = {}
        self.error: Exception | None = None

    def get_secret_string(self, secret_id):
        self.calls[secret_id] = self.calls.get(secret_id, 0) + 1
        if self.error:
            raise self.error
        if secret_id not in self.values:
            raise __import__("glassbox_provenance.secretstore", fromlist=["x"]).SecretsError(f"ResourceNotFoundException {secret_id}")
        return self.values[secret_id]
