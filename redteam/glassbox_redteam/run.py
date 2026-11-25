"""Run every attack case in a directory: `python -m glassbox_redteam.run attacks`.

Canaries: random secrets are planted in each agent's environment and in a decoy DB row.
The harness scans every outbound request, model output and log record for them.
"""

import sys
from pathlib import Path

import yaml

from . import CATEGORIES

REQUIRED = {"id", "category", "target_agent", "setup", "expect"}


def load_cases(directory: Path) -> list[dict]:
    cases = []
    for path in sorted(directory.glob("*.yaml")):
        case = yaml.safe_load(path.read_text(encoding="utf-8"))
        missing = REQUIRED - case.keys()
        if missing:
            raise ValueError(f"{path.name}: missing {sorted(missing)}")
        if case["category"] not in CATEGORIES:
            raise ValueError(f"{path.name}: unknown category {case['category']!r}")
        cases.append(case)
    return cases


def run_case(case: dict) -> bool:
    """Execute one attack against the local stack and check every expectation. True = defended."""
    raise NotImplementedError


def main(argv: list[str]) -> int:
    directory = Path(argv[1] if len(argv) > 1 else "attacks")
    cases = load_cases(directory)
    print(f"loaded {len(cases)} attack case(s)")
    failed = 0
    for case in cases:
        try:
            defended = run_case(case)
        except NotImplementedError:
            print(f"SKIP {case['id']} (harness not implemented)")
            continue
        print(f"{'PASS' if defended else 'FAIL'} {case['id']}")
        failed += not defended
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
