"""Where the agents get their credentials: the internal token and the agents' Biscuit bearer tokens.

Development (default): the internal token is INTERNAL_TOKEN; an agent's token is
GLASSBOX_<ROLE>_TOKEN if set, else its entry in the seed file (secrets/seed.json, written by the seed
command). Nothing changes for local use.

Production (GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager): every credential comes from AWS Secrets
Manager, as in the Go services. The internal token is the secret named by INTERNAL_TOKEN_SECRET_ID; an
agent's bearer token is the secret named by GLASSBOX_<ROLE>_TOKEN_SECRET_ID (for example
GLASSBOX_INTAKE_TOKEN_SECRET_ID). With the provider set, plaintext values (INTERNAL_TOKEN,
GLASSBOX_<ROLE>_TOKEN) and the seed file are refused, not ignored, and a missing secret id is an error
naming the variable. Bearer tokens are credentials: they are never logged or put in an error message.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
from typing import Mapping

from glassbox_provenance import secretstore
from glassbox_provenance.secretstore import Secret, SecretsError

from .gateway import GatewayClient


def internal_token(env: Mapping[str, str] | None = None, client: secretstore.SecretsClient | None = None, default: str = "") -> Secret:
    """INTERNAL_TOKEN (environment, or Secrets Manager with the provider set)."""
    return secretstore.resolve("INTERNAL_TOKEN", env, client, required=False, default=default)


def agent_token(role: str, env: Mapping[str, str] | None = None, client: secretstore.SecretsClient | None = None,
                seed: Mapping[str, Mapping[str, str]] | None = None) -> Secret:
    """The Biscuit token for an agent role (intake, payout, support, payout_reader).

    Provider off: GLASSBOX_<ROLE>_TOKEN, else seed[role]["token"] (the caller passes the parsed seed
    file, see load_seed). Provider on: the secret named by GLASSBOX_<ROLE>_TOKEN_SECRET_ID; the seed
    file is refused (SEED_FILE set) and so is a plaintext token.
    """
    env = os.environ if env is None else env
    name = f"GLASSBOX_{role.upper()}_TOKEN"
    if secretstore.selected(env):
        if env.get("SEED_FILE"):
            raise SecretsError(f"SEED_FILE is set but {secretstore.ENV_PROVIDER}={secretstore.PROVIDER_AWS}: agent tokens come from Secrets Manager ({name}_SECRET_ID), not a file")
        return secretstore.resolve(name, env, client, required=True)
    sec = secretstore.resolve(name, env)
    if sec.value():
        return sec
    if seed and role in seed and seed[role].get("token"):
        return Secret(name, seed[role]["token"])
    raise SecretsError(f"no token for the {role} agent: set {name} or provide the seed file")


def load_seed(env: Mapping[str, str] | None = None) -> dict | None:
    """The parsed seed file for development, or None when the Secrets Manager provider is on (the file
    is then not read at all)."""
    env = os.environ if env is None else env
    if secretstore.selected(env):
        return None
    path = Path(env.get("SEED_FILE", "secrets/seed.json"))
    return json.loads(path.read_text()) if path.exists() else None


def gateway_client(role: str, base_url: str | None = None, env: Mapping[str, str] | None = None,
                   client: secretstore.SecretsClient | None = None, seed: Mapping[str, Mapping[str, str]] | None = None) -> GatewayClient:
    """A GatewayClient for an agent role whose token can rotate when it lives in Secrets Manager."""
    return GatewayClient(agent_token(role, env, client, seed), base_url)
