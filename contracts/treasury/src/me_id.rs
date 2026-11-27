//! The recipient's ME ID, checked on chain at payment time.
//!
//! The ME Hub's DID module (`metaearth.did`, proto/metaearth/did/query.proto and did.proto in
//! github.com/openmetaearth/me-hub, retrieved 2026-11-27) serves
//!
//! ```text
//! rpc Did(QueryDid) returns (QueryDidResponse)         // gRPC path /metaearth.did.Query/Did
//! message QueryDid         { string address = 1; }
//! message QueryDidResponse { DidInfo info = 1; }
//! message DidInfo { string did = 1; string address = 2; string pubkey = 3; DidStatus status = 4;
//!                   string regionId = 5; KycLevel kycLevel = 6; string sub_account = 7; }
//! enum DidStatus { DID_STATUS_INACTIVE = 0; DID_STATUS_ACTIVE = 1; }
//! enum KycLevel  { KYC_LEVEL_NONE = 0; ... KYC_LEVEL_FIVE = 5; }
//! ```
//!
//! A contract reaches it with `QueryRequest::Stargate { path, data }` (sent here as hand-written
//! JSON, see `stargate_request`). The Hub is said (by a
//! third-party project, not by the Hub's documentation) to whitelist that path for contracts.
//! The wire format below is checked against the published proto with the real protobuf library
//! (see `lib/chain_vectors_test.go`, which writes the bytes `tests` consume) but has NOT been
//! checked against the live Hub: nobody has called this query from a contract on the live chain.
//!
//! Everything here FAILS CLOSED. The encoder and the parser are hand-written (no dependency, no
//! allocation tricks), the parser never panics and never reads out of bounds, and any answer that
//! is not exactly an active DID for exactly this address at or above the required level is an
//! error that refuses the payment.

use cosmwasm_std::{Binary, ContractResult, Empty, QuerierWrapper, SystemResult};

use crate::ContractError;

/// The gRPC method path the Hub's wasm keeper has to whitelist for this to work.
pub const DID_QUERY_PATH: &str = "/metaearth.did.Query/Did";
pub const STATUS_ACTIVE: u64 = 1;
/// `KYC_LEVEL_FIVE`: the highest level the proto defines; `min_kyc` may not exceed it.
pub const MAX_KYC: u8 = 5;

/// What the contract needs from `DidInfo`. Absent proto3 fields read as their zero value.
#[derive(Debug, Default, PartialEq, Eq, Clone)]
pub struct DidInfo {
    pub did: String,
    pub address: String,
    pub status: u64,
    pub kyc_level: u64,
}

/// Why a response was refused. Never a partial success.
#[derive(Debug, PartialEq, Eq)]
pub enum DecodeError {
    Truncated,
    BadVarint,
    BadTag,
    UnsupportedWireType(u8),
    WrongWireType { field: u32 },
    BadUtf8 { field: u32 },
    EnumOutOfRange { field: u32 },
    NoInfo,
}

impl core::fmt::Display for DecodeError {
    fn fmt(&self, f: &mut core::fmt::Formatter<'_>) -> core::fmt::Result {
        match self {
            DecodeError::Truncated => write!(f, "truncated message"),
            DecodeError::BadVarint => write!(f, "malformed varint"),
            DecodeError::BadTag => write!(f, "malformed field tag"),
            DecodeError::UnsupportedWireType(w) => write!(f, "unsupported wire type {w}"),
            DecodeError::WrongWireType { field } => {
                write!(f, "field {field} has the wrong wire type")
            }
            DecodeError::BadUtf8 { field } => write!(f, "field {field} is not valid UTF-8"),
            DecodeError::EnumOutOfRange { field } => {
                write!(f, "enum field {field} is out of range")
            }
            DecodeError::NoInfo => write!(f, "the response carries no DidInfo"),
        }
    }
}

/// `QueryDid { address }` as protobuf: field 1, wire type 2 (length-delimited).
pub fn encode_query(address: &str) -> Vec<u8> {
    let mut out = Vec::with_capacity(address.len() + 6);
    push_varint(&mut out, (1 << 3) | 2);
    push_varint(&mut out, address.len() as u64);
    out.extend_from_slice(address.as_bytes());
    out
}

fn push_varint(out: &mut Vec<u8>, mut v: u64) {
    while v >= 0x80 {
        out.push((v as u8 & 0x7f) | 0x80);
        v >>= 7;
    }
    out.push(v as u8);
}

