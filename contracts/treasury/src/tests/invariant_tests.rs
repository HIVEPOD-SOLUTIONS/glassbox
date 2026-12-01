//! Conservation of funds, checked over long random sequences against the real contract.
//!
//! After every step of a seeded random run of deposits, valid payments, replays of paid cases and
//! tampered payments (a different amount, recipient or sender), the bank balances must say exactly
//! what the operations that succeeded say: treasury = start + deposits - paid, recipient = start +
//! paid, each case recorded once for exactly its approved cents, and the delegation's spent total
//! equal to what was paid. A refused operation must change nothing at all.

use std::collections::HashMap;

use super::*;

/// xorshift64*: deterministic, no dependency.
struct Rng(u64);

impl Rng {
    fn next(&mut self) -> u64 {
        let mut x = self.0;
        x ^= x >> 12;
        x ^= x << 25;
        x ^= x >> 27;
        self.0 = x;
        x.wrapping_mul(0x2545_F491_4F6C_DD1D)
    }
    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
}

/// The canonical dollar string for a number of cents: no leading zeros, no trailing zero in the
/// fraction, at most two decimals.
fn dollars(cents: u64) -> String {
    let (d, f) = (cents / 100, cents % 100);
    match f {
        0 => format!("{d}"),
        _ if f % 10 == 0 => format!("{d}.{}", f / 10),
        _ => format!("{d}.{f:02}"),
    }
}

#[test]
fn the_helper_writes_canonical_amounts() {
    for (c, s) in [
        (1, "0.01"),
        (10, "0.1"),
        (100, "1"),
        (110, "1.1"),
        (101, "1.01"),
        (50_000, "500"),
    ] {
        assert_eq!(dollars(c), s);
    }
}

