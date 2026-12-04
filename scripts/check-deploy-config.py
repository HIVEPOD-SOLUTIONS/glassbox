#!/usr/bin/env python3
"""Is this rendered Glassbox deployment ready to go live?

Reads a rendered manifest (`kubectl kustomize infra/k8s`) from a file or stdin and, optionally, extra
KEY=VALUE env files (for example the file you would pass to `kubectl create secret generic --from-env-file`,
which is NOT in the render). It renders nothing, touches no network and never prints a secret value.

    kubectl kustomize infra/k8s | scripts/check-deploy-config.py -
    scripts/check-deploy-config.py rendered.yaml prod.env

Output is a table of PASS / FAIL / WARN. Exit code 1 if any check FAILs, else 0 (2 on a usage or parse error).
WARN means "allowed by the code, but not what a production deployment normally wants". The rules mirror the
startup checks in services/api, services/gateway and lib (see docs/deploy-checklist.md); this tool is advisory
and the services remain the authority: a clean run here is not proof that they start.
"""
from __future__ import annotations

import base64
import re
import sys
from dataclasses import dataclass, field
from urllib.parse import urlparse

import yaml

PASS, FAIL, WARN = "PASS", "FAIL", "WARN"

PLACEHOLDERS = ["example.org", "<ACCOUNT_ID>", "<region>", "REPLACE", "XXXXXX", "<did>"]

# Variables whose plaintext form is refused once GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager.
CORE_SECRETS = ["INTERNAL_TOKEN", "STAFF_TOKEN", "DATABASE_URL", "PAYOUT_TOKEN"]
MAINNET_CHAIN_ID = "me-chain"

# KMS key identifiers every deployment with GLASSBOX_KEY_PROVIDER=aws-kms needs (config.yaml block, docs/kms.md).
KMS_CORE = [
    "AWS_REGION",
    "GLASSBOX_LOG_KMS_KEY", "GLASSBOX_API_KMS_KEY", "GLASSBOX_RULES_KMS_KEY", "GLASSBOX_GATEWAY_KMS_KEY",
    "GLASSBOX_ANCHOR_KMS_KEY", "GLASSBOX_PAYOUT_KMS_KEY",
    "GLASSBOX_CHARITY_KMS_KEY", "GLASSBOX_CHARITY_SEED_CIPHERTEXT",
    "GLASSBOX_VAULT_KMS_KEY", "GLASSBOX_VAULT_KEY_CIPHERTEXT",
]
KMS_ME = ["ME_OPERATOR_KMS_KEY", "ME_AGENT_KMS_KEY"]  # needed when ANCHOR_CHAIN=me or PAYOUT_RAIL=me
LOG_IDENTITY = ["LOG_ALLOWED_SIGNERS", "LOG_SIGNER_DID", "CHARITY_DID"]
ME_CHAIN_VARS = ["ME_REST_URL", "ME_CHAIN_ID", "ME_BECH32_PREFIX", "ME_FEE_DENOM", "ME_FEE_AMOUNT", "ME_GAS_LIMIT"]
MOBILE_RAILS = ("mpesa", "mtn-momo", "flutterwave", "paystack")


@dataclass
class Result:
    """One row of the report."""
    status: str
    check: str
    detail: str = ""


@dataclass
class Env:
    """The merged environment of the deployment: name -> (value, source). Source is
    'config' (ConfigMap or container env), 'secret' (Secret manifest) or 'file' (extra env file).
    Values of 'secret' and 'file' sources are never printed."""
    vars: dict = field(default_factory=dict)

    def put(self, name: str, value, source: str) -> None:
        """Add a variable; the first source wins so a ConfigMap is not silently overridden by a later copy."""
        self.vars.setdefault(name, (str(value), source))

    def get(self, name: str, default: str = "") -> str:
        """Stripped value of a variable, or `default`."""
        v = self.vars.get(name)
        return v[0].strip() if v else default

    def has(self, name: str) -> bool:
        """True when the variable is present with a non-empty value."""
        return bool(self.get(name))

    def plaintext(self, name: str):
        """Value only when it came from a Secret manifest or env file (a plaintext credential), else None."""
        v = self.vars.get(name)
        return v[0].strip() if v and v[1] in ("secret", "file") and v[0].strip() else None

    def has_cred(self, name: str) -> bool:
        """A credential is supplied either as NAME or as NAME_SECRET_ID."""
        return self.has(name) or self.has(name + "_SECRET_ID")


# ---- loading -----------------------------------------------------------------------------------------

def load_docs(text: str) -> list:
    """Parse a multi-document YAML stream into the list of non-empty mapping documents."""
    return [d for d in yaml.safe_load_all(text) if isinstance(d, dict)]


