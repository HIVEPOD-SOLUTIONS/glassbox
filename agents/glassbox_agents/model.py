"""Model access for the intake agent, with an inference receipt for every call.

Two implementations behind one interface:

- OpenAICompatModel: any OpenAI-compatible endpoint (vLLM, hosted) at MODEL_BASE_URL, asked for
  strict JSON-schema output. MODEL_DIGEST (the digest of the weights that were manifested on the
  log) is required, so a receipt can never name a model nobody recorded.
- HeuristicExtractor: a deterministic rule-based extractor used when no model is configured. It is
  labelled as such in every receipt (its own digest, prompt version "heuristic-v1"); it never claims
  to be a language model.

Receipts are mode=unattested (attestation=None): hardware attestation is a later phase.
"""

from __future__ import annotations

import hashlib
import json
import os
import re
from dataclasses import dataclass
from typing import Protocol

import httpx
from glassbox_provenance.manifest import build_receipt, receipt_record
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


def default_model() -> Model:
    return OpenAICompatModel.from_env() or HeuristicExtractor()


@dataclass
class ReceiptSink:
    """Signs a receipt for each model call and appends it to the log as inference.receipt."""

    ledger: LogClient
    charity_did: str
    signer: Signer

    @classmethod
    def from_env(cls) -> "ReceiptSink":
        did = os.environ.get("CHARITY_DID") or (Signer.dev("charity").did if os.environ.get("GLASSBOX_DEV_KEYS") == "1" else "")
        if not did:
            raise RuntimeError("CHARITY_DID is required to log inference receipts")
        return cls(LogClient(), did, Signer.from_env("inference"))

    def record(self, model: Model, subject: str, system: str, user: str, output: str) -> tuple[dict, dict]:
        receipt = build_receipt(signer=self.signer, model_digest=model.digest, code_digest=CODE_DIGEST, prompt_template_version=model.prompt_version,
                                input_bytes=(system + "\n" + user).encode(), output_bytes=output.encode())
        from glassbox_provenance.records import verify_record  # noqa: F401  (kept local: only needed when logging)
        res = self.ledger.append(receipt_record(receipt, self.charity_did, subject, self.signer))
        return receipt, res
