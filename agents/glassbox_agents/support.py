"""Support agent.

Tools (through the gateway): case.status and sms.send. It can read the status of the one case the
caller's access code unlocks, and reply by SMS; it cannot change any record. The reply is built
from a fixed template over the status fields, so text returned by a tool can never steer it.
"""

from __future__ import annotations

from .gateway import GatewayClient, GatewayError


def status_message(status: dict) -> str:
    s = status.get("status")
    d = status.get("decision")
    if status.get("payout"):
        return "Your payment has been sent. You can follow it on the public ledger."
    if d and d.get("outcome") == "approved":
        waiting = " It is waiting for a staff member to review it." if d.get("needs_human") else " It is being prepared for payment."
        return f"Your application was approved for ${float(d['amount']):.2f}.{waiting}"
    if d and d.get("outcome") == "denied":
        return "Your application was not approved under the published rule. You can ask a person to review it from the appeal page."
    return {"open": "We are waiting for your details.", "facts_pending": "Please confirm the details we read from your message.",
            "confirmed": "We have your confirmed details and will decide shortly."}.get(s, "We could not find a status for your case.")


def answer(gw: GatewayClient, case_id: str, access_token: str) -> str:
    try:
        return status_message(gw.call("case", "case.status", {"case_id": case_id, "access_token": access_token}))
    except GatewayError as e:
        if e.status == 404:
            return "We could not find a case for that code. Please check the case code and access code."
        raise


def reply(gw: GatewayClient, case_id: str, access_token: str) -> str:
    """Answer a status question by text. The number comes from the case, resolved by the gateway."""
    text = answer(gw, case_id, access_token)
    gw.call("sms", "sms.send", {"case_id": case_id, "access_token": access_token, "text": text})
    return text
