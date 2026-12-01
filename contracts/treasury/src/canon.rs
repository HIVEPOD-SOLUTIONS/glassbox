//! Canonical bytes, amount and time handling for the payout approval. Everything here is integer
//! and string arithmetic: CosmWasm forbids floating point.

use sha2::{Digest, Sha256};

/// The approval fields the rules service signs (everything except `sig`).
pub struct ApprovalFields<'a> {
    pub case_id: &'a str,
    pub amount_usd: &'a str,
    pub recipient_commitment: &'a str,
    pub decision_leaf: &'a str,
    pub expires: &'a str,
    /// The chain this approval is for (the contract reads it from the block, never from the message).
    pub chain_id: &'a str,
    /// The treasury contract this approval is for (the contract's own address, never from the message).
    pub treasury: &'a str,
}

/// True when RFC 8785 would emit the string unescaped: no control characters, quote or backslash.
/// (Rust strings are valid UTF-8, so no lone surrogates can occur.)
pub fn json_safe(s: &str) -> bool {
    s.chars().all(|c| c >= '\u{20}' && c != '"' && c != '\\')
}

/// Validates the canonical form of a JSON number holding US dollars with at most two decimals:
/// digits with an optional single '.', no leading zeros except "0", no exponent, no trailing zero
/// after the point. This is what Go's JCS prints for such a value (180 and 180.5, not 180.0).
pub fn valid_amount_lexeme(s: &str) -> bool {
    let (int, frac) = match s.split_once('.') {
        Some((i, f)) => (i, Some(f)),
        None => (s, None),
    };
    if int.is_empty() || !int.bytes().all(|b| b.is_ascii_digit()) {
        return false;
    }
    if int.len() > 1 && int.starts_with('0') {
        return false;
    }
    match frac {
        None => true,
        Some(f) => {
            (1..=2).contains(&f.len()) && f.bytes().all(|b| b.is_ascii_digit()) && !f.ends_with('0')
        }
    }
}

/// Dollars lexeme to integer cents, by decimal-string arithmetic. None if invalid or overflowing.
pub fn lexeme_to_cents(s: &str) -> Option<u64> {
    if !valid_amount_lexeme(s) {
        return None;
    }
    let (int, frac) = s.split_once('.').unwrap_or((s, ""));
    let whole: u64 = int.parse().ok()?;
    let mut f = frac.to_string();
    while f.len() < 2 {
        f.push('0');
    }
    let frac: u64 = f.parse().ok()?;
    whole.checked_mul(100)?.checked_add(frac)
}

/// The exact bytes the rules service signs: JCS of the approval without `sig`, with the amount
/// spliced in as its raw lexeme. Returns None when a field would need JSON escaping or the amount
/// lexeme is not canonical.
pub fn signing_bytes(a: &ApprovalFields) -> Option<Vec<u8>> {
    if !valid_amount_lexeme(a.amount_usd) {
        return None;
    }
    let strs = [
        a.case_id,
        a.decision_leaf,
        a.expires,
        a.recipient_commitment,
        a.chain_id,
        a.treasury,
    ];
    // a domain that is empty would sign the same bytes on every chain and treasury
    if a.chain_id.is_empty() || a.treasury.is_empty() {
        return None;
    }
    if !strs.iter().all(|s| json_safe(s)) {
        return None;
    }
    Some(
        format!(
            "{{\"amount_usd\":{},\"case_id\":\"{}\",\"chain_id\":\"{}\",\"decision_leaf\":\"{}\",\"expires\":\"{}\",\"recipient_commitment\":\"{}\",\"treasury\":\"{}\"}}",
            a.amount_usd, a.case_id, a.chain_id, a.decision_leaf, a.expires, a.recipient_commitment, a.treasury
        )
        .into_bytes(),
    )
}

/// `sha256:` + hex(sha256(salt || recipient || case_id)), lowercase.
pub fn recipient_commitment(salt: &[u8], recipient: &str, case_id: &str) -> String {
    let mut h = Sha256::new();
    h.update(salt);
    h.update(recipient.as_bytes());
    h.update(case_id.as_bytes());
    let mut out = String::from("sha256:");
    for b in h.finalize() {
        out.push_str(&format!("{b:02x}"));
    }
    out
}

