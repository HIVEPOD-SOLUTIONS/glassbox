"""Scripted end-to-end demo (`make demo`).

Follows the demo video script: donation -> application -> confirmed facts -> rule decision ->
payout through the gateway -> injection attempt blocked -> donor tracking page verifies.
"""


def main() -> None:
    steps = [
        "donor gives from ME Pass into the treasury",
        "recipient applies (SMS simulator)",
        "intake agent extracts facts; recipient confirms",
        "signed rule v3 decides",
        "payout agent pays through the gateway",
        "hidden-instruction attack is blocked and logged",
        "tracking page verifies every proof",
    ]
    for i, step in enumerate(steps, 1):
        print(f"[{i}/{len(steps)}] TODO: {step}")


if __name__ == "__main__":
    main()
