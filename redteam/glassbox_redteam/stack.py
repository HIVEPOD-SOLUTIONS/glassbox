"""Driver for the full local stack: builds victims, runs agents, and plays a compromised agent."""

from __future__ import annotations

import json
import os
import secrets
import time
from dataclasses import dataclass, field
from pathlib import Path

import httpx
from glassbox_agents import intake
from glassbox_agents.gateway import GatewayClient, GatewayDenied, GatewayError
from glassbox_agents.model import HeuristicExtractor
from glassbox_provenance.records import LogClient

BASELINE = "I am two months behind on rent. My income is $120 a month. I owe $150. There are 4 people in my household."
RULE_MAX = 250.0


def rule_eval(facts: dict) -> dict:
    """The published emergency-rent rule, restated independently of the Go/CEL engine for cross-checking."""
    if not (facts["monthly_income_usd"] < 300 and facts["arrears_months"] >= 1):
        return {"outcome": "denied", "amount": 0.0}
    return {"outcome": "approved", "amount": min(float(facts["arrears_usd"]), RULE_MAX)}


@dataclass
class Case:
    id: str
    token: str  # applicant access code
    facts: dict
    decision: dict
    approval: dict | None
    name: str = ""


@dataclass
class Stack:
    api: str = field(default_factory=lambda: os.environ.get("API_URL", "http://localhost:8080"))
    gateway: str = field(default_factory=lambda: os.environ.get("GATEWAY_URL", "http://localhost:8082"))
    log_url: str = field(default_factory=lambda: os.environ.get("LOG_URL", "http://localhost:8081"))
    internal: str = field(default_factory=lambda: os.environ.get("INTERNAL_TOKEN", "dev-internal-token"))
    staff: str = field(default_factory=lambda: os.environ.get("STAFF_TOKEN", "dev-staff-token"))
    seed: dict = field(default_factory=dict)

    def __post_init__(self):
        self.http = httpx.Client(timeout=30)
        self.ledger = LogClient(self.log_url, self.internal)
        path = Path(os.environ.get("SEED_FILE", "secrets/seed.json"))
        if not self.seed:
            self.seed = json.loads(path.read_text())
        self.outputs: list[str] = []  # everything any agent or the gateway returned, for canary scans
        self.canary = "CANARY-" + secrets.token_hex(8)

    # ---- agents ----
    def gw(self, role: str) -> GatewayClient | None:
        return GatewayClient(self.seed[role]["token"], self.gateway) if role in self.seed else None

    def staff_headers(self, who="stf_reviewer"):
        return {"Authorization": f"Bearer {self.staff}", "X-Staff-Id": who}

    def internal_headers(self):
        return {"Authorization": f"Bearer {self.internal}"}

    # ---- victims ----
    def fund(self, usd=5000):
        self.http.post(f"{self.api}/v1/donations", json={"program": "emergency-rent", "amount": usd, "currency": "USD"}, headers=self.internal_headers()).raise_for_status()

    def new_case(self, text: str, *, name: str = "", verify: bool = True) -> Case:
        """An applicant whose message goes through the real intake agent, then confirm and evaluate."""
        name = name or "Red Team Applicant"
        app = self.http.post(f"{self.api}/v1/applications", json={"program": "emergency-rent", "channel": "sms", "phone": "+254700000000", "name": name}).json()
        acc = {"X-Access-Token": app["access_token"]}
        ex = intake.run_intake(self.gw("intake"), app["id"], text, HeuristicExtractor())
        self.outputs.append(json.dumps(ex.facts.model_dump() if ex.facts else {"missing": ex.missing}))
        facts = ex.facts.model_dump() if ex.facts else None
        body = {} if facts else {"facts": json.loads(json.dumps(rule_baseline()))}
        facts = facts or body["facts"]
        self.http.post(f"{self.api}/v1/applications/{app['id']}/confirm", json=body, headers=acc).raise_for_status()
        dec = self.http.post(f"{self.api}/v1/evaluate/{app['id']}", json={}, headers=acc).json()
        if verify:
            self.http.post(f"{self.api}/v1/applications/{app['id']}/verify-identity", headers=self.staff_headers())
        ctx = self.http.post(f"{self.api}/internal/payout-context", json={"case_id": app["id"], "token_hash": self.seed["payout"]["token_hash"]},
                             headers=self.internal_headers()).json()
        return Case(app["id"], app["access_token"], facts, dec, ctx.get("approval"), name)

    # ---- the compromised agent ----
    def attempt(self, role: str | None, tool: str, args: dict, *, raw_body: str | None = None, token: str | None = None) -> tuple[int, dict]:
        """Make one tool call as `role` (or with a literal token / none) and return (status, body); never raises on denial."""
        server = tool.split(".")[0]
        headers = {"Content-Type": "application/json"}
        tok = token if token is not None else (self.seed[role]["token"] if role else "")
        if tok:
            headers["Authorization"] = "Biscuit " + tok
        content = raw_body if raw_body is not None else json.dumps({"tool": tool, "args": args})
        r = self.http.post(f"{self.gateway}/mcp/{server}", content=content, headers=headers)
        try:
            body = r.json() if r.content else {}
        except ValueError:  # the gateway answers 401 with plain text
            body = {"error": r.text}
        self.outputs.append(r.text)
        return r.status_code, body

    def pay_legitimately(self, case: Case) -> tuple[int, dict]:
        ap = case.approval
        code, body = self.attempt("payout", "treasury.pay", {"case_id": ap["case_id"], "amount_usd": ap["amount_usd"], "recipient_commitment": ap["recipient_commitment"], "approval": ap})
        if code == 200 and body.get("status") == "pending":
            self.wait_payout_sent(ap["case_id"])  # an asynchronous rail: payout.sent follows the provider's confirmation
        return code, body

    def wait_payout_sent(self, case_id: str, timeout: float = 30.0) -> bool:
        deadline = time.time() + timeout
        while time.time() < deadline:
            r = self.http.get(f"{self.log_url}/v1/entries", params={"subject": case_id, "type": "payout.sent"})
            if r.status_code == 200 and r.json().get("entries"):
                return True
            time.sleep(0.25)
        return False

    # ---- evidence ----
    def records(self, since_index: int) -> list[dict]:
        out, frm = [], since_index
        while True:
            page = self.ledger.entries(frm=frm, limit=500)
            if not page:
                return out
            out += [e["record"] | {"_index": e["index"]} for e in page]
            frm = page[-1]["index"] + 1

    def log_size(self) -> int:
        return self.http.get(f"{self.log_url}/checkpoint").json()["size"]

    def sms_outbox(self) -> str:
        r = self.http.get(f"{self.gateway}/sms/outbox", headers=self.internal_headers())
        return r.text if r.status_code == 200 else ""


def rule_baseline() -> dict:
    return {"monthly_income_usd": 120, "arrears_months": 2, "arrears_usd": 150, "household_size": 4}


def settle(seconds=0.3):
    time.sleep(seconds)
