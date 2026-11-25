"""Payout agent.

Tool (through the gateway): treasury.pay. It passes the signed approval through unchanged;
the gateway and the treasury contract both check that the args match it exactly.
Cannot: read personal data or change rules.
"""

from .gateway import GatewayClient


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
