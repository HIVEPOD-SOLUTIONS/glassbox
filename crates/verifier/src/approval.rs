//! Payout approvals signed by the rules service (`lib/approval.go`).

use crate::{did, jcs, Error};
use serde_json::Value;
use time::{format_description::well_known::Rfc3339, OffsetDateTime};

/// Check the approval signature by `rules_did`, the expiry against `now` (RFC 3339) and, when
/// `case_id` is non-empty, that the approval is for that case. An approval is valid up to and
/// including its `expires` instant, as in Go (`now.After(exp)` fails).
pub fn verify_approval(
    approval_json: &str,
    rules_did: &str,
    case_id: &str,
    now: &str,
) -> Result<(), Error> {
    let Value::Object(mut m) = serde_json::from_str::<Value>(approval_json)? else {
        return Err(Error::new("approval must be a JSON object"));
    };
    let sig = match m.remove("sig") {
        Some(Value::String(s)) => s,
        _ => String::new(),
    };
    let msg = jcs::canonicalize(&Value::Object(m.clone()))?;
    did::verify_sig(rules_did, &sig, msg.as_bytes())
        .map_err(|e| Error::new(format!("approval signature: {e}")))?;
    let str_field = |k: &str| m.get(k).and_then(Value::as_str).unwrap_or("").to_string();
    if !case_id.is_empty() && str_field("case_id") != case_id {
        return Err(Error::new("approval is for a different case"));
    }
    let now =
        OffsetDateTime::parse(now, &Rfc3339).map_err(|e| Error::new(format!("bad now: {e}")))?;
    match OffsetDateTime::parse(&str_field("expires"), &Rfc3339) {
        Ok(exp) if now <= exp => Ok(()),
        _ => Err(Error::new("approval expired")),
    }
}