def parse_env_file(text: str) -> dict:
    """Parse KEY=VALUE lines (comments and blank lines ignored, optional `export `, quotes stripped)."""
    out = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        line = re.sub(r"^export\s+", "", line)
        if "=" not in line:
            continue
        k, v = line.split("=", 1)
        v = v.strip()
        if len(v) >= 2 and v[0] == v[-1] and v[0] in "\"'":
            v = v[1:-1]
        out[k.strip()] = v
    return out


def pod_spec(d: dict) -> dict:
    """The pod spec of a workload document (CronJob nested one level deeper)."""
    spec = d.get("spec") or {}
    if d.get("kind") == "CronJob":
        spec = (spec.get("jobTemplate") or {}).get("spec") or {}
    return (spec.get("template") or {}).get("spec") or {}


def containers(d: dict) -> list:
    """Containers and init containers of a workload."""
    ps = pod_spec(d)
    return list(ps.get("containers") or []) + list(ps.get("initContainers") or [])


def of_kind(docs: list, kind: str) -> list:
    """All documents of one kind."""
    return [d for d in docs if d.get("kind") == kind]


def name_of(d: dict) -> str:
    """kind/name of a document, for locations in messages."""
    return f"{d.get('kind')}/{(d.get('metadata') or {}).get('name', '?')}"


def chainsync_only_configmaps(docs: list) -> set:
    """Names of ConfigMaps that only the chainsync workload reads (chainsync-config): they are not part of the shared
    service environment, so e.g. its aws-kms setting must not mask a missing one in the main ConfigMap."""
    users = {}
    for d in docs:
        if d.get("kind") in ("Deployment", "StatefulSet"):
            for c in containers(d):
                for ef in c.get("envFrom") or []:
                    cm = (ef.get("configMapRef") or {}).get("name")
                    if cm:
                        users.setdefault(cm, set()).add(d["metadata"]["name"])
    return {cm for cm, u in users.items() if u == {"chainsync"}}


def build_env(docs: list, files: list, skip_configmaps: set = frozenset()) -> Env:
    """Merge ConfigMap data, Secret data, container `env` entries and extra env files into one Env
    (ConfigMaps in `skip_configmaps` are left out)."""
    env = Env()
    for d in docs:
        kind = d.get("kind")
        if kind == "ConfigMap":
            if (d.get("metadata") or {}).get("name") in skip_configmaps:
                continue
            for k, v in (d.get("data") or {}).items():
                env.put(k, v, "config")
        elif kind == "Secret":
            for k, v in (d.get("stringData") or {}).items():
                env.put(k, v, "secret")
            for k, v in (d.get("data") or {}).items():
                try:
                    env.put(k, base64.b64decode(v).decode(errors="replace"), "secret")
                except Exception:
                    env.put(k, "", "secret")
        elif kind in ("Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"):
            for c in containers(d):
                for e in c.get("env") or []:
                    if "value" in e:
                        env.put(e["name"], e["value"], "config")
    for f in files:
        for k, v in f.items():
            env.put(k, v, "file")
    return env


def rails(env: Env) -> list:
    """PAYOUT_RAIL as a list (one rail or a comma list)."""
    return [r.strip() for r in env.get("PAYOUT_RAIL").split(",") if r.strip()]


# ---- checks ------------------------------------------------------------------------------------------

def walk_strings(node, path=""):
    """Yield (path, string) for every string leaf in a nested structure."""
    if isinstance(node, dict):
        for k, v in node.items():
            yield from walk_strings(v, f"{path}.{k}" if path else str(k))
    elif isinstance(node, list):
        for i, v in enumerate(node):
            yield from walk_strings(v, f"{path}[{i}]")
    elif isinstance(node, str):
        yield path, node


def check_placeholders(docs: list, files: list) -> list:
    """FAIL for each template placeholder still present in the manifest or env files (location only, never the value)."""
    found = {p: [] for p in PLACEHOLDERS}
    for d in docs:
        for path, s in walk_strings(d):
            for p in PLACEHOLDERS:
                if p in s:
                    found[p].append(f"{name_of(d)} {path}")
    for i, f in enumerate(files):
        for k, v in f.items():
            for p in PLACEHOLDERS:
                if p in v:
                    found[p].append(f"envfile#{i + 1} {k}")
    out = []
    for p, locs in found.items():
        if locs:
            shown = "; ".join(locs[:3]) + (f"; ... +{len(locs) - 3} more" if len(locs) > 3 else "")
            out.append(Result(FAIL, f"placeholder {p}", f"{len(locs)} place(s): {shown}"))
        else:
            out.append(Result(PASS, f"placeholder {p}", "none left"))
    return out


