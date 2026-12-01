"""Run the payout agent continuously: `python -m glassbox_agents.payout_loop`.

The demo pays once. This is the same agent kept running, for testing the web app by hand (staff approve a
case in the browser, and a few seconds later the money moves). Each poll lists the signed approvals that are
waiting and passes every one through the gateway exactly as `payout.run_payout` does.

A case whose recipient staff have not yet verified is skipped (the API says so with `recipient_verified`) and picked up
once they have. A refusal is final: the gateway has logged it (gateway.block) and asking again would only log it again, so a
refused case is left alone for the rest of this process. A failure (the gateway, the chain or the case API
was unavailable, or a payment that did not complete) is retried a few times with a pause, then left alone and
reported. A payment whose outcome the gateway could not determine (504) is never given up on: it may have happened,
and asking again is how it is settled. Nothing here decides anything or chooses a recipient: the approval, and the delegation's caps and
recipient checks, are the gateway's.
"""

from __future__ import annotations

import os
import sys
import time
from dataclasses import dataclass, field
from typing import Callable

from . import credentials, payout
from .gateway import GatewayClient, GatewayDenied, GatewayError

MAX_ATTEMPTS = 3
RETRY_AFTER_SECS = 20.0


@dataclass
class LoopState:
    refused: set[str] = field(default_factory=set)
    failures: dict[str, tuple[int, float]] = field(default_factory=dict)  # case id -> (attempts, last attempt)
    paid: set[str] = field(default_factory=set)
    waiting: set[str] = field(default_factory=set)  # told the operator once that this case awaits identity verification


def _say(line: str) -> None:
    print(line, flush=True)  # the loop's output goes to a file or a pipe: unflushed lines would not show until much later


def tick(state: LoopState, client: GatewayClient, reader: GatewayClient | None = None, now: Callable[[], float] = time.monotonic,
         say: Callable[[str], None] = _say) -> int:
    """One poll. Returns the number of payments completed."""
    done = 0
    for item in payout.pending(reader or client):
        ap = item["approval"]
        case = ap["case_id"]
        if case in state.refused or case in state.paid:
            continue
        if item.get("recipient_verified") is False:
            # Staff have not verified the recipient yet. Paying now would only be refused (and logged as a block),
            # and a refusal is final here, so wait: the next poll sees the case once it is verified.
            if case not in state.waiting:
                state.waiting.add(case)
                say(f"WAITING  {case}: approved, waiting for staff to verify the recipient's identity")
            continue
        attempts, last = state.failures.get(case, (0, 0.0))
        if attempts >= MAX_ATTEMPTS or (attempts and now() - last < RETRY_AFTER_SECS):
            continue
        try:
            res = payout.pay(client, ap)
        except GatewayDenied as e:
            state.refused.add(case)
            say(f"REFUSED  {case}: {e.failed_check or e} (gateway.block record {e.log_index})")
        except GatewayError as e:
            if e.status == 504:
                # The gateway could not tell whether the payment happened (it may still land). That is not a
                # failure to give up on: the payout stays pending and is resumed, so keep asking, with a pause.
                state.failures[case] = (min(attempts + 1, MAX_ATTEMPTS - 1), now())
                say(f"UNKNOWN  {case}: {e} (not given up on; it will be checked again)")
            else:
                state.failures[case] = (attempts + 1, now())
                say(f"FAILED   {case}: {e} (attempt {attempts + 1} of {MAX_ATTEMPTS})")
        else:
            state.paid.add(case)
            done += 1
            if res.get("status") == "pending":
                say(f"PENDING  {case}: accepted, waiting for the provider to confirm")
            else:
                say(f"PAID     {case}: ${ap.get('amount_usd')} reference {res.get('tx_ref', '?')}")
    return done


def main() -> None:
    seed = credentials.load_seed()
    try:
        pay_gw = GatewayClient(credentials.agent_token("payout", seed=seed))
        reader = credentials.gateway_client("payout_reader", seed=seed)
    except Exception as e:  # a missing seed or secret: say so plainly instead of a traceback
        sys.exit(f"payout loop: {e}")
    poll = float(os.environ.get("PAYOUT_POLL_SECONDS", "3"))
    state = LoopState()
    print(f"payout agent running: polling every {poll:g}s for signed approvals (Ctrl-C to stop)", flush=True)
    while True:
        try:
            tick(state, pay_gw, reader)
        except (GatewayError, GatewayDenied) as e:
            print(f"payout loop: could not list approvals: {e}", flush=True)
        except Exception as e:  # the gateway is restarting, the network blipped: keep going
            print(f"payout loop: {type(e).__name__}: {e}", flush=True)
        time.sleep(poll)


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        pass