/// Reads one varint at `*pos`. At most ten bytes, and the tenth may only carry the top bit of a
/// 64-bit value, exactly as the protobuf specification says.
fn read_varint(buf: &[u8], pos: &mut usize) -> Result<u64, DecodeError> {
    let mut v = 0u64;
    for i in 0..10 {
        let b = *buf.get(*pos).ok_or(DecodeError::Truncated)?;
        *pos += 1;
        if i == 9 && b > 1 {
            return Err(DecodeError::BadVarint);
        }
        v |= u64::from(b & 0x7f) << (7 * i);
        if b & 0x80 == 0 {
            return Ok(v);
        }
    }
    Err(DecodeError::BadVarint)
}

/// One field's payload. Length-delimited payloads borrow from the input.
enum Value<'a> {
    Varint(u64),
    Bytes(&'a [u8]),
    Other, // fixed32 / fixed64: skipped
}

/// Reads the next (field number, value). Groups (wire types 3 and 4) are refused: the DID
/// messages contain none, so their presence means something is wrong.
fn next_field<'a>(buf: &'a [u8], pos: &mut usize) -> Result<(u32, Value<'a>), DecodeError> {
    let tag = read_varint(buf, pos)?;
    let field = u32::try_from(tag >> 3).map_err(|_| DecodeError::BadTag)?;
    if field == 0 {
        return Err(DecodeError::BadTag);
    }
    let wire = (tag & 7) as u8;
    let value = match wire {
        0 => Value::Varint(read_varint(buf, pos)?),
        1 | 5 => {
            let n = if wire == 1 { 8 } else { 4 };
            let end = pos.checked_add(n).ok_or(DecodeError::Truncated)?;
            if end > buf.len() {
                return Err(DecodeError::Truncated);
            }
            *pos = end;
            Value::Other
        }
        2 => {
            let len =
                usize::try_from(read_varint(buf, pos)?).map_err(|_| DecodeError::Truncated)?;
            let end = pos.checked_add(len).ok_or(DecodeError::Truncated)?;
            if end > buf.len() {
                return Err(DecodeError::Truncated);
            }
            let s = &buf[*pos..end];
            *pos = end;
            Value::Bytes(s)
        }
        w => return Err(DecodeError::UnsupportedWireType(w)),
    };
    Ok((field, value))
}

fn utf8(field: u32, b: &[u8]) -> Result<String, DecodeError> {
    String::from_utf8(b.to_vec()).map_err(|_| DecodeError::BadUtf8 { field })
}

/// An enum on the wire is an int32 varint. Negative values are ten-byte varints of a
/// sign-extended i64; neither is a level or status this contract could accept, so both are
/// refused outright rather than compared.
fn enum_value(field: u32, v: u64) -> Result<u64, DecodeError> {
    if v > i32::MAX as u64 {
        return Err(DecodeError::EnumOutOfRange { field });
    }
    Ok(v)
}

/// Merges one `DidInfo` occurrence into `info` (later occurrences of a scalar win, as in protobuf).
fn parse_info(buf: &[u8], info: &mut DidInfo) -> Result<(), DecodeError> {
    let mut pos = 0;
    while pos < buf.len() {
        let (field, value) = next_field(buf, &mut pos)?;
        match (field, value) {
            (1, Value::Bytes(b)) => info.did = utf8(1, b)?,
            (2, Value::Bytes(b)) => info.address = utf8(2, b)?,
            (4, Value::Varint(v)) => info.status = enum_value(4, v)?,
            (6, Value::Varint(v)) => info.kyc_level = enum_value(6, v)?,
            // known fields with the wrong wire type are malformed, not "unknown"
            (1 | 2 | 3 | 5 | 7, Value::Varint(_) | Value::Other)
            | (4 | 6, Value::Bytes(_) | Value::Other) => {
                return Err(DecodeError::WrongWireType { field })
            }
            // pubkey (3), regionId (5), sub_account (7) are not needed; their bytes are length-checked above
            (3 | 5 | 7, Value::Bytes(_)) => {}
            // unknown fields are skipped (a newer Hub may add some)
            _ => {}
        }
    }
    Ok(())
}

