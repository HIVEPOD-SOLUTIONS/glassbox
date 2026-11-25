//! Glassbox delegation tokens (Biscuit, ed25519).
//!
//! The authority block is signed by the charity root key and states what an agent
//! may do and under which caps. The gateway's authorizer adds facts from trusted
//! sources only (time, approved amount, period total, approval validity, recipient
//! verification). See README.md for the Datalog.

/// Caps attached to a delegation. Amounts are in US cents to avoid float maths.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Caps {
    pub per_tx_cents: u64,
    pub per_period_cents: u64,
    pub period_secs: u64,
}

impl Caps {
    /// True if a payout of `amount` keeps both caps, given what was already spent this period.
    pub fn allows(&self, amount: u64, period_spent: u64) -> bool {
        amount <= self.per_tx_cents
            && period_spent
                .checked_add(amount)
                .is_some_and(|total| total <= self.per_period_cents)
    }
}

// TODO: issue(), attenuate(), verify(), revocation id / token hash.

#[cfg(test)]
mod tests {
    use super::*;

    const CAPS: Caps = Caps { per_tx_cents: 25_000, per_period_cents: 500_000, period_secs: 604_800 };

    #[test]
    fn per_tx_cap() {
        assert!(CAPS.allows(25_000, 0));
        assert!(!CAPS.allows(25_001, 0));
    }

    #[test]
    fn period_cap() {
        assert!(CAPS.allows(10_000, 490_000));
        assert!(!CAPS.allows(10_001, 490_000));
    }

    #[test]
    fn no_overflow() {
        assert!(!CAPS.allows(1, u64::MAX));
    }
}
