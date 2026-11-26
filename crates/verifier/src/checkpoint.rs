//! Signed log heads (`lib/checkpoint.go`). The signature covers the note text.

use crate::{did, Error};
use serde::Deserialize;

/// A signed checkpoint as served by the log.
#[derive(Debug, Clone, Deserialize)]
pub struct Checkpoint {
    pub log_id: String,
    pub size: u64,
    pub root: String,
    pub ts: String,
    pub signer: String,
    pub sig: String,
    pub signed_note: String,
}

/// The exact text that is signed.
pub fn checkpoint_note(log_id: &str, size: u64, root: &str, ts: &str) -> String {
    format!("glassbox-log/{log_id}\n{size}\n{root}\n{ts}\n")
}

/// Check that the note matches the fields and that the signer signed the note.
pub fn verify_checkpoint(checkpoint_json: &str) -> Result<Checkpoint, Error> {
    let c: Checkpoint = serde_json::from_str(checkpoint_json)?;
    if c.signed_note != checkpoint_note(&c.log_id, c.size, &c.root, &c.ts) {
        return Err(Error::new("checkpoint note does not match its fields"));
    }
    did::verify_sig(&c.signer, &c.sig, c.signed_note.as_bytes())?;
    Ok(c)
}
