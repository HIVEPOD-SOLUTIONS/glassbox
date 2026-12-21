"""The intake service: the message reader behind the Apply page (docs/intake.md).

An applicant writes what is happening in their own words. The API passes the words here, this service reads what it can into the four facts the
rent rule uses, and the API gives them to the page to pre-fill the form. The applicant checks every number and confirms; only then does a case exist
and the rule run. This service decides nothing, saves nothing and cannot reach anything else: it has no database, no gateway token and no way to pay.

    POST /v1/extract   {"text": "..."}   Authorization: Bearer <INTERNAL_TOKEN>
      -> {"facts": {"monthly_income_usd": 200, ...}, "missing": ["household_size"], "reader": "heuristic-extractor", "receipt_log_index": 123}
    GET  /healthz

The reader is the built-in rule-based one (HeuristicExtractor in model.py): it runs here and the text never leaves this process. A language model is used
only when INTAKE_READER=model is set deliberately, and then MODEL_* settings choose it (see model.py). Without that, stray MODEL_* settings are ignored,
so the applicant's story cannot be sent to another server by accident.

Settings:
    INTAKE_ADDR       listen address, default 0.0.0.0:8090 (inside the compose network only: Caddy does not route to it)
    INTERNAL_TOKEN    the bearer callers must present (the API holds the same one); from Secrets Manager when GLASSBOX_SECRETS_PROVIDER says so
    INTAKE_READER     builtin (default) or model
    INTAKE_RECEIPTS   off (default) or on. On, every read gets a signed receipt on the public log (inference.receipt, hashes only, never the text), and a
                      read whose receipt cannot be logged is refused, so there is never a read without its receipt. Needs a signing key for the role
                      "inference" (GLASSBOX_KEY_PROVIDER=aws-kms with GLASSBOX_INFERENCE_KMS_KEY) whose DID the log allows to append inference.receipt, and
                      the charity's DID (CHARITY_DID, or it is read from API_URL's /v1/charity).
    LOG_URL, API_URL  where the log and the case API are (for the receipts)

The text is never logged: lines say only that a request came, how long the text was and what happened.
"""

from __future__ import annotations

import hmac
import json
import logging
import os
import secrets
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import httpx
from pydantic import ValidationError

from . import credentials
from .facts import RentFactsV1
from .intake import FACT_FIELDS, SYSTEM_PROMPT, wrap_applicant_data
from .model import HeuristicExtractor, Model, ReceiptSink, default_model

log = logging.getLogger("intake")

MAX_TEXT = 2000
MAX_BODY = 16 << 10

# A valid set of the four facts, used to check one at a time which of them the schema accepts.
_BASELINE: dict[str, Any] = {"monthly_income_usd": 0, "arrears_months": 0, "arrears_usd": 0, "household_size": 1}


class ReceiptError(Exception):
    """A read happened but its receipt could not be put on the log. The read is then refused."""


def _valid_fact(key: str, value: Any) -> bool:
    """Whether the facts schema (RentFactsV1) accepts this one value for this field."""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return False
    try:
        RentFactsV1(**{**_BASELINE, key: value})
        return True
    except ValidationError:
        return False


def suggest(text: str, model: Model, receipts: ReceiptSink | None = None) -> dict:
    """Read what the text says into the facts it states. A fact is included only if the reader found it AND the schema accepts it; the rest are listed as
    missing. Anything the reader says that is not a fact is dropped."""
    user = wrap_applicant_data(text)
    raw = model.complete(SYSTEM_PROMPT, user, RentFactsV1.model_json_schema())
    out: dict[str, Any] = {"facts": {}, "missing": [], "reader": model.name}
    if receipts is not None:
        try:
            receipt, res = receipts.record(model, "intake_" + secrets.token_hex(8), SYSTEM_PROMPT, user, raw)
        except Exception as e:  # the type does not matter: no receipt, no answer
            raise ReceiptError(type(e).__name__) from e
        out["receipt_log_index"] = res.get("index")
    try:
        data = json.loads(raw)
    except ValueError:
        data = {}
    if not isinstance(data, dict):
        data = {}
    for key in FACT_FIELDS:
        if key in data and _valid_fact(key, data[key]):
            out["facts"][key] = data[key]
        else:
            out["missing"].append(key)
    return out


