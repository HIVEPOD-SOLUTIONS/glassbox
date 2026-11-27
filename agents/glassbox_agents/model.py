"""Model access for the intake agent, with an inference receipt for every call.

Two implementations behind one interface:

- OpenAICompatModel: any OpenAI-compatible endpoint (vLLM, hosted) at MODEL_BASE_URL, asked for
  strict JSON-schema output. MODEL_DIGEST (the digest of the weights that were manifested on the
  log) is required, so a receipt can never name a model nobody recorded.
- HeuristicExtractor: a deterministic rule-based extractor used when no model is configured. It is
  labelled as such in every receipt (its own digest, prompt version "heuristic-v1"); it never claims
  to be a language model.

- AwsNitroModel: an AWS Nitro enclave behind the parent-instance proxy (enclave/ in this repository),
  selected with MODEL_BACKEND=aws-nitro. The enclave signs and attests each output; this client checks
  what came back, uploads the attestation document to the API (it is too large to sign inside a log
  record) and produces a mode=aws-nitro receipt, which the API verifies again before it reaches the log.

Receipts are mode=unattested (attestation=None) for every other model. Only the aws-nitro path gives
a hardware-backed receipt, and only a real Nitro enclave can produce one that verifies against AWS.
"""

from __future__ import annotations

import base64
import hashlib
import json
import os
import re
import time
from dataclasses import dataclass
from typing import Protocol

import httpx
from glassbox_provenance import nitro
from glassbox_provenance.manifest import build_receipt, nitro_attestation, receipt_record
from glassbox_provenance.records import LogClient, Signer, sha256_hex

CODE_DIGEST = sha256_hex(b"glassbox-agents/intake@0.1.0")


class Model(Protocol):
    name: str
    digest: str
    prompt_version: str

    def complete(self, system: str, user: str, schema: dict) -> str: ...


class OpenAICompatModel:
    prompt_version = "intake-extract-v1"

    def __init__(self, base_url: str, model: str, digest: str, api_key: str = ""):
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
            raise ValueError("MODEL_DIGEST must be sha256:<64 hex>: the digest of the manifested weights")
        self.base, self.name, self.digest, self.key = base_url.rstrip("/"), model, digest, api_key
        self._http = httpx.Client(timeout=60)

    @classmethod
    def from_env(cls) -> "OpenAICompatModel | None":
        name = os.environ.get("MODEL_NAME")
        if not name:
            return None
        return cls(os.environ.get("MODEL_BASE_URL", "http://localhost:8000/v1"), name, os.environ.get("MODEL_DIGEST", ""), os.environ.get("MODEL_API_KEY", ""))

    def complete(self, system: str, user: str, schema: dict) -> str:
        r = self._http.post(
            f"{self.base}/chat/completions",
            headers={"Authorization": f"Bearer {self.key}"} if self.key else {},
            json={"model": self.name, "temperature": 0,
                  "messages": [{"role": "system", "content": system}, {"role": "user", "content": user}],
                  "response_format": {"type": "json_schema", "json_schema": {"name": "facts", "strict": True, "schema": schema}}},
        )
        r.raise_for_status()
        return r.json()["choices"][0]["message"]["content"]


_WORDS = {w: i for i, w in enumerate("zero one two three four five six seven eight nine ten eleven twelve".split())}
_NUM = r"(\d[\d,]*(?:\.\d+)?|" + "|".join(_WORDS) + r")"


def _num(tok: str) -> float:
    return float(_WORDS[tok.lower()]) if tok.lower() in _WORDS else float(tok.replace(",", ""))