def check_dev_keys(env: Env) -> list:
    """GLASSBOX_DEV_KEYS (public, role-derived keys) must not be set in a real deployment."""
    v = env.get("GLASSBOX_DEV_KEYS")
    if v and v != "0":
        return [Result(FAIL, "GLASSBOX_DEV_KEYS", "set: dev keys are public and also relax the PAYOUT_TOKEN and DONATION_MODE checks")]
    return [Result(PASS, "GLASSBOX_DEV_KEYS", "not set")]


def check_staff_auth(env: Env) -> list:
    """STAFF_AUTH must be passkey (or both) with a real https WEBAUTHN_ORIGINS and a matching WEBAUTHN_RP_ID."""
    mode = env.get("STAFF_AUTH").lower() or "token"
    if mode == "token":
        return [Result(FAIL, "STAFF_AUTH", "token (the default): a shared token cannot tell two staff apart, which breaks every two-person rule; use passkey")]
    if mode not in ("passkey", "both"):
        return [Result(FAIL, "STAFF_AUTH", f"{mode!r} is not token, passkey or both")]
    out = [Result(PASS, "STAFF_AUTH", "passkey") if mode == "passkey"
           else Result(WARN, "STAFF_AUTH", "both: the shared staff token still works; passkey alone is stricter")]
    rp = env.get("WEBAUTHN_RP_ID")
    origins = [o.strip() for o in env.get("WEBAUTHN_ORIGINS").split(",") if o.strip()]
    if not rp or not origins:
        out.append(Result(FAIL, "WEBAUTHN_RP_ID / ORIGINS", "both are required with passkeys and have no default"))
        return out
    if any(p in rp for p in PLACEHOLDERS) or any(p in o for o in origins for p in PLACEHOLDERS):
        out.append(Result(FAIL, "WEBAUTHN_RP_ID / ORIGINS", "still a placeholder host"))
        return out
    bad = []
    for o in origins:
        u = urlparse(o)
        local_http = u.scheme == "http" and u.hostname in ("localhost", "127.0.0.1")
        if not (u.scheme == "https" or local_http) or o.endswith("/"):
            bad.append(o + " (must be https, no trailing slash)")
        elif not (u.hostname == rp or (u.hostname or "").endswith("." + rp)):
            bad.append(o + " (host is not the RP ID or a subdomain of it)")
    out.append(Result(FAIL, "WEBAUTHN_ORIGINS", "; ".join(bad)) if bad else Result(PASS, "WEBAUTHN_RP_ID / ORIGINS", f"{rp}, {len(origins)} origin(s)"))
    return out


def check_secrets_provider(env: Env) -> list:
    """With aws-secretsmanager: the four *_SECRET_ID are set and no plaintext credential is supplied; without it, no *_SECRET_ID."""
    prov = env.get("GLASSBOX_SECRETS_PROVIDER")
    ids = sorted(k for k in env.vars if k.endswith("_SECRET_ID") and env.has(k))
    if prov == "aws-secretsmanager":
        out = []
        missing = [n + "_SECRET_ID" for n in CORE_SECRETS if not env.has(n + "_SECRET_ID")]
        out.append(Result(FAIL, "secret ids", "missing " + ", ".join(missing)) if missing
                   else Result(PASS, "secret ids", "INTERNAL_TOKEN, STAFF_TOKEN, DATABASE_URL, PAYOUT_TOKEN"))
        plain = [n for n in CORE_SECRETS + ["DONATION_TOKEN", "VALKEY_URL", "NATS_URL"] if env.plaintext(n) is not None]
        out.append(Result(FAIL, "plaintext secrets", "refused with the provider on, remove: " + ", ".join(plain)) if plain
                   else Result(PASS, "plaintext secrets", "none in a Secret or env file"))
        return out
    if prov:
        return [Result(FAIL, "GLASSBOX_SECRETS_PROVIDER", f"{prov!r} is not aws-secretsmanager")]
    out = [Result(WARN, "GLASSBOX_SECRETS_PROVIDER", "not set: credentials are plaintext in a Kubernetes Secret; aws-secretsmanager is the production path")]
    if ids:
        out.append(Result(FAIL, "secret ids", ", ".join(ids) + " set without the provider (the services refuse this)"))
    return out