/// `QueryDidResponse { info = 1 }`. Empty input, or a message without field 1, is `NoInfo`.
pub fn decode_response(buf: &[u8]) -> Result<DidInfo, DecodeError> {
    let mut pos = 0;
    let mut info = DidInfo::default();
    let mut seen = false;
    while pos < buf.len() {
        let (field, value) = next_field(buf, &mut pos)?;
        match (field, value) {
            (1, Value::Bytes(b)) => {
                parse_info(b, &mut info)?;
                seen = true;
            }
            (1, _) => return Err(DecodeError::WrongWireType { field }),
            _ => {}
        }
    }
    if !seen {
        return Err(DecodeError::NoInfo);
    }
    Ok(info)
}

/// The JSON of `QueryRequest::Stargate { path, data }`, written out by hand. Going through
/// `QueryRequest` would need cosmwasm-std's `stargate` feature, which makes the contract declare
/// `requires_stargate` (so it could not even be uploaded to a chain without the capability, though
/// the default policy never asks) and serialises the whole query enum into the wasm.
pub fn stargate_request(data: &[u8]) -> Vec<u8> {
    // path and base64 contain nothing that needs JSON escaping
    format!(
        r#"{{"stargate":{{"path":"{}","data":"{}"}}}}"#,
        DID_QUERY_PATH,
        Binary::from(data).to_base64()
    )
    .into_bytes()
}

/// Checks `recipient` against the ME Hub's DID module. Returns the DID on success.
///
/// Refuses (all with a distinct error): the query failing for any reason including an
/// unsupported or non-whitelisted path, an empty or unparsable answer, no `DidInfo`, an `address`
/// other than `recipient`, a status other than ACTIVE, a KYC level below `min_kyc`.
pub fn check(
    querier: &QuerierWrapper<Empty>,
    recipient: &str,
    min_kyc: u8,
) -> Result<DidInfo, ContractError> {
    let raw = stargate_request(&encode_query(recipient));
    let bytes = match querier.raw_query(&raw) {
        SystemResult::Err(e) => return Err(ContractError::MeIdQueryFailed(e.to_string())),
        SystemResult::Ok(ContractResult::Err(e)) => return Err(ContractError::MeIdQueryFailed(e)),
        SystemResult::Ok(ContractResult::Ok(b)) => b,
    };
    verify(&bytes, recipient, min_kyc)
}