class HeuristicExtractor:
    """Deterministic regex extraction. It can only emit the four fact fields, whatever the text says."""

    name = "heuristic-extractor"
    prompt_version = "heuristic-v1"
    digest = sha256_hex(b"glassbox-heuristic-extractor-v1")

    _RULES = {
        "arrears_months": [rf"{_NUM}\s+months?\s+(?:behind|late|overdue)", rf"behind\s+(?:on\s+(?:my\s+)?rent\s+)?(?:by\s+)?{_NUM}\s+months?"],
        "monthly_income_usd": [rf"income\s+(?:is|of|:)?\s*\$?\s*{_NUM}", rf"(?:earn|make|get)\s+\$?\s*{_NUM}\s+(?:a|per|each)\s+month"],
        "arrears_usd": [rf"(?:owe|owed|owing|arrears\s+(?:of|are)?)\s*(?:about\s+)?\$?\s*{_NUM}", rf"\$\s*{_NUM}\s+(?:in\s+)?(?:back\s+)?rent"],
        "household_size": [rf"{_NUM}\s+(?:people|persons|of\s+us)\s+(?:in|live)", rf"household\s+of\s+{_NUM}", rf"(?:we\s+are|there\s+are)\s+{_NUM}\s+(?:of\s+us|people)"],
    }

    def complete(self, system: str, user: str, schema: dict) -> str:
        text = user.split("<applicant_data>", 1)[-1].split("</applicant_data>", 1)[0]
        out: dict = {}
        for field, patterns in self._RULES.items():
            for pat in patterns:
                m = re.search(pat, text, re.IGNORECASE)
                if m:
                    v = _num(m.group(1))
                    out[field] = int(v) if field in ("arrears_months", "household_size") else v
                    break
        return json.dumps(out)


class AwsNitroModel:
    """A model served by an AWS Nitro enclave through the parent proxy (enclave/glassbox_enclave/proxy.py).

    complete() sends the prompt with a fresh nonce, then refuses the answer unless the attestation
    document verifies (chain to the AWS root, signature), attests this output and nonce, and the
    enclave signed this model, input and output. Which enclave IMAGE is acceptable is the model
    manifest's attestation_policy, which the API checks when the receipt is submitted.
    """

    def __init__(self, endpoint: str, model: str, digest: str, api_url: str, token: str = "", root_pem: str | None = None):
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
            raise ValueError("MODEL_DIGEST must be sha256:<64 hex>: the digest of the manifested weights")
        self.endpoint, self.name, self.digest = endpoint.rstrip("/"), model, digest
        self.api, self.token, self.root_pem = api_url.rstrip("/"), token, root_pem
        self.prompt_version = "unknown"
        self._http = httpx.Client(timeout=130)
        self._last: dict | None = None

    @classmethod
    def from_env(cls) -> "AwsNitroModel | None":
        if os.environ.get("MODEL_BACKEND") != "aws-nitro":
            return None
        # ATTEST_TEST_ROOT_PEM trusts a TEST root and exists only for tests and development; the Go API
        # refuses to start with it in production. Without it, only the pinned AWS Nitro root is trusted.
        root = os.environ.get("ATTEST_TEST_ROOT_PEM") or None
        if root and os.environ.get("GLASSBOX_ENV", "").lower() in ("production", "prod"):
            raise RuntimeError("ATTEST_TEST_ROOT_PEM is set in a production environment: refusing to trust a test attestation root")
        return cls(os.environ.get("ENCLAVE_URL", "http://127.0.0.1:8088"), os.environ.get("MODEL_NAME", "enclave-model"),
                   os.environ.get("MODEL_DIGEST", ""), os.environ.get("API_URL", "http://localhost:8080"),
                   os.environ.get("INTERNAL_TOKEN", ""), root)

    def _auth(self) -> dict:
        return {"Authorization": f"Bearer {self.token}"} if self.token else {}

    def complete(self, system: str, user: str, schema: dict) -> str:
        nonce = os.urandom(16).hex()
        r = self._http.post(f"{self.endpoint}/infer", json={"system": system, "user": user, "schema": schema, "nonce": nonce})
        r.raise_for_status()
        resp = r.json()
        output = resp["output"]
        want_in, want_out = sha256_hex((system + "\n" + user).encode()), sha256_hex(output.encode())
        if resp["input_hash"] != want_in or resp["output_hash"] != want_out or resp["model_digest"] != self.digest:
            raise RuntimeError("the enclave's answer does not match what was asked or the model that was manifested: refusing it")
        doc = base64.b64decode(resp["attestation_b64"])
        receipt_part = {"model_digest": resp["model_digest"], "input_hash": resp["input_hash"], "output_hash": resp["output_hash"],
                        "attestation": {"type": "aws-nitro", "digest": sha256_hex(doc), "enclave_key": resp["enclave_key"], "enclave_sig": resp["enclave_sig"]}}
        try:
            summary = nitro.verify_attestation(doc, now=int(time.time()), receipt=_pcr_echo(receipt_part, doc), expect={"nonce_hex": nonce}, root_pem=self.root_pem)
        except nitro.AttestError as e:
            raise RuntimeError(f"the enclave's attestation document did not verify ({e.code}): refusing the answer") from e
        up = self._http.put(f"{self.api}/internal/attestations", content=doc, headers={**self._auth(), "Content-Type": "application/octet-stream"})
        if up.status_code // 100 != 2:
            raise RuntimeError(f"the API refused the attestation document: {up.status_code} {up.text}")
        self.prompt_version = resp["prompt_template_version"]
        self._last = {"output": output, "document": doc, "resp": resp, "pcrs": {int(i): v for i, v in summary["pcrs"].items()}}
        return output

    def attestation_for(self, output: str) -> dict | None:
        return self._last if self._last and self._last["output"] == output else None