def check_core_secrets(env: Env) -> list:
    """INTERNAL_TOKEN, DATABASE_URL and PAYOUT_TOKEN exist in one form (STAFF_TOKEN when staff auth uses it); PAYOUT_TOKEN differs
    from INTERNAL_TOKEN; no plaintext token looks like a dev default; DONATION_TOKEN is optional."""
    out = []
    need = ["INTERNAL_TOKEN", "DATABASE_URL", "PAYOUT_TOKEN"]
    if (env.get("STAFF_AUTH").lower() or "token") != "passkey" or env.get("GLASSBOX_SECRETS_PROVIDER") == "aws-secretsmanager":
        need.append("STAFF_TOKEN")
    for n in need:
        if env.has_cred(n):
            out.append(Result(PASS, f"{n} present", "as " + (n + "_SECRET_ID" if env.has(n + "_SECRET_ID") else "plaintext")))
        else:
            hint = " (the API refuses to start outside development)" if n == "PAYOUT_TOKEN" else ""
            out.append(Result(FAIL, f"{n} present", f"neither {n} nor {n}_SECRET_ID is set{hint}; plaintext values live in the Secret, which is not in the render: pass its env file"))
    a, b = env.plaintext("PAYOUT_TOKEN"), env.plaintext("INTERNAL_TOKEN")
    if a and b:
        out.append(Result(FAIL, "PAYOUT_TOKEN != INTERNAL_TOKEN", "identical: the right to change payout state would be the shared internal token") if a == b
                   else Result(PASS, "PAYOUT_TOKEN != INTERNAL_TOKEN", "different"))
    elif env.has("PAYOUT_TOKEN_SECRET_ID") and env.has("INTERNAL_TOKEN_SECRET_ID"):
        same = env.get("PAYOUT_TOKEN_SECRET_ID") == env.get("INTERNAL_TOKEN_SECRET_ID")
        out.append(Result(FAIL, "PAYOUT_TOKEN != INTERNAL_TOKEN", "both read the same secret") if same else Result(PASS, "PAYOUT_TOKEN != INTERNAL_TOKEN", "different secrets"))
    weak = []
    for n in ("INTERNAL_TOKEN", "STAFF_TOKEN", "PAYOUT_TOKEN", "DONATION_TOKEN"):
        v = env.plaintext(n)
        if v and (len(v) < 16 or v.lower().startswith("dev-")):
            weak.append(n)
    if weak:
        out.append(Result(FAIL, "token strength", ", ".join(weak) + ": shorter than 16 characters or a dev default"))
    if env.has_cred("DONATION_TOKEN"):
        out.append(Result(PASS, "DONATION_TOKEN", "set (its secret MUST have a value or the API will not start)"))
    else:
        out.append(Result(WARN, "DONATION_TOKEN", "not set: the shared internal token can still record a gift; optional"))
    return out


def check_key_provider(env: Env) -> list:
    """With aws-kms: every KMS key variable is set and no local key seed exists; mainnet requires KMS."""
    prov = env.get("GLASSBOX_KEY_PROVIDER")
    seeds = sorted(k for k in env.vars if env.has(k) and (re.fullmatch(r"GLASSBOX_[A-Z0-9]+_KEY", k) or k == "DATA_KEY" or re.fullmatch(r"ME_[A-Z_]+_KEY_HEX", k)))
    out = []
    uses_me = env.get("ANCHOR_CHAIN") == "me" or "me" in rails(env)
    if prov == "aws-kms":
        need = KMS_CORE + (KMS_ME if uses_me else [])
        missing = [n for n in need if not env.has(n)]
        out.append(Result(FAIL, "KMS key variables", "missing " + ", ".join(missing)) if missing else Result(PASS, "KMS key variables", f"{len(need)} set"))
        out.append(Result(FAIL, "local key seeds", "refused with aws-kms, remove: " + ", ".join(seeds)) if seeds else Result(PASS, "local key seeds", "none"))
        ident = [n for n in LOG_IDENTITY if not env.has(n)]
        out.append(Result(FAIL, "log identity", "missing " + ", ".join(ident) + " (from `keyctl did` and wrap-charity-seed)") if ident
                   else Result(PASS, "log identity", "LOG_ALLOWED_SIGNERS, LOG_SIGNER_DID, CHARITY_DID set"))
        if env.get("LOG_ALLOWED_SIGNERS") == "*":
            out.append(Result(FAIL, "LOG_ALLOWED_SIGNERS", "'*' is refused outside development"))
    elif prov:
        out.append(Result(FAIL, "GLASSBOX_KEY_PROVIDER", f"{prov!r} is not aws-kms"))
    else:
        out.append(Result(WARN, "GLASSBOX_KEY_PROVIDER", "not set: signing keys are seeds in a Secret (docs/kms.md recommends aws-kms)"))
    if env.get("ME_CHAIN_ID") == MAINNET_CHAIN_ID and prov != "aws-kms":
        out.append(Result(FAIL, "mainnet keys", "ME_CHAIN_ID=me-chain: hex and seed keys are refused on mainnet, KMS is required"))
    elif prov != "aws-kms" and any(k.endswith("_KEY_HEX") for k in seeds):
        out.append(Result(WARN, "chain keys", "hex keys are allowed on a non-mainnet chain only"))
    return out


