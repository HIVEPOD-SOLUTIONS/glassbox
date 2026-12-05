//! Glassbox delegation tokens (Biscuit, ed25519), interoperable with `lib/delegation` (Go).
//!
//! The authority block is signed by the charity root key and states what an agent may do and under
//! which caps. The gateway's authorizer adds facts from trusted sources only (time, approved
//! amount, period total, approval validity, recipient verification). See README.md for the Datalog.
//!
//! Interop: tokens issued by Go (`biscuit-go/v2` v2.2.0) are read, verified and authorized by
//! [`authorize`] with the same verdicts, and the authority block written by [`issue`] is the same
//! Datalog (same facts, same checks, same order). Both directions are covered for Go-to-Rust by
//! `tests/vectors.rs`; Rust-to-Go is checked only structurally (see the README).
//!
//! All money amounts are integer US cents, because Datalog integers are `i64`.

use std::fmt;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use biscuit_auth::builder::{AuthorizerBuilder, BlockBuilder, Check, Fact};
use biscuit_auth::error::{self, FailedCheck as BiscuitFailedCheck, Logic};
use biscuit_auth::macros::{check, fact, policy, rule};
use biscuit_auth::{AuthorizerLimits, Biscuit, UnverifiedBiscuit};
use sha2::{Digest, Sha256};

pub use biscuit_auth::{Algorithm, KeyPair, PrivateKey, PublicKey};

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

/// What a token grants: tools plus (for money tokens) the caps. Mirrors Go's `delegation.Caps`.
///
/// `per_tx_cents > 0` marks a money token: it also requires a valid approval and a verified
/// recipient, and needs a period cap and length.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct TokenCaps {
    /// `server.operation`, e.g. `treasury.pay`, `sms.send`.
    pub tools: Vec<String>,
    pub per_tx_cents: u64,
    pub per_period_cents: u64,
    pub period_secs: u64,
}

impl TokenCaps {
    /// A token that moves money (and so requires an approval and a verified recipient).
    pub fn money(&self) -> bool {
        self.per_tx_cents > 0
    }

    /// The money caps, or `None` for a non-money token.
    pub fn caps(&self) -> Option<Caps> {
        self.money().then_some(Caps {
            per_tx_cents: self.per_tx_cents,
            per_period_cents: self.per_period_cents,
            period_secs: self.period_secs,
        })
    }
}

/// Why a token operation failed outside of authorization (see [`Verdict`] for that).
#[derive(Debug)]
pub enum Error {
    /// Bad input to [`issue`] or [`attenuate`].
    Invalid(String),
    /// The Biscuit library refused the operation.
    Biscuit(error::Token),
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Error::Invalid(m) => f.write_str(m),
            Error::Biscuit(e) => write!(f, "biscuit: {e}"),
        }
    }
}

impl std::error::Error for Error {}

impl From<error::Token> for Error {
    fn from(e: error::Token) -> Self {
        Error::Biscuit(e)
    }
}

/// The check that stopped a request. `as_str` gives the names the Go code uses.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum FailedCheck {
    TokenSignature,
    TokenMalformed,
    ToolName,
    AmountCap,
    PeriodCap,
    ApprovalValid,
    RecipientVerified,
    Expired,
    NoMatchingRight,
}

impl FailedCheck {
    pub fn as_str(self) -> &'static str {
        match self {
            FailedCheck::TokenSignature => "token_signature",
            FailedCheck::TokenMalformed => "token_malformed",
            FailedCheck::ToolName => "tool_name",
            FailedCheck::AmountCap => "amount_cap",
            FailedCheck::PeriodCap => "period_cap",
            FailedCheck::ApprovalValid => "approval_valid",
            FailedCheck::RecipientVerified => "recipient_verified",
            FailedCheck::Expired => "expired",
            FailedCheck::NoMatchingRight => "no_matching_right",
        }
    }

    /// Same keyword matching, in the same priority order, as Go's `classify`: the first of
    /// amount, period, approval, recipient, time found anywhere in the failed checks wins.
    fn classify(failed: &str) -> FailedCheck {
        if failed.contains("amount_cents") {
            FailedCheck::AmountCap
        } else if failed.contains("period_total_cents") {
            FailedCheck::PeriodCap
        } else if failed.contains("approval_valid") {
            FailedCheck::ApprovalValid
        } else if failed.contains("recipient_verified") {
            FailedCheck::RecipientVerified
        } else if failed.contains("time(") {
            FailedCheck::Expired
        } else {
            FailedCheck::NoMatchingRight
        }
    }
}