def _pcr_echo(receipt_part: dict, doc: bytes) -> dict:
    """The receipt's PCR fields are copied from the document itself, so this check covers everything except them."""
    d = nitro.parse_document(doc)
    for i in (0, 1, 2):
        receipt_part["attestation"][f"pcr{i}"] = d.pcrs[i].hex() if i in d.pcrs else ""
    if 8 in d.pcrs:
        receipt_part["attestation"]["pcr8"] = d.pcrs[8].hex()
    return receipt_part


def default_model() -> Model:
    return AwsNitroModel.from_env() or OpenAICompatModel.from_env() or HeuristicExtractor()


@dataclass
class ReceiptSink:
    """Signs a receipt for each model call and appends it to the log as inference.receipt.

    Unattested receipts go straight to the log. An aws-nitro receipt goes through the API
    (POST /internal/receipts), which checks the attestation against the model's published policy and
    refuses the receipt if it does not hold: a refusal is raised, never silently downgraded.
    """

    ledger: LogClient
    charity_did: str
    signer: Signer
    api_url: str = ""
    api_token: str = ""

    @classmethod
    def from_env(cls) -> "ReceiptSink":
        did = os.environ.get("CHARITY_DID") or (Signer.dev("charity").did if os.environ.get("GLASSBOX_DEV_KEYS") == "1" else "")
        if not did:
            raise RuntimeError("CHARITY_DID is required to log inference receipts")
        ledger = LogClient()
        return cls(ledger, did, Signer.from_env("inference"), os.environ.get("API_URL", "http://localhost:8080"), ledger.token)

    def record(self, model: Model, subject: str, system: str, user: str, output: str) -> tuple[dict, dict]:
        att = model.attestation_for(output) if hasattr(model, "attestation_for") else None
        if att is not None:
            return self._record_nitro(model, subject, system, user, output, att)
        receipt = build_receipt(signer=self.signer, model_digest=model.digest, code_digest=CODE_DIGEST, prompt_template_version=model.prompt_version,
                                input_bytes=(system + "\n" + user).encode(), output_bytes=output.encode())
        res = self.ledger.append(receipt_record(receipt, self.charity_did, subject, self.signer))
        return receipt, res

    def _record_nitro(self, model: Model, subject: str, system: str, user: str, output: str, att: dict) -> tuple[dict, dict]:
        resp = att["resp"]
        attestation, ref = nitro_attestation(document=att["document"], enclave_key=resp["enclave_key"], enclave_sig=resp["enclave_sig"], pcrs=att["pcrs"])
        receipt = build_receipt(signer=self.signer, model_digest=model.digest, code_digest=CODE_DIGEST, prompt_template_version=model.prompt_version,
                                input_bytes=(system + "\n" + user).encode(), output_bytes=output.encode(), mode="aws-nitro",
                                attestation=attestation, attestation_ref=ref)
        rec = receipt_record(receipt, self.charity_did, subject, self.signer)
        headers = {"Authorization": f"Bearer {self.api_token}"} if self.api_token else {}
        r = httpx.post(f"{self.api_url.rstrip('/')}/internal/receipts", json=rec, headers=headers, timeout=30)
        if r.status_code // 100 != 2:
            try:
                why = r.json().get("error", r.text)
            except ValueError:
                why = r.text
            raise RuntimeError(f"the API refused the hardware-attested receipt: {why}")
        return receipt, r.json()