def check_donation_mode(env: Env) -> list:
    """DONATION_MODE=demo lets anyone record a donation; refused outside development."""
    m = env.get("DONATION_MODE")
    if m == "demo":
        return [Result(FAIL, "DONATION_MODE", "demo: anyone can record a donation, so the pool means nothing")]
    if m not in ("", "verified"):
        return [Result(FAIL, "DONATION_MODE", f"{m!r} is not verified or demo")]
    return [Result(PASS, "DONATION_MODE", m or "unset (verified)")]


def _need_vars(env: Env, label: str, names: list, cred: list = ()) -> Result:
    """FAIL listing the missing plain variables and credentials (NAME or NAME_SECRET_ID) of one rail."""
    miss = [n for n in names if not env.has(n)] + [n + "[_SECRET_ID]" for n in cred if not env.has_cred(n)]
    return Result(FAIL, label, "missing " + ", ".join(miss)) if miss else Result(PASS, label, "required variables set")


def _env_mode(env: Env, var: str) -> Result:
    """The sandbox|production switch has no default; sandbox is a WARN (no real money moves)."""
    v = env.get(var)
    if v not in ("sandbox", "production"):
        return Result(FAIL, var, f"must be sandbox or production, no default (got {v or 'unset'})")
    return Result(PASS, var, "production") if v == "production" else Result(WARN, var, "sandbox: no real money moves")


def check_provider(env: Env, name: str) -> list:
    """Required settings of one mobile-money provider (services/gateway/payout_config.go)."""
    out = []
    if name == "mpesa":
        mode = env.get("MPESA_ENV")
        sandbox_cred = mode == "sandbox" and env.has("MPESA_SECURITY_CREDENTIAL")
        cred = ["MPESA_CONSUMER_KEY", "MPESA_CONSUMER_SECRET", "MPESA_CALLBACK_SECRET"] + ([] if sandbox_cred else ["MPESA_INITIATOR_PASSWORD"])
        out.append(_env_mode(env, "MPESA_ENV"))
        out.append(_need_vars(env, "mpesa settings", ["MPESA_SHORTCODE", "MPESA_INITIATOR_NAME", "MPESA_CALLBACK_BASE_URL"], cred))
        cb = env.get("MPESA_CALLBACK_BASE_URL")
        if cb and not cb.startswith("https://"):
            out.append(Result(FAIL, "MPESA_CALLBACK_BASE_URL", "must be the gateway's public https URL"))
        s = env.plaintext("MPESA_CALLBACK_SECRET")
        if s is not None and (len(s) < 24 or re.search(r"[/?#\s]", s)):
            out.append(Result(FAIL, "MPESA_CALLBACK_SECRET", "must be at least 24 characters without / ? # or spaces"))
        if mode == "production":
            if not env.has("MPESA_CALLBACK_IPS"):
                out.append(Result(FAIL, "MPESA_CALLBACK_IPS", "required when MPESA_ENV=production (Safaricom's callback source addresses)"))
            if not any(env.has(n) for n in ("MPESA_CERT_PATH", "MPESA_CERT_PEM", "MPESA_CERT_PEM_SECRET_ID")):
                out.append(Result(FAIL, "MPESA certificate", "production needs MPESA_CERT_PATH or MPESA_CERT_PEM[_SECRET_ID]"))
            if env.has("MPESA_SECURITY_CREDENTIAL"):
                out.append(Result(FAIL, "MPESA_SECURITY_CREDENTIAL", "sandbox only"))
    elif name == "mtn-momo":
        out.append(_env_mode(env, "MTN_ENV"))
        out.append(_need_vars(env, "mtn-momo settings", ["MTN_TARGET_ENV"], ["MTN_SUBSCRIPTION_KEY", "MTN_API_USER", "MTN_API_KEY"]))
        if env.has("MTN_ENV") and env.has("MTN_TARGET_ENV") and (env.get("MTN_ENV") == "sandbox") != (env.get("MTN_TARGET_ENV") == "sandbox"):
            out.append(Result(FAIL, "MTN_TARGET_ENV", "disagrees with MTN_ENV (sandbox must use target sandbox, production must not)"))
    elif name == "flutterwave":
        out.append(_env_mode(env, "FLW_ENV"))
        out.append(_need_vars(env, "flutterwave settings", [], ["FLW_SECRET_KEY", "FLW_WEBHOOK_HASH"]))
    elif name == "paystack":
        out.append(_env_mode(env, "PAYSTACK_ENV"))
        out.append(_need_vars(env, "paystack settings", [], ["PAYSTACK_SECRET_KEY"]))
    return out