impl fmt::Display for FailedCheck {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// Facts the gateway established from trusted sources for one call.
#[derive(Debug, Clone)]
pub struct Request {
    /// `server.operation`.
    pub tool: String,
    pub now: SystemTime,
    /// From the signed approval, never from agent arguments.
    pub amount_cents: Option<i64>,
    /// Rolling total including this payout.
    pub period_total_cents: Option<i64>,
    pub approval_valid: bool,
    pub recipient_verified: bool,
}

/// Result of authorizing one call. `failed_check` is `None` when the call is allowed.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Verdict {
    /// The agent DID named in the token (set when allowed).
    pub agent: String,
    pub failed_check: Option<FailedCheck>,
    /// Human-readable detail for a denial.
    pub error: Option<String>,
}

impl Verdict {
    pub fn allowed(&self) -> bool {
        self.failed_check.is_none() && self.error.is_none()
    }

    /// The Go-compatible check name, or an empty string when allowed.
    pub fn failed_check_name(&self) -> &'static str {
        self.failed_check.map_or("", FailedCheck::as_str)
    }

    fn deny(check: FailedCheck, err: impl fmt::Display) -> Self {
        Verdict {
            agent: String::new(),
            failed_check: Some(check),
            error: Some(err.to_string()),
        }
    }
}

/// Splits `treasury.pay` into `("treasury", "pay")`. Like Go, only the first dot splits.
pub fn tool_right(tool: &str) -> Result<(&str, &str), Error> {
    match tool.split_once('.') {
        Some((s, o)) if !s.is_empty() && !o.is_empty() && !tool.contains([' ', '"']) => Ok((s, o)),
        _ => Err(Error::Invalid(format!(
            "tool {tool:?} must look like server.operation"
        ))),
    }
}

// The `fact!`, `check!` and `authorizer!` macros keep their parameters in a `HashMap` while they expand, so with two or more
// parameters the order of the generated binding code changes from build to build (the wasm bindings must be byte-for-byte
// reproducible). These build the same facts and check from the same Datalog text, binding the parameters in a fixed order.

/// `right(server, op)`: one tool a delegation allows.
fn right_fact(server: &str, op: &str) -> Result<Fact, error::Token> {
    let mut f = Fact::try_from("right({server}, {op})")?;
    f.set("server", server)?;
    f.set("op", op)?;
    Ok(f)
}

/// `operation(server, op)`: the tool a request is calling.
fn operation_fact(server: &str, op: &str) -> Result<Fact, error::Token> {
    let mut f = Fact::try_from("operation({server}, {op})")?;
    f.set("server", server)?;
    f.set("op", op)?;
    Ok(f)
}

/// `time(now)`: the moment a request is judged at.
fn time_fact(now: SystemTime) -> Result<Fact, error::Token> {
    let mut f = Fact::try_from("time({now})")?;
    f.set("now", now)?;
    Ok(f)
}

/// `check if operation(server, op)`: restricts a token to one tool.
fn operation_check(server: &str, op: &str) -> Result<Check, error::Token> {
    let mut c = Check::try_from("check if operation({server}, {op})")?;
    c.set("server", server)?;
    c.set("op", op)?;
    Ok(c)
}

/// `sha256:<hex>` of the token bytes: the revocation id used by the gateway's revocation set.
pub fn token_hash(token: &[u8]) -> String {
    let h = Sha256::digest(token);
    let mut s = String::from("sha256:");
    for b in h {
        s.push_str(&format!("{b:02x}"));
    }
    s
}

/// A root keypair from a 32-byte ed25519 seed (the same seed Go's `ed25519.NewKeyFromSeed` takes).
pub fn keypair_from_seed(seed: &[u8; 32]) -> Result<KeyPair, Error> {
    let private =
        PrivateKey::from_bytes(seed, Algorithm::Ed25519).map_err(|e| Error::Biscuit(e.into()))?;
    Ok(KeyPair::from(&private))
}

/// A root public key from its raw 32 bytes.
pub fn public_key_from_bytes(pubkey: &[u8]) -> Result<PublicKey, Error> {
    PublicKey::from_bytes(pubkey, Algorithm::Ed25519).map_err(|e| Error::Biscuit(e.into()))
}

fn secs(t: SystemTime) -> i64 {
    match t.duration_since(UNIX_EPOCH) {
        Ok(d) => d.as_secs() as i64,
        Err(e) => -(e.duration().as_secs() as i64),
    }
}

fn to_i64(v: u64, what: &str) -> Result<i64, Error> {
    i64::try_from(v).map_err(|_| Error::Invalid(format!("{what} does not fit a Datalog integer")))
}