/// The decision, separated from the query so it can be tested on bytes alone.
pub fn verify(bytes: &[u8], recipient: &str, min_kyc: u8) -> Result<DidInfo, ContractError> {
    let info = decode_response(bytes).map_err(|e| match e {
        DecodeError::NoInfo => ContractError::MeIdNotFound,
        other => ContractError::MeIdMalformed(other.to_string()),
    })?;
    if info.address != recipient {
        return Err(ContractError::MeIdAddressMismatch {
            expected: recipient.to_string(),
            got: info.address,
        });
    }
    if info.status != STATUS_ACTIVE {
        return Err(ContractError::MeIdNotActive);
    }
    if info.kyc_level < u64::from(min_kyc) {
        return Err(ContractError::MeIdKycTooLow {
            level: info.kyc_level,
            required: min_kyc,
        });
    }
    Ok(info)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn field_bytes(num: u32, v: &[u8]) -> Vec<u8> {
        let mut o = Vec::new();
        push_varint(&mut o, u64::from(num) << 3 | 2);
        push_varint(&mut o, v.len() as u64);
        o.extend_from_slice(v);
        o
    }
    fn field_varint(num: u32, v: u64) -> Vec<u8> {
        let mut o = Vec::new();
        push_varint(&mut o, u64::from(num) << 3);
        push_varint(&mut o, v);
        o
    }
    fn response(info: &[u8]) -> Vec<u8> {
        field_bytes(1, info)
    }
    fn info(addr: &str, status: u64, kyc: u64) -> Vec<u8> {
        let mut i = field_bytes(1, b"did:me:abc");
        i.extend(field_bytes(2, addr.as_bytes()));
        i.extend(field_bytes(3, b"pubkey"));
        i.extend(field_varint(4, status));
        i.extend(field_bytes(5, b"region"));
        i.extend(field_varint(6, kyc));
        i.extend(field_bytes(7, b"sub"));
        i
    }

    #[test]
    fn query_encoding() {
        assert_eq!(encode_query("me1"), vec![0x0a, 3, b'm', b'e', b'1']);
        let long = "x".repeat(200); // a two-byte length varint
        let e = encode_query(&long);
        assert_eq!(&e[..3], &[0x0a, 0xc8, 0x01]);
        assert_eq!(e.len(), 3 + 200);
        assert_eq!(encode_query(""), vec![0x0a, 0]);
    }

    #[test]
    fn varints() {
        let mut p = 0;
        assert_eq!(read_varint(&[0x96, 0x01], &mut p), Ok(150));
        let mut p = 0;
        let max = [0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01];
        assert_eq!(read_varint(&max, &mut p), Ok(u64::MAX));
        let mut p = 0;
        let over = [0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x02];
        assert_eq!(read_varint(&over, &mut p), Err(DecodeError::BadVarint));
        let mut p = 0;
        assert_eq!(
            read_varint(&[0x80; 11], &mut p),
            Err(DecodeError::BadVarint)
        );
        let mut p = 0;
        assert_eq!(read_varint(&[0x80], &mut p), Err(DecodeError::Truncated));
        let mut p = 0;
        assert_eq!(read_varint(&[], &mut p), Err(DecodeError::Truncated));
    }

    #[test]
    fn decodes_a_full_answer_in_any_field_order() {
        let a = "me1recipient";
        let want = DidInfo {
            did: "did:me:abc".into(),
            address: a.into(),
            status: 1,
            kyc_level: 3,
        };
        assert_eq!(decode_response(&response(&info(a, 1, 3))), Ok(want.clone()));
        // reversed field order inside DidInfo
        let mut rev = field_varint(6, 3);
        rev.extend(field_varint(4, 1));
        rev.extend(field_bytes(2, a.as_bytes()));
        rev.extend(field_bytes(1, b"did:me:abc"));
        assert_eq!(decode_response(&response(&rev)), Ok(want));
    }

    #[test]
    fn proto3_defaults_are_zero_values() {
        let only_addr = field_bytes(2, b"me1x");
        let d = decode_response(&response(&only_addr)).unwrap();
        assert_eq!((d.status, d.kyc_level), (0, 0));
        // an empty DidInfo message is still "present"
        assert_eq!(decode_response(&response(&[])).unwrap(), DidInfo::default());
    }

    #[test]
    fn unknown_fields_are_skipped_everywhere() {
        let a = "me1recipient";
        let mut i = info(a, 1, 2);
        i.extend(field_varint(99, 12345));
        i.extend(field_bytes(100, b"future"));
        let mut tag = Vec::new();
        push_varint(&mut tag, 101 << 3 | 5);
        i.extend(tag);
        i.extend([1, 2, 3, 4]); // fixed32
        let mut tag = Vec::new();
        push_varint(&mut tag, 102 << 3 | 1);
        i.extend(tag);
        i.extend([0; 8]); // fixed64
        let mut r = field_varint(7, 9); // unknown at the response level
        r.extend(response(&i));
        r.extend(field_bytes(8, b"more"));
        let d = decode_response(&r).unwrap();
        assert_eq!((d.address.as_str(), d.status, d.kyc_level), (a, 1, 2));
    }

    #[test]
    fn repeated_info_merges_and_later_scalars_win() {
        let mut r = response(&info("me1x", 0, 1));
        r.extend(response(&field_varint(4, 1)));
        let d = decode_response(&r).unwrap();
        assert_eq!((d.address.as_str(), d.status, d.kyc_level), ("me1x", 1, 1));
    }

    #[test]
    fn refuses_malformed_input() {
        assert_eq!(decode_response(&[]), Err(DecodeError::NoInfo));
        assert_eq!(
            decode_response(&field_varint(2, 1)),
            Err(DecodeError::NoInfo)
        ); // only unknown fields
        let good = response(&info("me1recipient", 1, 3));
        // every strict prefix is either truncated or (at a message boundary) lacks the info
        for n in 0..good.len() {
            assert!(
                decode_response(&good[..n]).is_err(),
                "prefix {n} was accepted"
            );
        }
        // length longer than the data
        assert_eq!(
            decode_response(&[0x0a, 5, 1, 2]),
            Err(DecodeError::Truncated)
        );
        // a length that overflows usize arithmetic
        let mut huge = vec![0x0a];
        huge.extend([0xff; 9]);
        huge.push(0x01);
        assert!(decode_response(&huge).is_err());
        // field number zero, groups, reserved wire types
        assert_eq!(decode_response(&[0x00, 0x00]), Err(DecodeError::BadTag));
        assert_eq!(
            decode_response(&[0x0b]),
            Err(DecodeError::UnsupportedWireType(3))
        );
        assert_eq!(
            decode_response(&[0x0c]),
            Err(DecodeError::UnsupportedWireType(4))
        );
        assert_eq!(
            decode_response(&[0x0f]),
            Err(DecodeError::UnsupportedWireType(7))
        );
        // info as a varint, status as a string, address that is not UTF-8
        assert_eq!(
            decode_response(&field_varint(1, 1)),
            Err(DecodeError::WrongWireType { field: 1 })
        );
        assert_eq!(
            decode_response(&response(&field_bytes(4, b"1"))),
            Err(DecodeError::WrongWireType { field: 4 })
        );
        assert_eq!(
            decode_response(&response(&field_varint(2, 1))),
            Err(DecodeError::WrongWireType { field: 2 })
        );
        assert_eq!(
            decode_response(&response(&field_bytes(2, &[0xff, 0xfe]))),
            Err(DecodeError::BadUtf8 { field: 2 })
        );
        // enum beyond int32 (and a negative int32 as a ten-byte varint)
        assert_eq!(
            decode_response(&response(&field_varint(6, 1 << 40))),
            Err(DecodeError::EnumOutOfRange { field: 6 })
        );
        assert_eq!(
            decode_response(&response(&field_varint(4, u64::MAX))),
            Err(DecodeError::EnumOutOfRange { field: 4 })
        );
        // a tag whose field number overflows u32
        let mut t = Vec::new();
        push_varint(&mut t, (1u64 << 40) | 2);
        assert_eq!(decode_response(&t), Err(DecodeError::BadTag));
    }

    #[test]
    fn never_panics_on_arbitrary_bytes() {
        // a deterministic pseudo-random sweep: the parser must return, not panic or loop
        let mut x = 0x2545_f491_4f6c_dd1du64;
        for _ in 0..20_000 {
            x ^= x << 13;
            x ^= x >> 7;
            x ^= x << 17;
            let len = (x % 40) as usize;
            let mut buf = Vec::with_capacity(len);
            let mut y = x;
            for _ in 0..len {
                y = y
                    .wrapping_mul(6364136223846793005)
                    .wrapping_add(1442695040888963407);
                buf.push((y >> 33) as u8);
            }
            let _ = decode_response(&buf);
        }
    }

    #[test]
    fn verification_decisions() {
        let a = "me1recipient";
        assert!(verify(&response(&info(a, 1, 1)), a, 1).is_ok());
        assert!(verify(&response(&info(a, 1, 5)), a, 5).is_ok()); // exactly at the minimum
        assert!(verify(&response(&info(a, 1, 0)), a, 0).is_ok()); // min 0: active is enough
        assert_eq!(
            verify(&response(&info(a, 1, 1)), a, 2),
            Err(ContractError::MeIdKycTooLow {
                level: 1,
                required: 2
            })
        );
        assert_eq!(
            verify(&response(&info(a, 0, 5)), a, 1),
            Err(ContractError::MeIdNotActive)
        );
        assert_eq!(
            verify(&response(&info(a, 2, 5)), a, 1),
            Err(ContractError::MeIdNotActive)
        );
        assert!(matches!(
            verify(&response(&info("me1other", 1, 5)), a, 1),
            Err(ContractError::MeIdAddressMismatch { .. })
        ));
        assert!(matches!(
            verify(&response(&info("", 1, 5)), a, 1),
            Err(ContractError::MeIdAddressMismatch { .. })
        ));
        assert_eq!(verify(&[], a, 1), Err(ContractError::MeIdNotFound));
        assert!(matches!(
            verify(&[0x0a], a, 1),
            Err(ContractError::MeIdMalformed(_))
        ));
    }
}

#[cfg(test)]
mod request_tests {
    use super::*;

    #[test]
    fn the_hand_written_request_is_what_cosmwasm_std_would_serialise() {
        // cosmwasm-std's `stargate` feature is on in test builds (cw-multi-test needs it), so the
        // real QueryRequest can be used here as the reference for the hand-written JSON.
        for addr in [
            "",
            "me1abc",
            "cosmwasm1recipientxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
            &"x".repeat(100),
        ] {
            let data = encode_query(addr);
            let reference: cosmwasm_std::QueryRequest<Empty> =
                cosmwasm_std::QueryRequest::Stargate {
                    path: DID_QUERY_PATH.to_string(),
                    data: data.clone().into(),
                };
            assert_eq!(
                stargate_request(&data),
                cosmwasm_std::to_json_vec(&reference).unwrap(),
                "{addr}"
            );
        }
    }
}