def _charity_did() -> str:
    did = os.environ.get("CHARITY_DID", "").strip()
    if did:
        return did
    api = os.environ.get("API_URL", "").rstrip("/")
    if not api:
        raise RuntimeError("INTAKE_RECEIPTS=on needs CHARITY_DID, or API_URL to read it from")
    last: Exception | None = None
    for _ in range(10):  # the API may still be starting
        try:
            r = httpx.get(f"{api}/v1/charity", timeout=5)
            if r.status_code == 200 and r.json().get("root_did"):
                return r.json()["root_did"]
        except Exception as e:  # noqa: BLE001
            last = e
        time.sleep(3)
    raise RuntimeError(f"could not read the charity's DID from {api}: {last}")


class Service:
    def __init__(self, token: str, model: Model, receipts: ReceiptSink | None):
        if not token:
            raise RuntimeError("INTERNAL_TOKEN is required: the service answers only to callers that hold it")
        self.token, self.model, self.receipts = token, model, receipts

    @classmethod
    def from_env(cls) -> "Service":
        env = os.environ
        token = credentials.internal_token(default="dev-internal-token" if env.get("GLASSBOX_DEV_KEYS") == "1" else "").value()
        reader = env.get("INTAKE_READER", "builtin").strip().lower()
        if reader == "builtin":
            model: Model = HeuristicExtractor()
        elif reader == "model":
            model = default_model()
        else:
            raise RuntimeError(f"INTAKE_READER must be builtin or model, not {reader!r}")
        flag = env.get("INTAKE_RECEIPTS", "off").strip().lower()
        if flag not in ("on", "off"):
            raise RuntimeError(f"INTAKE_RECEIPTS must be on or off, not {flag!r}")
        receipts = None
        if flag == "on":
            from glassbox_provenance.records import LogClient, Signer

            ledger = LogClient()
            receipts = ReceiptSink(ledger, _charity_did(), Signer.from_env("inference"), env.get("API_URL", ""), ledger.token)
        return cls(token, model, receipts)

    def authorised(self, header: str) -> bool:
        scheme, _, given = (header or "").partition(" ")
        return scheme == "Bearer" and hmac.compare_digest(given.encode(), self.token.encode())


def make_handler(svc: Service) -> type[BaseHTTPRequestHandler]:
    class Handler(BaseHTTPRequestHandler):
        server_version = "intake"

        def log_message(self, fmt: str, *args: Any) -> None:  # the default would print the request line: keep our own, which has no text
            pass

        def _send(self, status: int, body: dict) -> None:
            raw = json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self) -> None:  # noqa: N802
            if self.path == "/healthz":
                return self._send(200, {"ok": True})
            self._send(404, {"error": "not found"})

        def do_POST(self) -> None:  # noqa: N802
            if self.path != "/v1/extract":
                return self._send(404, {"error": "not found"})
            if not svc.authorised(self.headers.get("Authorization", "")):
                return self._send(401, {"error": "unauthorised"})
            try:
                n = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                return self._send(400, {"error": "bad request"})
            if n <= 0 or n > MAX_BODY:
                return self._send(413 if n > MAX_BODY else 400, {"error": "bad request"})
            try:
                body = json.loads(self.rfile.read(n))
                text = body["text"]
                if not isinstance(text, str) or not text.strip() or len(text) > MAX_TEXT:
                    raise ValueError("text")
            except (ValueError, KeyError, TypeError):
                return self._send(400, {"error": "bad request"})
            started = time.monotonic()
            try:
                out = suggest(text.strip(), svc.model, svc.receipts)
            except ReceiptError as e:
                log.warning("read refused: its receipt could not be logged (%s), %d characters", e, len(text))
                return self._send(503, {"error": "unavailable"})
            except Exception as e:  # noqa: BLE001
                log.error("read failed: %s, %d characters", type(e).__name__, len(text))
                return self._send(500, {"error": "failed"})
            log.info("read %d characters: %d fact(s) found, %d missing, %dms", len(text), len(out["facts"]), len(out["missing"]), (time.monotonic() - started) * 1000)
            self._send(200, out)

    return Handler


def serve(svc: Service, addr: str) -> ThreadingHTTPServer:
    host, _, port = addr.rpartition(":")
    return ThreadingHTTPServer((host or "0.0.0.0", int(port)), make_handler(svc))


def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s intake: %(message)s", stream=sys.stdout)
    try:
        svc = Service.from_env()
    except Exception as e:  # noqa: BLE001
        sys.exit(f"intake service: {e}")
    addr = os.environ.get("INTAKE_ADDR", "0.0.0.0:8090")
    server = serve(svc, addr)
    log.info("listening on %s (reader: %s, receipts: %s)", addr, svc.model.name, "on" if svc.receipts else "off")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