/// Mint a token for `agent_did`, signed by `root`. The authority block is, in order:
///
/// ```text
/// agent("<did>"); right("<server>", "<op>"); ...           // one right per tool
/// check if time($t), $t <= <expiry>;
/// // money tokens only:
/// check if amount_cents($a), $a <= <per_tx>;
/// check if period_total_cents($p), $p <= <per_period>;
/// check if approval_valid(true);
/// check if recipient_verified(true);
/// ```
///
/// Expiry is truncated to whole seconds (Datalog dates are unix seconds).
pub fn issue(
    root: &KeyPair,
    agent_did: &str,
    caps: &TokenCaps,
    expiry: SystemTime,
) -> Result<Vec<u8>, Error> {
    if caps.tools.is_empty() {
        return Err(Error::Invalid(
            "a delegation needs at least one tool".into(),
        ));
    }
    if caps.money() && (caps.per_period_cents == 0 || caps.period_secs == 0) {
        return Err(Error::Invalid(
            "a money delegation needs a period cap and period length".into(),
        ));
    }
    let mut b = Biscuit::builder();
    b = b.fact(fact!("agent({agent_did})"))?;
    for tool in &caps.tools {
        let (server, op) = tool_right(tool)?;
        b = b.fact(right_fact(server, op)?)?;
    }
    b = b.check(check!("check if time($t), $t <= {expiry}"))?;
    if caps.money() {
        let per_tx = to_i64(caps.per_tx_cents, "per_tx_cents")?;
        let per_period = to_i64(caps.per_period_cents, "per_period_cents")?;
        b = b.check(check!("check if amount_cents($a), $a <= {per_tx}"))?;
        b = b.check(check!(
            "check if period_total_cents($p), $p <= {per_period}"
        ))?;
        b = b.check(check!("check if approval_valid(true)"))?;
        b = b.check(check!("check if recipient_verified(true)"))?;
    }
    Ok(b.build(root)?.to_vec()?)
}

/// Authorizer limits. biscuit-auth's default is a 1 ms budget, which is fragile under load; a
/// denied-by-timeout call would be safe but spurious, so we give the engine room.
fn limits() -> AuthorizerLimits {
    AuthorizerLimits {
        max_time: Duration::from_millis(250),
        ..AuthorizerLimits::default()
    }
}

/// Verify the token's signature chain against `root_pub`, nothing else.
pub fn verify_signature(root_pub: &PublicKey, token: &[u8]) -> Result<(), (FailedCheck, String)> {
    let tok =
        UnverifiedBiscuit::from(token).map_err(|e| (FailedCheck::TokenMalformed, e.to_string()))?;
    tok.verify(*root_pub)
        .map_err(|e| (FailedCheck::TokenSignature, e.to_string()))?;
    Ok(())
}

/// Verify the signature chain against `root_pub`, add the request facts and run the authorizer.
pub fn authorize(root_pub: &PublicKey, token: &[u8], req: &Request) -> Verdict {
    let tok = match UnverifiedBiscuit::from(token) {
        Ok(t) => t,
        Err(e) => return Verdict::deny(FailedCheck::TokenMalformed, e),
    };
    let tok = match tok.verify(*root_pub) {
        Ok(t) => t,
        Err(e) => return Verdict::deny(FailedCheck::TokenSignature, e),
    };
    let (server, op) = match tool_right(&req.tool) {
        Ok(p) => p,
        Err(e) => return Verdict::deny(FailedCheck::ToolName, e),
    };
    // The engine's time budget can run out on a starved machine (a slow phone, a busy CI runner)
    // without anything being wrong with the token. Like the Go gateway, try again before refusing.
    let mut result = run(&tok, server, op, req);
    for _ in 1..ATTEMPTS {
        if !matches!(
            &result,
            Err(error::Token::RunLimit(error::RunLimit::Timeout))
        ) {
            break;
        }
        result = run(&tok, server, op, req);
    }
    result.unwrap_or_else(|e| Verdict::deny(FailedCheck::NoMatchingRight, e))
}

/// Tries per authorization when the engine's time budget runs out.
const ATTEMPTS: usize = 3;

fn run(tok: &Biscuit, server: &str, op: &str, req: &Request) -> Result<Verdict, error::Token> {
    let now = req.now;
    let mut az = AuthorizerBuilder::new()
        .fact(time_fact(now)?)?
        .fact(operation_fact(server, op)?)?
        .set_limits(limits());
    if let Some(a) = req.amount_cents {
        az = az.fact(fact!("amount_cents({a})"))?;
    }
    if let Some(p) = req.period_total_cents {
        az = az.fact(fact!("period_total_cents({p})"))?;
    }
    if req.approval_valid {
        az = az.fact(fact!("approval_valid(true)"))?;
    }
    if req.recipient_verified {
        az = az.fact(fact!("recipient_verified(true)"))?;
    }
    let mut az = az
        .policy(policy!("allow if right($s, $o), operation($s, $o)"))?
        .policy(policy!("deny if true"))?
        .build(tok)?;
    match az.authorize() {
        Ok(_) => {
            let agents: Vec<(String,)> = az.query(rule!("agent_of($a) <- agent($a)"))?;
            Ok(Verdict {
                agent: agents.into_iter().next().map(|a| a.0).unwrap_or_default(),
                failed_check: None,
                error: None,
            })
        }
        Err(error::Token::FailedLogic(logic)) => {
            let checks = match &logic {
                Logic::Unauthorized { checks, .. } | Logic::NoMatchingPolicy { checks } => {
                    checks.as_slice()
                }
                _ => &[],
            };
            let text = checks
                .iter()
                .map(failed_check_text)
                .collect::<Vec<_>>()
                .join(", ");
            // Failed checks win over the policy outcome, as in Go; with none, the deny policy fired.
            Ok(Verdict::deny(FailedCheck::classify(&text), logic))
        }
        Err(e) => Err(e),
    }
}