fn days_from_civil(y: i64, m: i64, d: i64) -> i64 {
    let y = if m <= 2 { y - 1 } else { y };
    let era = if y >= 0 { y } else { y - 399 } / 400;
    let yoe = y - era * 400;
    let mp = (m + 9) % 12;
    let doy = (153 * mp + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe - 719_468
}

fn is_leap(y: i64) -> bool {
    (y % 4 == 0 && y % 100 != 0) || y % 400 == 0
}

fn num(b: &[u8]) -> Option<i64> {
    if b.is_empty() || !b.iter().all(u8::is_ascii_digit) {
        return None;
    }
    Some(b.iter().fold(0i64, |a, d| a * 10 + i64::from(d - b'0')))
}

/// Parses RFC 3339 (`2026-12-01T12:00:00Z`, optional fractional seconds of up to 9 digits, `Z` or
/// a `+hh:mm`/`-hh:mm` offset) into (unix seconds, nanoseconds). Leap seconds are rejected.
pub fn parse_rfc3339(s: &str) -> Option<(i64, u32)> {
    let b = s.as_bytes();
    if b.len() < 20
        || b[4] != b'-'
        || b[7] != b'-'
        || b[10] != b'T'
        || b[13] != b':'
        || b[16] != b':'
    {
        return None;
    }
    let (y, mo, d) = (num(&b[0..4])?, num(&b[5..7])?, num(&b[8..10])?);
    let (h, mi, sec) = (num(&b[11..13])?, num(&b[14..16])?, num(&b[17..19])?);
    let mdays = match mo {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 => {
            if is_leap(y) {
                29
            } else {
                28
            }
        }
        _ => return None,
    };
    if d < 1 || d > mdays || h > 23 || mi > 59 || sec > 59 {
        return None;
    }
    let mut i = 19;
    let mut nanos: u32 = 0;
    if b[i] == b'.' {
        let start = i + 1;
        let mut j = start;
        while j < b.len() && b[j].is_ascii_digit() {
            j += 1;
        }
        let n = j - start;
        if n == 0 || n > 9 {
            return None;
        }
        let mut v = num(&b[start..j])?;
        for _ in n..9 {
            v *= 10;
        }
        nanos = u32::try_from(v).ok()?;
        i = j;
    }
    let off = match b.get(i..)? {
        b"Z" | b"z" => 0,
        t if t.len() == 6 && (t[0] == b'+' || t[0] == b'-') && t[3] == b':' => {
            let (oh, om) = (num(&t[1..3])?, num(&t[4..6])?);
            if oh > 23 || om > 59 {
                return None;
            }
            let v = oh * 3600 + om * 60;
            if t[0] == b'+' {
                v
            } else {
                -v
            }
        }
        _ => return None,
    };
    let secs = days_from_civil(y, mo, d) * 86_400 + h * 3600 + mi * 60 + sec - off;
    Some((secs, nanos))
}

#[cfg(test)]
mod tests {
    use super::*;
    use base64::Engine;
    use cosmwasm_std::testing::MockApi;
    use cosmwasm_std::Api;

    #[test]
    fn lexeme_rules() {
        for ok in ["0", "1", "180", "180.5", "180.55", "0.5", "0.05", "100"] {
            assert!(valid_amount_lexeme(ok), "{ok}");
        }
        for bad in [
            "", ".5", "5.", "180.0", "180.50", "180.555", "01", "00", "1e3", "1E3", "-1", "+1",
            "1,5", " 1", "1.2.3", "0x10", "0.00",
        ] {
            assert!(!valid_amount_lexeme(bad), "{bad}");
        }
    }

    #[test]
    fn cents_by_string_arithmetic() {
        assert_eq!(lexeme_to_cents("180"), Some(18_000));
        assert_eq!(lexeme_to_cents("180.5"), Some(18_050));
        assert_eq!(lexeme_to_cents("180.55"), Some(18_055));
        assert_eq!(lexeme_to_cents("0.05"), Some(5));
        assert_eq!(lexeme_to_cents("0"), Some(0));
        assert_eq!(lexeme_to_cents("180.0"), None);
        assert_eq!(lexeme_to_cents("999999999999999999999"), None);
        assert_eq!(lexeme_to_cents("184467440737095516.15"), Some(u64::MAX));
        assert_eq!(lexeme_to_cents("184467440737095516.16"), None);
    }

    #[test]
    fn rfc3339() {
        assert_eq!(parse_rfc3339("1970-01-01T00:00:00Z"), Some((0, 0)));
        assert_eq!(
            parse_rfc3339("2000-03-01T00:00:00Z"),
            Some((951_868_800, 0))
        );
        assert_eq!(
            parse_rfc3339("2026-12-01T12:00:00Z"),
            Some((1_796_126_400, 0))
        );
        assert_eq!(
            parse_rfc3339("2026-12-01T12:00:00.5Z"),
            Some((1_796_126_400, 500_000_000))
        );
        assert_eq!(
            parse_rfc3339("2026-12-01T12:00:00.123456789Z"),
            Some((1_796_126_400, 123_456_789))
        );
        assert_eq!(
            parse_rfc3339("2026-12-01T13:00:00+01:00"),
            Some((1_796_126_400, 0))
        );
        assert_eq!(
            parse_rfc3339("2026-12-01T11:00:00-01:00"),
            Some((1_796_126_400, 0))
        );
        assert_eq!(
            parse_rfc3339("2024-02-29T00:00:00Z"),
            Some((1_709_164_800, 0))
        );
        for bad in [
            "2026-12-01",
            "2026-12-01 12:00:00Z",
            "2026-12-01T12:00:00",
            "2026-13-01T12:00:00Z",
            "2026-02-29T12:00:00Z",
            "2026-12-01T24:00:00Z",
            "2026-12-01T12:00:60Z",
            "2026-12-01T12:00:00.Z",
            "2026-12-01T12:00:00.1234567890Z",
            "2026-12-01T12:00:00+0100",
            "2026-12-01T12:00:00Zjunk",
        ] {
            assert_eq!(parse_rfc3339(bad), None, "{bad}");
        }
    }

    #[test]
    fn json_safety() {
        assert!(json_safe("case_42 é<>&"));
        assert!(!json_safe("a\"b"));
        assert!(!json_safe("a\\b"));
        assert!(!json_safe("a\nb"));
    }

    #[test]
    fn rejects_unsafe_fields() {
        let mut f = ApprovalFields {
            case_id: "c",
            amount_usd: "1",
            recipient_commitment: "r",
            decision_leaf: "d",
            expires: "e",
            chain_id: "chain-1",
            treasury: "treasury1",
        };
        assert!(signing_bytes(&f).is_some());
        // an empty domain would sign the same bytes on every chain and treasury
        let mut e = ApprovalFields { chain_id: "", ..f };
        assert!(signing_bytes(&e).is_none());
        e.chain_id = "chain-1";
        e.treasury = "";
        assert!(signing_bytes(&e).is_none());
        f.case_id = "c\"x";
        assert!(signing_bytes(&f).is_none());
        f.case_id = "c";
        f.amount_usd = "1.0";
        assert!(signing_bytes(&f).is_none());
    }

    /// Drift guard: the bytes built here must be exactly what Go's JCS signed.
    fn vector() -> (serde_json::Value, [u8; 32]) {
        let v: serde_json::Value =
            serde_json::from_str(include_str!("../../../lib/testdata/vectors.json")).unwrap();
        let did = v["keys"]["rules"].as_str().unwrap();
        assert_eq!(
            did,
            "did:key:z6Mkfn4ubzzkj99puMbqxxwjkY7WnYzqa6qhtjHq9meXmudn"
        );
        let mb = bs58::decode(did.strip_prefix("did:key:z").unwrap())
            .into_vec()
            .unwrap();
        assert_eq!(&mb[..2], &[0xed, 0x01]);
        (v, mb[2..].try_into().unwrap())
    }

    fn go_bytes(a: &serde_json::Value, amount_override: Option<&str>) -> Vec<u8> {
        // serde_json prints the JSON number 180 as "180", the same lexeme Go emitted.
        let amount = a["amount_usd"].to_string();
        signing_bytes(&ApprovalFields {
            case_id: a["case_id"].as_str().unwrap(),
            amount_usd: amount_override.unwrap_or(&amount),
            recipient_commitment: a["recipient_commitment"].as_str().unwrap(),
            decision_leaf: a["decision_leaf"].as_str().unwrap(),
            expires: a["expires"].as_str().unwrap(),
            chain_id: a["chain_id"].as_str().unwrap(),
            treasury: a["treasury"].as_str().unwrap(),
        })
        .unwrap()
    }

    fn go_sig(a: &serde_json::Value) -> Vec<u8> {
        base64::engine::general_purpose::STANDARD
            .decode(a["sig"].as_str().unwrap().strip_prefix("ed25519:").unwrap())
            .unwrap()
    }

    #[test]
    fn canonical_form_matches_go_jcs() {
        let (v, pk) = vector();
        let a = &v["approvals"][0]["approval"];
        let api = MockApi::default();
        let msg = go_bytes(a, None);
        assert_eq!(
            String::from_utf8(msg.clone()).unwrap(),
            "{\"amount_usd\":180,\"case_id\":\"case_42\",\"chain_id\":\"vector-chain-1\",\"decision_leaf\":\"sha256:0101010101010101010101010101010101010101010101010101010101010101\",\"expires\":\"2026-12-01T12:00:00Z\",\"recipient_commitment\":\"sha256:abababababababababababababababababababababababababababababababab\",\"treasury\":\"vector-treasury\"}"
        );
        assert!(api.ed25519_verify(&msg, &go_sig(a), &pk).unwrap());
    }

    #[test]
    fn tampered_amount_fails_against_go_signature() {
        let (v, pk) = vector();
        let a = &v["approvals"][0]["approval"];
        let api = MockApi::default();
        for amt in ["181", "180.5", "18000", "1800"] {
            let msg = go_bytes(a, Some(amt));
            assert!(!api.ed25519_verify(&msg, &go_sig(a), &pk).unwrap(), "{amt}");
        }
    }
}