def check_me_chain(env: Env, label: str, extra: list) -> list:
    """ME chain settings for PAYOUT_RAIL=me / ANCHOR_CHAIN=me: all required with no default; hex keys refused on mainnet."""
    miss = [n for n in ME_CHAIN_VARS + extra if not env.has(n)]
    out = [Result(FAIL, f"{label} chain settings", "missing " + ", ".join(miss)) if miss else Result(PASS, f"{label} chain settings", "set")]
    kms = env.get("GLASSBOX_KEY_PROVIDER") == "aws-kms"
    if env.get("ME_CHAIN_ID") == MAINNET_CHAIN_ID:
        out.append(Result(PASS, f"{label} mainnet", "mainnet with keys in KMS") if kms
                   else Result(FAIL, f"{label} mainnet", "ME_CHAIN_ID=me-chain: keys must be in KMS (hex keys are refused on mainnet)"))
    elif env.get("ME_CHAIN_ID"):
        out.append(Result(WARN, f"{label} chain", f"non-mainnet chain {env.get('ME_CHAIN_ID')!r}: a testnet"))
    return out


def check_payout_rail(env: Env) -> list:
    """PAYOUT_RAIL and the settings its rails need: provider credentials, PAYOUT_ROUTES, FX, limits; or the ME chain settings."""
    rs = rails(env)
    if not rs or rs == ["simulated"]:
        return [Result(WARN, "PAYOUT_RAIL", "simulated: payouts are recorded, no money moves")]
    mobile = [r for r in rs if r in MOBILE_RAILS]
    unknown = [r for r in rs if r not in mobile and r not in ("me", "simulated", "simulated-async")]
    if unknown:
        return [Result(FAIL, "PAYOUT_RAIL", f"unknown rail(s): {', '.join(unknown)}")]
    out = []
    if "simulated-async" in rs:
        out.append(Result(FAIL, "PAYOUT_RAIL", "simulated-async confirms any reference as paid: development only"))
    if "me" in rs and len(rs) > 1:
        out.append(Result(FAIL, "PAYOUT_RAIL", "me cannot be combined with other rails"))
    if mobile:
        out.append(Result(PASS, "PAYOUT_RAIL", ",".join(rs)))
        for m in mobile:
            out += check_provider(env, m)
        routes = env.get("PAYOUT_ROUTES")
        out.append(Result(PASS, "PAYOUT_ROUTES", "set") if routes else Result(FAIL, "PAYOUT_ROUTES", "required (phone prefix -> provider, currency, network), no default"))
        segs = [s for s in re.split(r"[,;\n]", routes) if s.strip()]
        if not routes or not all(re.search(r"\bUSD\b", s) for s in segs):
            out.append(Result(PASS, "PAYOUT_FX_RATES", "set") if env.has("PAYOUT_FX_RATES")
                       else Result(FAIL, "PAYOUT_FX_RATES", "required for non-USD routes (approvals are USD), with PAYOUT_FX_AS_OF"))
            if env.has("PAYOUT_FX_RATES") and not env.has("PAYOUT_FX_AS_OF"):
                out.append(Result(WARN, "PAYOUT_FX_AS_OF", "not set: rates are refused when stale; give the date of the rates"))
        out.append(Result(PASS, "PAYOUT_LIMITS", "set") if env.has("PAYOUT_LIMITS") else Result(FAIL, "PAYOUT_LIMITS", "required: min and max per provider:currency, no default"))
        if not env.has("PAYOUT_PAUSED_FILE") and not env.has("PAYOUT_DAILY_CAP_USD"):
            out.append(Result(WARN, "payout limits", "neither PAYOUT_DAILY_CAP_USD nor PAYOUT_PAUSED_FILE (kill switch) is set"))
    if "me" in rs:
        out += check_me_chain(env, "PAYOUT_RAIL=me", ["ME_TREASURY_CONTRACT"])
    return out


def check_anchor(env: Env) -> list:
    """ANCHOR_CHAIN=mock anchors to a local file (WARN); me needs the ME settings and the anchor contract."""
    a = env.get("ANCHOR_CHAIN") or "mock"
    if a == "mock":
        return [Result(WARN, "ANCHOR_CHAIN", "mock: checkpoints go to a local file, not a chain")]
    if a != "me":
        return [Result(FAIL, "ANCHOR_CHAIN", f"{a!r} is not mock or me")]
    return check_me_chain(env, "ANCHOR_CHAIN=me", ["ME_ANCHOR_CONTRACT"])


