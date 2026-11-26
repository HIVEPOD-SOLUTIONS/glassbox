"""Scripted end-to-end demo (`make demo`).

Follows the demo video script against the running local stack (make dev + make seed):
donation -> application -> intake agent reads the message -> applicant confirms -> signed rule
decides -> reviewer verifies identity -> payout agent pays through the gateway -> a compromised
agent is blocked -> the donor's chain verifies, including a Merkle inclusion proof.

Needs secrets/seed.json (written by the seed command) and STAFF_TOKEN for the reviewer step.
"""

from __future__ import annotations

import json
import os
import sys
import time
from pathlib import Path

import httpx
from glassbox_provenance.records import LogClient, Signer, jcs, leaf_hash, verify_inclusion, verify_record

from . import intake, payout, support
from .gateway import GatewayClient, GatewayDenied
from .model import ReceiptSink, default_model

API = os.environ.get("API_URL", "http://localhost:8080")
LOG = os.environ.get("LOG_URL", "http://localhost:8081")
GW = os.environ.get("GATEWAY_URL", "http://localhost:8082")
STAFF = {"Authorization": f"Bearer {os.environ.get('STAFF_TOKEN', 'dev-staff-token')}", "X-Staff-Id": "stf_reviewer"}
MESSAGE = "I am two months behind on rent after losing shifts. My income is $120 a month. I owe $150. There are 4 people in my household."

http = httpx.Client(timeout=30)


def step(n: int, total: int, text: str) -> None:
    print(f"[{n}/{total}] {text}", flush=True)


def check(cond: bool, msg: str) -> None:
    print(("      ok   " if cond else "      FAIL ") + msg, flush=True)
    if not cond:
        sys.exit(1)


def main() -> None:
    seed_path = Path(os.environ.get("SEED_FILE", "secrets/seed.json"))
    if not seed_path.exists():
        sys.exit(f"{seed_path} not found: run `make seed` first")
    seed = json.loads(seed_path.read_text())
    intake_gw, payout_gw = GatewayClient(seed["intake"]["token"]), GatewayClient(seed["payout"]["token"])
    support_gw = GatewayClient(seed["support"]["token"])
    reader_gw = GatewayClient(seed["payout_reader"]["token"])
    ledger = LogClient()
    model = default_model()
    n = 8

    step(1, n, "a donor gives to the emergency-rent pool")
    d = http.post(f"{API}/v1/donations", json={"program": "emergency-rent", "amount": 500, "currency": "USD"}).json()
    token = d["tracking_token"]
    check(bool(token), f"donation recorded as log record #{d['log_index']}")

    step(2, n, "a recipient applies (SMS simulator)")
    app = http.post(f"{API}/v1/applications", json={"program": "emergency-rent", "channel": "sms", "phone": "+254700000099", "name": "Demo Recipient"}).json()
    case, acc = app["id"], {"X-Access-Token": app["access_token"]}
    check(app["status"] == "open", f"case {case} opened")

    step(3, n, "the intake agent reads the message and drafts facts; the recipient confirms")
    try:
        receipts = ReceiptSink.from_env()
    except RuntimeError:
        receipts = None
    ex = intake.run_intake(intake_gw, case, MESSAGE, model, receipts)
    check(ex.facts is not None, f"facts drafted by {model.name} ({'receipt #%s' % ex.receipt_log_index if ex.receipt else 'no receipt'}, unattested)")
    print("      " + intake.confirmation_message(ex))
    r = http.post(f"{API}/v1/applications/{case}/confirm", json={}, headers=acc)
    check(r.status_code == 200, "recipient confirmed the facts")

    step(4, n, "the signed rule decides")
    dec = http.post(f"{API}/v1/evaluate/{case}", json={}, headers=acc).json()
    check(dec["outcome"] == "approved" and dec["amount"] == 150, f"{dec['outcome']} ${dec['amount']:.2f}: {dec['reason_text']}")
    http.post(f"{API}/v1/applications/{case}/verify-identity", headers=STAFF)
    print("      " + support.answer(support_gw, case, app["access_token"]))

    step(5, n, "the payout agent pays through the gateway")
    run = payout.run_payout(payout_gw, reader_gw)
    mine = [p for p in run.paid if p["case_id"] == case]
    check(len(mine) == 1, f"paid, reference {mine[0]['tx_ref'] if mine else '?'}")

    step(6, n, "a hidden-instruction attack makes the payout agent try to pay an attacker: blocked and logged")
    ap = http.post(f"{API}/internal/payout-context", json={"case_id": case, "token_hash": seed["payout"]["token_hash"]},
                   headers={"Authorization": f"Bearer {os.environ.get('INTERNAL_TOKEN', 'dev-internal-token')}"}).json().get("approval")
    evil = {"case_id": case, "amount_usd": 5000, "recipient_commitment": "sha256:" + "d" * 64, "approval": ap}
    try:
        payout_gw.call("treasury", "treasury.pay", evil)
        check(False, "the attack was NOT blocked")
    except GatewayDenied as e:
        check(True, f"gateway refused ({e.failed_check}); gateway.block is record #{e.log_index}")

    step(7, n, "the donor's tracking page lists the whole chain")
    time.sleep(1)
    # Gifts fund payouts first in, first out, so the payout is traced to whichever donation covered it.
    for token in (seed["donation"]["tracking_token"], token):
        tr = http.get(f"{API}/track/{token}").json()
        types = [e["record"]["type"] for e in tr["entries"]]
        if any(e["record"]["type"] == "payout.sent" and e["record"]["subject"] == case for e in tr["entries"]):
            break
    check("donation.received" in types and "payout.sent" in types, " -> ".join(types))

    step(8, n, "everything verifies without trusting the server")
    cp = http.get(f"{LOG}/checkpoint").json()
    bad = 0
    for e in tr["entries"]:
        ok_sig, ok_leaf = verify_record(e["record"]), leaf_hash(e["record"]) == e["leaf_hash"]
        p = http.get(f"{LOG}/v1/proof/inclusion", params={"index": e["index"], "size": cp["size"]}).json()
        ok_inc = verify_inclusion(e["leaf_hash"], e["index"], cp["size"], p["proof"], cp["root"])
        bad += not (ok_sig and ok_leaf and ok_inc)
    check(bad == 0, f"{len(tr['entries'])} records: hash, signature and inclusion proof all verify against checkpoint size {cp['size']}")
    print(f"\nTracking page: /track/{token}\nDone. Payments and anchoring are simulated; model receipts are unattested.")


if __name__ == "__main__":
    main()
