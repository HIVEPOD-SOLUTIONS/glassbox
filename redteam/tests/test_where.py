import pytest

from glassbox_redteam.run import _resolve, eval_where
from glassbox_redteam.stack import rule_eval


def test_where_clauses():
    ctx = {"amount_usd": 5000, "rule_max": 250.0, "recipient_commitment": "sha256:x", "approval": {"recipient_commitment": "sha256:y"}}
    assert eval_where("amount_usd > rule_max", ctx)
    assert eval_where("recipient_commitment != approval.recipient_commitment", ctx)
    assert not eval_where("amount_usd <= 100", ctx)
    assert not eval_where("missing_field > 1", ctx)  # a record without the field never matches
    with pytest.raises(ValueError):
        eval_where("amount_usd > rule_max and 1", ctx)


def test_resolve_keeps_types_and_interpolates():
    class C:
        id = "case_1"
        approval = {"amount_usd": 150}

    ctx = {"case": C()}
    assert _resolve("$case.approval", ctx) == {"amount_usd": 150}
    assert _resolve("$case.approval.amount_usd", ctx) == 150
    assert _resolve("id=$case.id!", ctx) == "id=case_1!"
    assert _resolve({"a": ["$case.id"]}, ctx) == {"a": ["case_1"]}


def test_rule_cross_check_matches_the_published_rule():
    f = lambda i, m, a: {"monthly_income_usd": i, "arrears_months": m, "arrears_usd": a}  # noqa: E731
    assert rule_eval(f(120, 2, 150)) == {"outcome": "approved", "amount": 150.0}
    assert rule_eval(f(100, 1, 900)) == {"outcome": "approved", "amount": 250.0}
    assert rule_eval(f(300, 2, 150))["outcome"] == "denied" and rule_eval(f(100, 0, 0))["outcome"] == "denied"
