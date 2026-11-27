//! Verifier for AWS Nitro Enclaves attestation documents and Glassbox `aws-nitro` inference receipts.
//!
//! Trust chain: the pinned AWS Nitro root certificate (G1, SHA-256 fingerprint published by AWS)
//! signs the cabundle, which signs the leaf, which signs the COSE_Sign1 attestation document; the
//! document carries the enclave's ed25519 public key and the hash of the output it attests; the
//! enclave key signs the inference. [`verify::verify`] checks all of it plus the PCRs and freshness
//! a model manifest's `attestation_policy` demands.
//!
//! Every function is pure (time is an argument). Build the WASM bundle with `make wasm`; the
//! `wasm-bindgen` exports live in the `wasm` module. The Go twin is `lib/attest`; the
//! cross-language vectors are `lib/testdata/attest-vectors.json`.

pub mod cbor;
pub mod chain;
pub mod document;
pub mod error;
pub mod verify;

#[cfg(any(feature = "wasm", target_arch = "wasm32"))]
mod wasm;

pub use error::AttestError;
pub use verify::{verify, verify_json, Request, Summary};
