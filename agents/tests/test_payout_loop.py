from glassbox_agents.gateway import GatewayDenied, GatewayError
from glassbox_agents.payout_loop import MAX_ATTEMPTS, RETRY_AFTER_SECS, LoopState, tick


def approval(case):
    return {"case_id": case, "amount_usd": 40, "recipient_commitment": "sha256:" + "a" * 64}


class Gw:
    """A fake gateway: approval.pending lists `pending`; treasury.pay does what `outcome[case]` says."""

    def __init__(self, pending, outcome):
        self.pending, self.outcome, self.pays = pending, outcome, []

    unverified: set = set()

    def call(self, server, tool, args):
        if tool == "approval.pending":
            return {"pending": [{"approval": approval(c), "recipient_verified": c not in self.unverified} for c in self.pending]}
        self.pays.append(args["case_id"])
        out = self.outcome[args["case_id"]]
        if isinstance(out, Exception):
            raise out
        return out


def test_a_waiting_approval_is_paid_once():
    gw, lines = Gw(["c1"], {"c1": {"tx_ref": "TX1"}}), []
    state = LoopState()
    assert tick(state, gw, say=lines.append) == 1
    assert tick(state, gw, say=lines.append) == 0  # still listed (the API has not caught up): not paid twice
    assert gw.pays == ["c1"] and "reference TX1" in lines[0]


def test_a_refusal_is_final_and_not_asked_again():
    gw = Gw(["c1"], {"c1": GatewayDenied(7, "denied", "amount_cap")})
    state, lines = LoopState(), []
    tick(state, gw, say=lines.append)
    tick(state, gw, say=lines.append)
    assert gw.pays == ["c1"] and "amount_cap" in lines[0] and "record 7" in lines[0]


def test_a_failure_is_retried_after_a_pause_and_then_given_up():
    gw = Gw(["c1"], {"c1": GatewayError(502, "chain down")})
    state, lines, t = LoopState(), [], [0.0]
    tick(state, gw, now=lambda: t[0], say=lines.append)
    t[0] += 1
    tick(state, gw, now=lambda: t[0], say=lines.append)
    assert len(gw.pays) == 1  # too soon
    for _ in range(MAX_ATTEMPTS + 2):
        t[0] += RETRY_AFTER_SECS + 1
        tick(state, gw, now=lambda: t[0], say=lines.append)
    assert len(gw.pays) == MAX_ATTEMPTS  # then left alone


def test_an_unknown_outcome_is_never_given_up_on():
    gw = Gw(["c1"], {"c1": GatewayError(504, "payout outcome unknown, it stays reserved")})
    state, lines, t = LoopState(), [], [0.0]
    for _ in range(MAX_ATTEMPTS * 3):
        tick(state, gw, now=lambda: t[0], say=lines.append)
        t[0] += RETRY_AFTER_SECS + 1
    assert len(gw.pays) == MAX_ATTEMPTS * 3  # a payment that may have happened is asked about for as long as it takes
    assert all(line.startswith("UNKNOWN") for line in lines)


def test_one_bad_case_does_not_stop_the_others():
    gw = Gw(["bad", "good"], {"bad": GatewayDenied(None, "denied", "approval_valid"), "good": {"tx_ref": "T"}})
    assert tick(LoopState(), gw, say=lambda _: None) == 1


def test_a_pending_payment_is_reported_as_pending():
    gw, lines = Gw(["c1"], {"c1": {"status": "pending"}}), []
    tick(LoopState(), gw, say=lines.append)
    assert lines[0].startswith("PENDING")


def test_an_unverified_recipient_is_waited_for_not_refused_then_paid_once_verified():
    gw, lines, state = Gw(["c1"], {"c1": {"tx_ref": "TX"}}), [], LoopState()
    gw.unverified = {"c1"}
    for _ in range(3):
        assert tick(state, gw, say=lines.append) == 0
    assert gw.pays == [] and len([ln for ln in lines if ln.startswith("WAITING")]) == 1  # said once, asked the gateway never
    gw.unverified = set()  # staff verify the recipient
    assert tick(state, gw, say=lines.append) == 1 and gw.pays == ["c1"]