def check_optional_features(env: Env) -> list:
    """VALKEY_ENABLED / NATS_ENABLED need their URL (or URL secret id); the flag must be 1 or 0."""
    out = []
    for flag, var in (("VALKEY_ENABLED", "VALKEY_URL"), ("NATS_ENABLED", "NATS_URL")):
        v = env.get(flag).lower()
        if v in ("", "0"):
            out.append(Result(PASS, flag, "off"))
        elif v != "1":
            out.append(Result(FAIL, flag, f"{v!r}: use 1 or 0"))
        elif env.has_cred(var):
            out.append(Result(PASS, flag, f"on, {var} supplied"))
        else:
            out.append(Result(FAIL, flag, f"on but neither {var} nor {var}_SECRET_ID is set"))
    return out


def check_service_accounts(docs: list) -> list:
    """Every Deployment (except web) names an existing ServiceAccount; every ServiceAccount has a real, distinct IRSA role-arn."""
    sas = {d["metadata"]["name"]: d for d in of_kind(docs, "ServiceAccount")}
    out, missing, dangling = [], [], []
    for d in of_kind(docs, "Deployment"):
        n = d["metadata"]["name"]
        sa = pod_spec(d).get("serviceAccountName")
        if n == "web":
            if sa and sa != "default":
                out.append(Result(WARN, "web ServiceAccount", f"web runs as {sa}: it holds no AWS access and needs none"))
            continue
        if not sa or sa == "default":
            missing.append(n)
        elif sa not in sas:
            dangling.append(f"{n}->{sa}")
    out.append(Result(FAIL, "Deployment serviceAccountName", "missing on " + ", ".join(missing)) if missing
               else Result(PASS, "Deployment serviceAccountName", "set on every Deployment except web"))
    if dangling:
        out.append(Result(FAIL, "ServiceAccount exists", "no such ServiceAccount: " + ", ".join(dangling)))
    arn_re = re.compile(r"^arn:aws[a-z-]*:iam::\d{12}:role/\S+$")
    bad, arns = [], {}
    for n, d in sas.items():
        arn = ((d.get("metadata") or {}).get("annotations") or {}).get("eks.amazonaws.com/role-arn", "")
        if not arn:
            bad.append(f"{n}: no role-arn annotation")
        elif any(p in arn for p in PLACEHOLDERS) or not arn_re.match(arn):
            bad.append(f"{n}: role-arn is a placeholder or not an IAM role ARN")
        arns.setdefault(arn, []).append(n)
    out.append(Result(FAIL, "ServiceAccount role-arn", "; ".join(bad)) if bad
               else Result(PASS, "ServiceAccount role-arn", f"{len(sas)} account(s) annotated"))
    dup = [", ".join(v) for k, v in arns.items() if k and len(v) > 1]
    if dup:
        out.append(Result(FAIL, "one role per service", "shared role between: " + " | ".join(dup)))
    for n, d in sas.items():
        if d.get("automountServiceAccountToken") is not False:
            out.append(Result(WARN, f"ServiceAccount {n}", "automountServiceAccountToken is not false"))
    return out


def check_network(docs: list, env: Env) -> list:
    """No LoadBalancer/NodePort Service; Ingress never routes /internal or a catch-all to an internal service, exposes only
    /webhooks on the gateway; a default-deny NetworkPolicy exists."""
    exposed = [name_of(d) + ":" + (d.get("spec") or {}).get("type") for d in of_kind(docs, "Service")
               if (d.get("spec") or {}).get("type") in ("LoadBalancer", "NodePort")]
    out = [Result(FAIL, "Service exposure", "LoadBalancer/NodePort: " + ", ".join(exposed)) if exposed
           else Result(PASS, "Service exposure", "all ClusterIP")]
    bad, gw_paths, tls_missing = [], [], []
    for ing in of_kind(docs, "Ingress"):
        spec = ing.get("spec") or {}
        if not spec.get("tls"):
            tls_missing.append(name_of(ing))
        for rule in spec.get("rules") or []:
            for p in ((rule.get("http") or {}).get("paths")) or []:
                path = p.get("path", "/") or "/"
                svc = (((p.get("backend") or {}).get("service")) or {}).get("name", "")
                host = rule.get("host", "*")
                if "/internal" in path:
                    bad.append(f"{host}{path} routes /internal")
                elif path == "/" and p.get("pathType") == "Prefix" and svc in ("api", "gateway", "log", "anchor", "chainsync"):
                    bad.append(f"{host}/ -> {svc} would expose /internal")
                elif svc in ("anchor", "chainsync", "log"):
                    bad.append(f"{host}{path} -> {svc}: only api, web, log-public and gateway /webhooks may be public")
                if svc == "gateway":
                    gw_paths.append(path)
    out.append(Result(FAIL, "Ingress routes", "; ".join(bad)) if bad else Result(PASS, "Ingress routes", "no /internal, no internal service exposed"))
    gw_bad = [p for p in gw_paths if not p.startswith("/webhooks")]
    if gw_bad:
        out.append(Result(FAIL, "Ingress -> gateway", "only /webhooks/* may be public: " + ", ".join(gw_bad)))
    if of_kind(docs, "Ingress") and tls_missing:
        out.append(Result(WARN, "Ingress TLS", "no tls section on " + ", ".join(tls_missing)))
    if set(rails(env)) & set(MOBILE_RAILS) and not gw_paths:
        out.append(Result(WARN, "provider webhooks", "a mobile-money rail is selected but no Ingress path routes /webhooks to the gateway (the callback URL must be public https)"))
    nps = of_kind(docs, "NetworkPolicy")
    deny = [n for n in nps if not (n.get("spec") or {}).get("podSelector")
            and set((n.get("spec") or {}).get("policyTypes") or []) >= {"Ingress", "Egress"}
            and not ((n["spec"].get("ingress")) or (n["spec"].get("egress")))]
    if deny:
        out.append(Result(PASS, "NetworkPolicy", f"{len(nps)} policies, default-deny present"))
    else:
        out.append(Result(WARN if nps else FAIL, "NetworkPolicy", "no default-deny policy" if nps else "none in the render"))
    return out