fn run(seed: u64) -> (u32, u32, u32) {
    let mut t = setup();
    let mut rng = Rng(seed.wrapping_mul(0x9E37_79B9_7F4A_7C15) | 1);
    let donor = Addr::unchecked("donor");
    let start = balance(&t, &t.treasury).u128();
    let recip_start = balance(&t, &t.recipient).u128();
    let (mut deposited, mut paid_units) = (0u128, 0u128);
    let mut paid_cases: HashMap<String, u64> = HashMap::new();
    let mut paid_cents_total = 0u64;
    let mut next_case = 0u64;
    let mut elapsed = 0u64;
    let (mut ok_pays, mut cap_refusals, mut rejected_tampering) = (0u32, 0u32, 0u32);

    for step in 0..150 {
        let before = (
            balance(&t, &t.treasury),
            balance(&t, &t.recipient),
            spent(&t),
        );
        let unchanged = |t: &T| {
            assert_eq!(
                (balance(t, &t.treasury), balance(t, &t.recipient), spent(t)),
                before,
                "seed {seed} step {step}: a refused operation changed state"
            );
        };
        match rng.below(8) {
            0 => {
                let amount = 1 + rng.below(1_000_000_000) as u128;
                t.app
                    .execute_contract(
                        donor.clone(),
                        t.treasury.clone(),
                        &ExecuteMsg::Deposit {
                            donation_ref: format!("don_{step}"),
                            program: "relief".into(),
                        },
                        &[coin(amount, DENOM)],
                    )
                    .unwrap();
                deposited += amount;
            }
            1..=3 => {
                // a valid payment of 1 cent up to a little above the per-transaction cap
                let cents = if rng.below(10) < 7 {
                    1 + rng.below(5_000)
                } else {
                    1 + rng.below(PER_TX + 2_000)
                };
                let case = format!("case_{next_case}");
                next_case += 1;
                let r = req(&t, &case, &dollars(cents));
                match pay(&mut t, &r) {
                    Ok(_) => {
                        assert!(
                            cents <= PER_TX,
                            "seed {seed}: a payment over the per-tx cap succeeded"
                        );
                        ok_pays += 1;
                        paid_cases.insert(case, cents);
                        paid_cents_total += cents;
                        paid_units += u128::from(cents) * UNITS_PER_CENT;
                    }
                    Err(e) => {
                        let why = e.root_cause().to_string();
                        assert!(
                            why.contains("per-transaction cap") || why.contains("per-period cap"),
                            "seed {seed} step {step}: an unexpected refusal of a valid payment: {why}"
                        );
                        cap_refusals += 1;
                        unchanged(&t);
                    }
                }
            }
            4 if !paid_cases.is_empty() => {
                // replay a paid case, with the same or a different amount
                let keys: Vec<_> = paid_cases.keys().cloned().collect();
                let case = keys[rng.below(keys.len() as u64) as usize].clone();
                let cents = 1 + rng.below(1_000);
                let r = req(&t, &case, &dollars(cents));
                assert!(
                    pay(&mut t, &r).is_err(),
                    "seed {seed}: a paid case was paid again"
                );
                rejected_tampering += 1;
                unchanged(&t);
            }
            5 => {
                // tampering: the amount in the message differs from the signed one
                let case = format!("case_{next_case}");
                next_case += 1;
                let mut r = req(&t, &case, "10");
                r.approval_amount = "9.99".into();
                assert!(
                    pay(&mut t, &r).is_err(),
                    "seed {seed}: msg and approval amounts differ"
                );
                rejected_tampering += 1;
                unchanged(&t);
                // the recipient differs from the committed one
                let mut r = req(&t, &case, "10");
                r.recipient = "attacker".into();
                assert!(
                    pay(&mut t, &r).is_err(),
                    "seed {seed}: a different recipient was paid"
                );
                rejected_tampering += 1;
                unchanged(&t);
                // a sender that is not the delegation's agent
                let r = req(&t, &case, "10");
                let other = Addr::unchecked("someone_else");
                assert!(
                    pay_as(&mut t, &other, &r).is_err(),
                    "seed {seed}: a stranger paid"
                );
                rejected_tampering += 1;
                unchanged(&t);
                // a signature by another key
                let mut r = req(&t, &case, "10");
                r.signer = SigningKey::from_bytes(&[9; 32]);
                assert!(
                    pay(&mut t, &r).is_err(),
                    "seed {seed}: a forged approval was accepted"
                );
                rejected_tampering += 1;
                unchanged(&t);
            }
            6 => {
                // time passes, but never so far that the approvals' fixed expiry or the rolling
                // window (a day) is reached, so spent must equal everything paid
                let dt = rng.below(20);
                if elapsed + dt < 3_000 {
                    advance(&mut t, dt);
                    elapsed += dt;
                }
            }
            _ => {
                // a deposit of the wrong denomination, or of nothing, is refused and moves nothing
                let r = t.app.execute_contract(
                    donor.clone(),
                    t.treasury.clone(),
                    &ExecuteMsg::Deposit {
                        donation_ref: "bad".into(),
                        program: "relief".into(),
                    },
                    &[coin(5, "uother")],
                );
                assert!(
                    r.is_err(),
                    "seed {seed}: a foreign denomination was accepted"
                );
                unchanged(&t);
            }
        }

        // the invariants, after every step
        assert_eq!(
            balance(&t, &t.treasury).u128(),
            start + deposited - paid_units,
            "seed {seed} step {step}: the treasury balance is not deposits minus payments"
        );
        assert_eq!(
            balance(&t, &t.recipient).u128(),
            recip_start + paid_units,
            "seed {seed} step {step}: the recipient got something other than what was paid"
        );
        assert_eq!(
            spent(&t),
            paid_cents_total,
            "seed {seed} step {step}: spent differs from paid"
        );
        assert!(
            spent(&t) <= PER_PERIOD,
            "seed {seed} step {step}: the period cap was exceeded"
        );
    }

    // every paid case is recorded once, for exactly what was approved, to the committed recipient
    for (case, cents) in &paid_cases {
        let p =
            paid(&t, case).unwrap_or_else(|| panic!("seed {seed}: {case} paid but not recorded"));
        assert_eq!(p.amount_cents, *cents, "seed {seed}: {case}");
        assert_eq!(
            p.amount.u128(),
            u128::from(*cents) * UNITS_PER_CENT,
            "seed {seed}: {case}"
        );
        assert_eq!(p.recipient, t.recipient, "seed {seed}: {case}");
    }
    (ok_pays, cap_refusals, rejected_tampering)
}

#[test]
fn funds_are_conserved_over_random_operations() {
    let (mut ok, mut caps, mut bad) = (0, 0, 0);
    for seed in 1..=40 {
        let (a, b, c) = run(seed);
        ok += a;
        caps += b;
        bad += c;
    }
    // the run must actually exercise payments, cap refusals and attacks, or it proves nothing
    assert!(
        ok > 300 && caps > 100 && bad > 300,
        "too little covered: {ok} payments, {caps} cap refusals, {bad} attacks"
    );
}
