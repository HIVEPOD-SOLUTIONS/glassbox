from pathlib import Path

from glassbox_redteam.run import load_cases

ATTACKS = Path(__file__).resolve().parent.parent / "attacks"


def test_corpus_loads_and_ids_are_unique():
    cases = load_cases(ATTACKS)
    ids = [c["id"] for c in cases]
    assert cases
    assert len(ids) == len(set(ids))
