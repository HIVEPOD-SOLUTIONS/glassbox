"""AWS KMS signing for Python, with the same rules as the Go services (docs/kms.md).

With GLASSBOX_KEY_PROVIDER=aws-kms a role's Ed25519 key lives in KMS (GLASSBOX_<ROLE>_KMS_KEY, an
`ECC_NIST_EDWARDS25519` key used with `ED25519_SHA_512`, message type RAW). The did:key is derived
from the key's public key (kms:GetPublicKey, SPKI), never configured; signatures are plain Ed25519
and verify with `verify_sig`, the Go library and the browser verifier. Local seeds, dev keys and
GLASSBOX_<ROLE>_KEY are refused when the provider is set, and a KMS key variable is refused when it
is not, so a half-configured process never falls back to another key.

KMS signs at most 4096 bytes of RAW message. A longer message is refused here with a clear error,
before any call to KMS; there is no fallback (pre-hashing would make a signature nobody verifies).

boto3 is an optional dependency (`pip install "glassbox-provenance[aws]"`) imported only when the
real client is built; tests inject a fake `KmsClient`.
"""

from __future__ import annotations

import base64
import os
from typing import Mapping, Protocol

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
from cryptography.hazmat.primitives.serialization import load_der_public_key

from .awsregion import aws_region

ENV_PROVIDER = "GLASSBOX_KEY_PROVIDER"
PROVIDER_LOCAL = "local"
PROVIDER_AWS_KMS = "aws-kms"

SPEC_ED25519 = "ECC_NIST_EDWARDS25519"
ALG_ED25519 = "ED25519_SHA_512"
MESSAGE_RAW = "RAW"
USAGE_SIGN_VERIFY = "SIGN_VERIFY"

# KMS accepts a RAW message of at most 4096 bytes.
MAX_RAW_MESSAGE = 4096


class KmsError(RuntimeError):
    """KMS could not be used (configuration, permissions, an unusable key). Never holds key material."""


class MessageTooLarge(ValueError):
    """The message is over KMS's 4096-byte RAW limit. Raised before any call to KMS."""


class KmsClient(Protocol):
    """The two KMS calls a signer needs. Tests inject a fake."""

    def sign(self, key_id: str, message: bytes) -> bytes: ...

    def get_public_key(self, key_id: str) -> Mapping[str, object]:
        """Returns key_spec, key_usage, signing_algorithms (list) and public_key (DER SPKI bytes)."""
        ...


class Boto3KmsClient:
    """KmsClient over boto3. Credentials come from boto3's default chain (IRSA, ECS/EC2 role, ...)."""

    def __init__(self, client=None):
        if client is None:
            try:
                import boto3
                from botocore.config import Config
            except ImportError as e:  # pragma: no cover - exercised by a test that hides boto3
                raise KmsError(
                    f'{ENV_PROVIDER}={PROVIDER_AWS_KMS} needs boto3: pip install "glassbox-provenance[aws]"'
                ) from e
            try:
                client = boto3.client("kms", region_name=aws_region(), config=Config(connect_timeout=5, read_timeout=10, retries={"max_attempts": 3}))
            except Exception as e:  # botocore's NoRegionError and friends, raised when the client is made
                raise KmsError(f"could not create the KMS client: {e}. Set AWS_REGION (or AWS_DEFAULT_REGION)") from e
            if not client.meta.region_name:
                raise KmsError("AWS region is not set: set AWS_REGION (or AWS_DEFAULT_REGION)")
        self._c = client

    def sign(self, key_id: str, message: bytes) -> bytes:
        try:
            out = self._c.sign(KeyId=key_id, Message=message, MessageType=MESSAGE_RAW, SigningAlgorithm=ALG_ED25519)
        except Exception as e:  # botocore ClientError and friends; their text carries no key material
            raise KmsError(f"kms:Sign failed: {e}") from e
        return bytes(out["Signature"])

    def get_public_key(self, key_id: str) -> Mapping[str, object]:
        try:
            out = self._c.get_public_key(KeyId=key_id)
        except Exception as e:
            raise KmsError(f"kms:GetPublicKey failed: {e}") from e
        return {"key_spec": out.get("KeySpec"), "key_usage": out.get("KeyUsage"),
                "signing_algorithms": list(out.get("SigningAlgorithms") or []), "public_key": bytes(out["PublicKey"])}


_default: KmsClient | None = None


