"""Shared secrets from AWS Secrets Manager, with the same rules as the Go `lib/secrets` package.

GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager makes every secret come from Secrets Manager: a secret
read as NAME is the secret whose id is in NAME_SECRET_ID. A plaintext NAME in the environment is
refused (not ignored) and a missing NAME_SECRET_ID is an error naming the variable. Without the
provider NAME_SECRET_ID is refused the other way, so the two modes never mix. Values are never put
in an error or a log line.

A `Secret` caches its value (default 5 minutes) and can be refreshed once, rate limited, when an
authentication with it fails, so a rotated token is picked up without a restart.

boto3 is an optional dependency (`pip install "glassbox-provenance[aws]"`), imported only when the
real client is built; tests inject a fake `SecretsClient`.
"""

from __future__ import annotations

import logging
import os
import threading
import time
from typing import Callable, Mapping, Protocol

from .awsregion import aws_region

ENV_PROVIDER = "GLASSBOX_SECRETS_PROVIDER"
PROVIDER_LOCAL = "local"
PROVIDER_AWS = "aws-secretsmanager"
ID_SUFFIX = "_SECRET_ID"

log = logging.getLogger("glassbox.secrets")


class SecretsError(RuntimeError):
    """A secret could not be resolved. The message names variables and ids, never values."""


class SecretsClient(Protocol):
    def get_secret_string(self, secret_id: str) -> str: ...


class Boto3SecretsClient:
    """SecretsClient over boto3 (default credential chain: IRSA, ECS/EC2 role, ...)."""

    def __init__(self, client=None):
        if client is None:
            try:
                import boto3
                from botocore.config import Config
            except ImportError as e:  # pragma: no cover
                raise SecretsError(f'{ENV_PROVIDER}={PROVIDER_AWS} needs boto3: pip install "glassbox-provenance[aws]"') from e
            try:
                client = boto3.client("secretsmanager", region_name=aws_region(), config=Config(connect_timeout=5, read_timeout=10, retries={"max_attempts": 3}))
            except Exception as e:  # botocore's NoRegionError and friends, raised when the client is made
                raise SecretsError(f"could not create the Secrets Manager client: {e}. Set AWS_REGION (or AWS_DEFAULT_REGION)") from e
            if not client.meta.region_name:
                raise SecretsError("AWS region is not set: set AWS_REGION (or AWS_DEFAULT_REGION)")
        self._c = client

    def get_secret_string(self, secret_id: str) -> str:
        try:
            out = self._c.get_secret_value(SecretId=secret_id)  # AWSCURRENT unless a stage is given
        except Exception as e:
            raise SecretsError(f"secretsmanager:GetSecretValue failed for {secret_id}: {e}") from e
        v = out.get("SecretString")
        if v is None:
            raise SecretsError(f"secret {secret_id} has no string value (binary secrets are not supported)")
        return v


_default: SecretsClient | None = None


def default_client() -> SecretsClient:
    global _default
    if _default is None:
        _default = Boto3SecretsClient()
    return _default


def set_default_client(c: SecretsClient | None) -> None:
    """Replace the process-wide client (tests; None resets it)."""
    global _default
    _default = c


def selected(env: Mapping[str, str] | None = None) -> bool:
    env = os.environ if env is None else env
    p = (env.get(ENV_PROVIDER) or "").strip()
    if p in ("", PROVIDER_LOCAL):
        return False
    if p == PROVIDER_AWS:
        return True
    raise SecretsError(f'{ENV_PROVIDER} must be "{PROVIDER_AWS}" or "{PROVIDER_LOCAL}", got {p!r}')


class Secret:
    """A secret's value. `value()` never blocks on the network except when the cache is older than
    `ttl` seconds, in which case it refreshes once (keeping the old value if that fails)."""

    def __init__(self, name: str, value: str = "", *, secret_id: str = "", client: SecretsClient | None = None,
                 conv: Callable[[str], str] | None = None, ttl: float = 300, min_fail_interval: float = 10,
                 clock: Callable[[], float] = time.monotonic):
        self.name, self.secret_id, self._client, self._conv = name, secret_id, client, conv or _plain
        self._val, self._ttl, self._min_fail, self._clock = value, ttl, min_fail_interval, clock
        self._fetched = clock()
        self._last_fail: float | None = None
        self._lock = threading.Lock()
        if client is not None:
            self.refresh()  # startup: must succeed

    @property
    def refreshable(self) -> bool:
        return self._client is not None

    def value(self) -> str:
        if self.refreshable and self._clock() - self._fetched > self._ttl:
            try:
                self.refresh()
            except SecretsError as e:
                log.warning("secrets: %s (keeping the previous value)", e)
                self._fetched = self._clock()  # do not retry on every call during an outage
        return self._val

    def refresh(self) -> None:
        if not self.refreshable:
            return
        raw = self._client.get_secret_string(self.secret_id)  # type: ignore[union-attr]
        try:
            v = self._conv(raw)
        except SecretsError as e:
            raise SecretsError(f"{self.name} (secret {self.secret_id}): {e}") from None
        self._val, self._fetched = v, self._clock()

    def refresh_on_failure(self) -> bool:
        """For when an authentication with the cached value failed (the secret may have rotated).
        At most one refresh per minimum interval; returns whether the value changed."""
        if not self.refreshable:
            return False
        with self._lock:
            now = self._clock()
            if self._last_fail is not None and now - self._last_fail < self._min_fail:
                return False
            self._last_fail, old = now, self._val
            try:
                self.refresh()
            except SecretsError as e:
                log.warning("secrets: %s", e)
                return False
            return self._val != old


def _plain(raw: str) -> str:
    v = raw.strip()
    if not v:
        raise SecretsError("the secret is empty")
    return v


def resolve(name: str, env: Mapping[str, str] | None = None, client: SecretsClient | None = None, *, required: bool = True,
            default: str = "") -> Secret:
    """Resolve secret `name`.

    No provider: the value of environment variable `name` (or `default` when unset; `required` is
    the caller's check, as it always was). Provider aws-secretsmanager: the secret named by
    `name`_SECRET_ID; a plaintext `name` is refused and a missing id is an error naming the variable
    (unless required=False, which yields an empty secret).
    """
    env = os.environ if env is None else env
    id_var = name + ID_SUFFIX
    sid = (env.get(id_var) or "").strip()
    if not selected(env):
        if sid:
            raise SecretsError(f"{id_var} is set but {ENV_PROVIDER} is not {PROVIDER_AWS!r}: refusing to ignore it and fall back to the environment")
        return Secret(name, env.get(name) or default)
    if env.get(name):
        raise SecretsError(f"{name} is set but {ENV_PROVIDER}={PROVIDER_AWS}: remove it, secrets must not be in the environment (set {id_var} instead)")
    if not sid:
        if not required:
            return Secret(name, "")
        raise SecretsError(f"{ENV_PROVIDER}={PROVIDER_AWS} but {id_var} is not set for {name}")
    ttl = float(env.get("GLASSBOX_SECRETS_TTL_SECONDS") or 300)
    return Secret(name, secret_id=sid, client=client or default_client(), ttl=ttl)
