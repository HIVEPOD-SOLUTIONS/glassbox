//! Browser-side verifier for Glassbox.
//!
//! Mirrors the Go shared library (`lib/`) and the TypeScript in `web/src/lib/verify.ts`, and checks,
//! without trusting the server:
//! - each record's ed25519 signature over JCS(envelope without sig) ([`verify_record_sig`])
//! - leaf hashes `SHA-256(0x00 || JCS(envelope))` ([`leaf_hash`])
//! - RFC 9162 inclusion and consistency proofs ([`verify_inclusion`], [`verify_consistency`])
//! - checkpoint signatures ([`verify_checkpoint`]) and payout approvals ([`verify_approval`])
//! - the whole log against a signed checkpoint ([`verify_log`], [`root_from_leaves`]), or in a
//!   resumable stream ([`verify_chunk`], [`Frontier`])
//!
//! Every function here is pure. Build the WASM bundle for the web app with `make wasm`; the
//! `wasm-bindgen` exports live in the `wasm` module (JSON strings in, JSON or bool out).

mod approval;
mod checkpoint;
mod did;
mod error;
mod frontier;
pub mod jcs;
mod log;
mod merkle;
mod record;

#[cfg(any(feature = "wasm", target_arch = "wasm32"))]
mod wasm;

pub use approval::verify_approval;
pub use checkpoint::{checkpoint_note, verify_checkpoint, Checkpoint};
pub use did::{pub_from_did, verify_sig};
pub use error::Error;
pub use frontier::Frontier;
pub use log::{verify_chunk, verify_log};
pub use merkle::{
    hash_children, hash_to_string, parse_hash, root_from_leaves, verify_consistency,
    verify_consistency_bytes, verify_inclusion, verify_inclusion_bytes,
};
pub use record::{leaf_hash, verify_record_sig};

/// RFC 6962 leaf prefix: leaf_hash = SHA-256(0x00 || JCS(envelope)).
pub const LEAF_PREFIX: u8 = 0x00;
/// RFC 6962 interior node prefix: node_hash = SHA-256(0x01 || left || right).
pub const NODE_PREFIX: u8 = 0x01;
