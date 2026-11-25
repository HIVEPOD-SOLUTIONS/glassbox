//! Browser-side verifier for Glassbox.
//!
//! Checks, without trusting the server:
//! - each record's ed25519 signature over JCS(envelope without sig)
//! - RFC 6962 inclusion proofs against a checkpoint
//! - consistency between checkpoints
//! - that the checkpoint matches what is anchored on ME Network
//!
//! Build for the web app with `make wasm`.

/// RFC 6962 leaf prefix: leaf_hash = SHA-256(0x00 || JCS(envelope)).
pub const LEAF_PREFIX: u8 = 0x00;
/// RFC 6962 interior node prefix: node_hash = SHA-256(0x01 || left || right).
pub const NODE_PREFIX: u8 = 0x01;

// TODO: leaf_hash(), verify_inclusion(), verify_consistency(), verify_record_sig(),
// plus #[wasm_bindgen] exports.
