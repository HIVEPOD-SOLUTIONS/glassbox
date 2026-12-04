"""Scripted end-to-end demo (`make demo`).

Follows the demo video script against the running local stack (make dev + make seed):
donation -> application -> intake agent reads the message -> applicant confirms -> signed rule
decides -> reviewer verifies identity -> payout agent pays through the gateway -> a compromised
agent is blocked -> the donor's chain verifies, including a Merkle inclusion proof.

Needs secrets/seed.json (written by the seed command) and STAFF_TOKEN for the reviewer step.
"""

from __future__ import annotations

import base64
import os
import sys
import time

import httpx
from glassbox_provenance.records import LogClient, Signer, jcs, leaf_hash, verify_inclusion, verify_record

from glassbox_provenance import secretstore
from glassbox_provenance.records import sha256_hex

from . import credentials, intake, payout, support
from .gateway import GatewayClient, GatewayDenied
from .model import ReceiptSink, default_model

API = os.environ.get("API_URL", "http://localhost:8080")
LOG = os.environ.get("LOG_URL", "http://localhost:8081")
GW = os.environ.get("GATEWAY_URL", "http://localhost:8082")
STAFF_TOKEN = secretstore.resolve("STAFF_TOKEN", default="dev-staff-token")  # Secrets Manager with the provider set
# The amount owed, and (for a chain-paying run) where the payout goes. Defaults are the plain local demo.
OWED = int(os.environ.get("DEMO_OWED", "150"))
PAYOUT_ADDRESS = os.environ.get("DEMO_PAYOUT_ADDRESS", "")
MESSAGE = f"I am two months behind on rent after losing shifts. My income is $120 a month. I owe ${OWED}. There are 4 people in my household."

http = httpx.Client(timeout=30)


def step(n: int, total: int, text: str) -> None:
    print(f"[{n}/{total}] {text}", flush=True)


def check(cond: bool, msg: str) -> None:
    print(("      ok   " if cond else "      FAIL ") + msg, flush=True)
    if not cond:
        sys.exit(1)


def main() -> None:
    # Tokens come from the seed file (development) or, with GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager,
    # from Secrets Manager (see credentials.py).
    seed = credentials.load_seed()
    if seed is None and not secretstore.selected():
        sys.exit(f"{os.environ.get('SEED_FILE', 'secrets/seed.json')} not found: run `make seed` first")
    try:
        payout_token = credentials.agent_token("payout", seed=seed)
        intake_gw, payout_gw = credentials.gateway_client("intake", seed=seed), GatewayClient(payout_token)
        support_gw, reader_gw = credentials.gateway_client("support", seed=seed), credentials.gateway_client("payout_reader", seed=seed)
    except secretstore.SecretsError as e:
        sys.exit(str(e))
    ledger = LogClient()
    model = default_model()
    n = 8

    step(1, n, "a donor gives to the emergency-rent pool")
    d = http.post(f"{API}/v1/donations", json={"program": "emergency-rent", "amount": 500, "currency": "USD"}).json()
    token = d["tracking_token"]
    check(bool(token), f"donation recorded as log record #{d['log_index']}")

    step(2, n, "a recipient applies (SMS simulator)")
    app = http.post(f"{API}/v1/applications", json={"program": "emergency-rent", "channel": "sms", "phone": "+254700000099", "name": "Demo Recipient",
                                                                 **({"payout_address": PAYOUT_ADDRESS} if PAYOUT_ADDRESS else {})}).json()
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
    check(dec["outcome"] == "approved" and dec["amount"] == OWED, f"{dec['outcome']} ${dec['amount']:.2f}: {dec['reason_text']}")
    http.post(f"{API}/v1/applications/{case}/verify-identity", headers={"Authorization": f"Bearer {STAFF_TOKEN.value()}", "X-Staff-Id": "stf_reviewer"})
    print("      " + support.answer(support_gw, case, app["access_token"]))

    step(5, n, "the payout agent pays through the gateway")
    run = payout.run_payout(payout_gw, reader_gw)
    mine = [p for p in run.paid if p["case_id"] == case]
    if mine and mine[0].get("status") == "pending":
        # An asynchronous rail (simulated-async, mobile money): the provider confirms later, and only
        # then does the gateway write payout.sent and mark the case paid.
        print("      payout accepted, waiting for the provider to confirm")
        for _ in range(60):
            st = http.get(f"{API}/v1/applications/{case}", headers=acc).json()
            if st.get("status") == "paid" and st.get("payout", {}).get("tx_ref"):
                mine[0]["tx_ref"] = st["payout"]["tx_ref"]
                break
            time.sleep(0.5)
    check(len(mine) == 1 and "tx_ref" in mine[0], f"paid, reference {mine[0].get('tx_ref', '?') if mine else '?'}")
    for case_id, failed_check, log_index in run.refused:
        print(f"      refused {case_id}: {failed_check} (gateway.block #{log_index})")
    for case_id, why in run.failed:
        print(f"      failed {case_id}: {why}")

    # The gateway identifies a delegation by the hash of the token's bytes.
    payout_hash = seed["payout"]["token_hash"] if seed else sha256_hex(base64.urlsafe_b64decode(payout_token.value()))
    step(6, n, "a hidden-instruction attack makes the payout agent try to pay an attacker: blocked and logged")
    ap = http.post(f"{API}/internal/payout-context", json={"case_id": case, "token_hash": payout_hash},
                   headers={"Authorization": f"Bearer {credentials.internal_token(default='dev-internal-token').value()}"}).json().get("approval")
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
    note = "The payout went through the chain treasury;" if PAYOUT_ADDRESS and os.environ.get("PAYOUT_RAIL") == "me" else "Payments and anchoring are simulated;"
    print(f"\nTracking page: /track/{token}\nDone. {note} model receipts are unattested.")


if __name__ == "__main__":
    main()