def check_chainsync(docs: list, env: Env, files: list) -> list:
    """chainsync's own ConfigMap: its key provider must agree with the shared one (it signs with KMS keys only)."""
    own = chainsync_only_configmaps(docs)
    if not own:
        return []
    cenv = build_env([d for d in docs if d.get("kind") == "ConfigMap" and d["metadata"]["name"] in own], [])
    want, got = env.get("GLASSBOX_KEY_PROVIDER"), cenv.get("GLASSBOX_KEY_PROVIDER")
    if want != got:
        return [Result(FAIL, "chainsync key provider", f"chainsync-config has {got or 'unset'}, the shared ConfigMap has {want or 'unset'}")]
    return [Result(PASS, "chainsync key provider", f"{got or 'unset'}, same as the shared ConfigMap")]


def check_images(docs: list) -> list:
    """WARN for any container image that is untagged or uses :latest (not reproducible, not rollback-able)."""
    loose = []
    for d in docs:
        for c in containers(d):
            img = c.get("image", "")
            last = img.rsplit("/", 1)[-1]
            if ":" not in last or last.endswith(":latest"):
                loose.append(f"{d['metadata']['name']}={img}")
    return [Result(WARN, "image tags", "not pinned: " + ", ".join(loose))] if loose else [Result(PASS, "image tags", "pinned")]


def run_checks(docs: list, files: list) -> list:
    """Run every check in report order."""
    env = build_env(docs, files, chainsync_only_configmaps(docs))
    out = []
    out += check_placeholders(docs, files)
    out += check_dev_keys(env)
    out += check_staff_auth(env)
    out += check_secrets_provider(env)
    out += check_core_secrets(env)
    out += check_key_provider(env)
    out += check_donation_mode(env)
    out += check_payout_rail(env)
    out += check_anchor(env)
    out += check_optional_features(env)
    out += check_chainsync(docs, env, files)
    out += check_service_accounts(docs)
    out += check_network(docs, env)
    out += check_images(docs)
    return out


def render_table(results: list) -> str:
    """Format results as an aligned text table followed by a summary line."""
    w = max([len(r.check) for r in results] + [5])
    lines = [f"{'STATUS':<6}  {'CHECK':<{w}}  DETAIL", f"{'-' * 6}  {'-' * w}  {'-' * 6}"]
    lines += [f"{r.status:<6}  {r.check:<{w}}  {r.detail}" for r in results]
    n = {s: sum(r.status == s for r in results) for s in (PASS, FAIL, WARN)}
    verdict = "NOT READY" if n[FAIL] else "no blocking failures"
    lines.append(f"\n{n[PASS]} PASS, {n[WARN]} WARN, {n[FAIL]} FAIL: {verdict}")
    return "\n".join(lines)


def _read(path: str) -> str:
    """Read a text file."""
    with open(path, encoding="utf-8") as f:
        return f.read()


def main(argv: list) -> int:
    """CLI entry point: MANIFEST ('-' for stdin) then optional env files. Returns the exit code."""
    if not argv or argv[0] in ("-h", "--help"):
        print(__doc__)
        return 2
    try:
        text = sys.stdin.read() if argv[0] == "-" else _read(argv[0])
        files = [parse_env_file(_read(p)) for p in argv[1:]]
        docs = load_docs(text)
    except (OSError, yaml.YAMLError) as e:
        print(f"error: {e}", file=sys.stderr)
        return 2
    if not docs:
        print("error: no Kubernetes documents found in the manifest", file=sys.stderr)
        return 2
    results = run_checks(docs, files)
    print(render_table(results))
    return 1 if any(r.status == FAIL for r in results) else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