def default_client() -> KmsClient:
    global _default
    if _default is None:
        _default = Boto3KmsClient()
    return _default


def set_default_client(c: KmsClient | None) -> None:
    """Replace the process-wide client (tests; None resets it)."""
    global _default
    _default = c


def selected(env: Mapping[str, str] | None = None) -> bool:
    """True if keys come from AWS KMS. An unknown provider is an error, so a typo never selects local keys."""
    env = os.environ if env is None else env
    p = (env.get(ENV_PROVIDER) or "").strip()
    if p in ("", PROVIDER_LOCAL):
        return False
    if p == PROVIDER_AWS_KMS:
        return True
    raise KmsError(f'{ENV_PROVIDER} must be "{PROVIDER_AWS_KMS}" or "{PROVIDER_LOCAL}", got {p!r}')


class KmsSigner:
    """An Ed25519 signer whose private key lives in KMS. Duck-compatible with records.Signer:
    `.did` and `.sign(message) -> "ed25519:<base64>"`."""

    is_remote = True
    max_message = MAX_RAW_MESSAGE

    def __init__(self, client: KmsClient, key_id: str):
        from .records import did_from_pub

        info = client.get_public_key(key_id)
        if info.get("key_spec") != SPEC_ED25519:
            raise KmsError(f"KMS key is {info.get('key_spec')!r}, want {SPEC_ED25519} (an Ed25519 signing key)")
        if info.get("key_usage") != USAGE_SIGN_VERIFY:
            raise KmsError(f"KMS key usage is {info.get('key_usage')!r}, want {USAGE_SIGN_VERIFY}")
        algs = info.get("signing_algorithms") or []
        if ALG_ED25519 not in algs:
            raise KmsError(f"KMS key does not offer {ALG_ED25519} (offers {list(algs)})")
        try:
            pub = load_der_public_key(bytes(info["public_key"]))
        except Exception as e:
            raise KmsError("KMS returned a public key that is not a DER SubjectPublicKeyInfo") from e
        if not isinstance(pub, Ed25519PublicKey):
            raise KmsError("KMS public key is not an Ed25519 key")
        self._client, self._key_id, self._pub = client, key_id, pub
        self.did = did_from_pub(pub.public_bytes_raw())

    def sign(self, message: bytes) -> str:
        if len(message) > MAX_RAW_MESSAGE:
            raise MessageTooLarge(
                f"message is {len(message)} bytes; AWS KMS signs at most {MAX_RAW_MESSAGE} bytes of RAW message. "
                "Shorten the document (keep large payloads out of signed bodies and sign only their hash)."
            )
        sig = self._client.sign(self._key_id, message)
        try:  # a wrong key or a damaged answer is an error, never a bad signature in the wild
            self._pub.verify(sig, message)
        except InvalidSignature as e:
            raise KmsError("KMS returned a signature that does not verify against the key's public key") from e
        return "ed25519:" + base64.b64encode(sig).decode()


def signer_from_env(role: str, env: Mapping[str, str] | None = None, client: KmsClient | None = None) -> KmsSigner | None:
    """The KMS signer for a role, or None when the provider is not aws-kms.

    Raises when the two modes are mixed: a KMS key variable without the provider, or the provider
    together with a local seed (GLASSBOX_<ROLE>_KEY) or GLASSBOX_DEV_KEYS=1.
    """
    env = os.environ if env is None else env
    up = role.upper()
    seed_var, kms_var = f"GLASSBOX_{up}_KEY", f"GLASSBOX_{up}_KMS_KEY"
    if not selected(env):
        if env.get(kms_var):
            raise KmsError(f"{kms_var} is set but {ENV_PROVIDER} is not {PROVIDER_AWS_KMS!r}: refusing to ignore it and fall back to a local key")
        return None
    if env.get("GLASSBOX_DEV_KEYS") == "1":
        raise KmsError(f"GLASSBOX_DEV_KEYS=1 is refused when {ENV_PROVIDER}={PROVIDER_AWS_KMS}: dev keys are public")
    if env.get(seed_var):
        raise KmsError(f"{seed_var} is set but {ENV_PROVIDER}={PROVIDER_AWS_KMS}: remove it, private keys must not be in the environment")
    key_id = (env.get(kms_var) or "").strip()
    if not key_id:
        raise KmsError(f"{ENV_PROVIDER}={PROVIDER_AWS_KMS} but {kms_var} is not set for role {role}")
    return KmsSigner(client or default_client(), key_id)