fn failed_check_text(c: &BiscuitFailedCheck) -> String {
    match c {
        BiscuitFailedCheck::Block(b) => b.rule.clone(),
        BiscuitFailedCheck::Authorizer(a) => a.rule.clone(),
    }
}

/// Append `checks` to a token in a new block (offline attenuation: no root key needed, and the
/// result can only be narrower). The signature is not verified here; [`authorize`] does that.
pub fn attenuate_with_checks(token: &[u8], checks: Vec<Check>) -> Result<Vec<u8>, Error> {
    if checks.is_empty() {
        return Err(Error::Invalid(
            "attenuation needs at least one check".into(),
        ));
    }
    let mut block = BlockBuilder::new();
    for c in checks {
        block = block.check(c)?;
    }
    Ok(UnverifiedBiscuit::from(token)?.append(block)?.to_vec()?)
}

/// Common narrowing steps, each becoming one `check if` in the appended block.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Attenuation {
    /// Lower the per-payout cap.
    pub max_amount_cents: Option<i64>,
    /// Lower the rolling-period cap.
    pub max_period_total_cents: Option<i64>,
    /// Expire earlier.
    pub expires: Option<SystemTime>,
    /// Restrict to a single tool (`server.operation`).
    pub only_tool: Option<String>,
}

/// Attenuate with the common steps in [`Attenuation`].
pub fn attenuate(token: &[u8], a: &Attenuation) -> Result<Vec<u8>, Error> {
    let mut checks = Vec::new();
    if let Some(cap) = a.max_amount_cents {
        checks.push(check!("check if amount_cents($a), $a <= {cap}"));
    }
    if let Some(cap) = a.max_period_total_cents {
        checks.push(check!("check if period_total_cents($p), $p <= {cap}"));
    }
    if let Some(exp) = a.expires {
        checks.push(check!("check if time($t), $t <= {exp}"));
    }
    if let Some(tool) = &a.only_tool {
        let (server, op) = tool_right(tool)?;
        checks.push(operation_check(server, op)?);
    }
    attenuate_with_checks(token, checks)
}

/// Unix seconds of a `SystemTime`, for callers building [`Request`]s from timestamps.
pub fn unix_secs(t: SystemTime) -> i64 {
    secs(t)
}

/// A `SystemTime` from unix seconds.
pub fn from_unix_secs(s: i64) -> SystemTime {
    if s >= 0 {
        UNIX_EPOCH + Duration::from_secs(s as u64)
    } else {
        UNIX_EPOCH - Duration::from_secs(s.unsigned_abs())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;

    const CAPS: Caps = Caps {
        per_tx_cents: 25_000,
        per_period_cents: 500_000,
        period_secs: 604_800,
    };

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

    proptest! {
        /// Whatever sequence of payouts is attempted, spending only ever grows by payouts that
        /// `allows` accepted, so neither cap can be exceeded.
        #[test]
        fn caps_never_exceeded(
            per_tx in 0u64..1_000_000,
            per_period in 0u64..10_000_000,
            payouts in proptest::collection::vec(0u64..2_000_000, 0..200),
        ) {
            let caps = Caps { per_tx_cents: per_tx, per_period_cents: per_period, period_secs: 604_800 };
            let mut spent: u64 = 0;
            for p in payouts {
                if caps.allows(p, spent) {
                    prop_assert!(p <= caps.per_tx_cents);
                    spent += p;
                }
                prop_assert!(spent <= caps.per_period_cents);
            }
        }

        /// `allows` agrees with exact (wide) arithmetic, including near u64::MAX.
        #[test]
        fn allows_matches_wide_maths(amount in any::<u64>(), spent in any::<u64>(), per_tx in any::<u64>(), per_period in any::<u64>()) {
            let caps = Caps { per_tx_cents: per_tx, per_period_cents: per_period, period_secs: 1 };
            let want = amount <= per_tx && (spent as u128 + amount as u128) <= per_period as u128;
            prop_assert_eq!(caps.allows(amount, spent), want);
        }
    }
}
