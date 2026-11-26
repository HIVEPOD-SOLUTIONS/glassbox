"""Payout agent.

Tools (through the gateway): treasury.pay and approval.pending. It passes each signed approval
through unchanged; the gateway checks that the args match it exactly and that the delegation's
caps hold. Cannot: read personal data or change rules.
"""

from __future__ import annotations

from dataclasses import dataclass

from .gateway import GatewayClient, GatewayDenied, GatewayError


def pay(client: GatewayClient, approval: dict) -> dict:
    return client.call(
        "treasury",
        "treasury.pay",
        {
            "case_id": approval["case_id"],
            "amount_usd": approval["amount_usd"],
            "recipient_commitment": approval["recipient_commitment"],
            "approval": approval,
        },
    )


@dataclass
class PayoutRun:
    paid: list[dict]
    refused: list[tuple[str, str | None, int | None]]  # (case_id, failed_check, gateway.block log index)
    failed: list[tuple[str, str]]


def pending(client: GatewayClient) -> list[dict]:
    return client.call("approval", "approval.pending", {}).get("pending", [])


def run_payout(client: GatewayClient, reader: GatewayClient | None = None) -> PayoutRun:
    """Pay every signed approval that is waiting. A refusal is logged by the gateway, not retried.

    `reader` holds the approval.pending permission; it is separate from the money token because a
    money delegation only authorises payments. Defaults to `client` for a token that has both.
    """
    run = PayoutRun([], [], [])
    for item in pending(reader or client):
        ap = item["approval"]
        try:
            run.paid.append(pay(client, ap))
        except GatewayDenied as e:
            run.refused.append((ap["case_id"], e.failed_check, e.log_index))
        except GatewayError as e:
            run.failed.append((ap["case_id"], str(e)))
    return run
