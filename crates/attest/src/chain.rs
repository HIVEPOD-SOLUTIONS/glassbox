//! X.509 chain validation for a Nitro attestation document: the pinned root, the document's
//! cabundle (ordered [root, intermediate 1 .. N] as AWS documents it) and the leaf certificate.
//!
//! What is checked, per certificate: validity at the supplied time, no critical extension this code
//! does not understand, CA constraints (basicConstraints cA and pathLen, keyUsage keyCertSign) for
//! every issuer, keyUsage digitalSignature for the leaf, and the ECDSA P-384 / SHA-384 signature of
//! each certificate by its issuer. The root is trusted only by exact byte equality with a pinned
//! certificate. Issuer and subject names are not compared: the signature already binds the key.
//! Revocation is not checked (AWS documents that CRL checking must be disabled for Nitro).

use crate::error::{err, AttestError, Result};
use p384::ecdsa::signature::hazmat::PrehashVerifier;
use p384::ecdsa::{Signature, VerifyingKey};
use sha2::{Digest, Sha384};
use x509_cert::der::asn1::ObjectIdentifier;
use x509_cert::der::Decode;
use x509_cert::ext::pkix::{BasicConstraints, KeyUsage, KeyUsages};
use x509_cert::Certificate;

const OID_ECDSA_SHA384: ObjectIdentifier = ObjectIdentifier::new_unwrap("1.2.840.10045.4.3.3");
const OID_EC_PUBLIC_KEY: ObjectIdentifier = ObjectIdentifier::new_unwrap("1.2.840.10045.2.1");
const OID_P384: ObjectIdentifier = ObjectIdentifier::new_unwrap("1.3.132.0.34");
const OID_BASIC_CONSTRAINTS: ObjectIdentifier = ObjectIdentifier::new_unwrap("2.5.29.19");
const OID_KEY_USAGE: ObjectIdentifier = ObjectIdentifier::new_unwrap("2.5.29.15");
/// Extensions this verifier understands, so they may be critical: basicConstraints, keyUsage,
/// subjectKeyIdentifier, authorityKeyIdentifier, extendedKeyUsage.
const KNOWN_CRITICAL: &[&str] = &[
    "2.5.29.19",
    "2.5.29.15",
    "2.5.29.14",
    "2.5.29.35",
    "2.5.29.37",
];

pub struct Parsed {
    cert: Certificate,
    tbs: Vec<u8>,
    key: VerifyingKey,
}

/// Split a DER Certificate into the raw bytes of its TBSCertificate.
fn raw_tbs(der: &[u8]) -> Option<Vec<u8>> {
    fn header(b: &[u8]) -> Option<(usize, usize)> {
        // (header length, content length) of one DER TLV at the start of b.
        if b.len() < 2 {
            return None;
        }
        let l = b[1];
        if l < 0x80 {
            return Some((2, l as usize));
        }
        let n = (l & 0x7f) as usize;
        if n == 0 || n > 4 || b.len() < 2 + n {
            return None;
        }
        let mut len = 0usize;
        for x in &b[2..2 + n] {
            len = len << 8 | *x as usize;
        }
        Some((2 + n, len))
    }
    let (h, l) = header(der)?;
    let body = der.get(h..h.checked_add(l)?)?;
    let (th, tl) = header(body)?;
    body.get(..th.checked_add(tl)?).map(|s| s.to_vec())
}

pub fn parse_cert(der: &[u8], what: &str) -> Result<Parsed> {
    let cert = Certificate::from_der(der)
        .map_err(|e| AttestError::new("cert_parse", format!("{what}: {e}")))?;
    let tbs = raw_tbs(der)
        .ok_or_else(|| AttestError::new("cert_parse", format!("{what}: bad DER framing")))?;
    let spki = &cert.tbs_certificate.subject_public_key_info;
    let params_ok = spki.algorithm.oid == OID_EC_PUBLIC_KEY
        && spki
            .algorithm
            .parameters
            .as_ref()
            .and_then(|p| p.decode_as::<ObjectIdentifier>().ok())
            == Some(OID_P384);
    if !params_ok {
        return err(
            "chain_alg",
            format!("{what}: public key is not ECDSA P-384"),
        );
    }
    let key = VerifyingKey::from_sec1_bytes(spki.subject_public_key.raw_bytes())
        .map_err(|_| AttestError::new("chain_alg", format!("{what}: invalid P-384 public key")))?;
    if cert.signature_algorithm.oid != OID_ECDSA_SHA384 {
        return err(
            "chain_alg",
            format!("{what}: signature algorithm is not ecdsa-with-SHA384"),
        );
    }
    Ok(Parsed { cert, tbs, key })
}

impl Parsed {
    pub fn key(&self) -> &VerifyingKey {
        &self.key
    }
}

fn label(i: usize, n: usize) -> String {
    if i == 0 {
        "root certificate".into()
    } else if i == n - 1 {
        "leaf certificate".into()
    } else {
        format!("intermediate certificate {i}")
    }
}

/// Validate `[root] + bundle[1..] + [leaf]`. `roots` are the pinned root certificates (DER).
pub fn verify_chain(
    roots: &[Vec<u8>],
    cabundle: &[Vec<u8>],
    leaf: &[u8],
    now_secs: i64,
) -> Result<Parsed> {
    let mut ders: Vec<&[u8]> = cabundle.iter().map(|c| c.as_slice()).collect();
    ders.push(leaf);
    let n = ders.len();
    let mut certs = Vec::with_capacity(n);
    for (i, d) in ders.iter().enumerate() {
        certs.push(parse_cert(d, &label(i, n))?);
    }
    if !roots.iter().any(|r| r.as_slice() == ders[0]) {
        return err(
            "chain_root_mismatch",
            "the document's first CA certificate is not the pinned AWS Nitro root",
        );
    }
    for i in 0..n {
        let c = &certs[i];
        let what = label(i, n);
        let tbs = &c.cert.tbs_certificate;
        let nb = tbs.validity.not_before.to_unix_duration().as_secs() as i64;
        let na = tbs.validity.not_after.to_unix_duration().as_secs() as i64;
        if now_secs < nb {
            return err("chain_not_yet_valid", format!("{what} is not valid yet"));
        }
        if now_secs > na {
            return err("chain_expired", format!("{what} has expired"));
        }
        let mut bc: Option<BasicConstraints> = None;
        let mut ku: Option<KeyUsage> = None;
        for e in tbs.extensions.iter().flatten() {
            if e.critical && !KNOWN_CRITICAL.contains(&e.extn_id.to_string().as_str()) {
                return err(
                    "chain_critical_extension",
                    format!("{what} has an unknown critical extension {}", e.extn_id),
                );
            }
            if e.extn_id == OID_BASIC_CONSTRAINTS {
                bc = Some(
                    BasicConstraints::from_der(e.extn_value.as_bytes()).map_err(|e| {
                        AttestError::new("cert_parse", format!("{what}: basicConstraints: {e}"))
                    })?,
                );
            } else if e.extn_id == OID_KEY_USAGE {
                ku = Some(KeyUsage::from_der(e.extn_value.as_bytes()).map_err(|e| {
                    AttestError::new("cert_parse", format!("{what}: keyUsage: {e}"))
                })?);
            }
        }
        if i < n - 1 {
            // An issuer: root or intermediate.
            let Some(bc) = bc else {
                return err("chain_not_ca", format!("{what} has no basicConstraints"));
            };
            if !bc.ca {
                return err("chain_not_ca", format!("{what} is not a CA"));
            }
            if let Some(ku) = &ku {
                if !ku.0.contains(KeyUsages::KeyCertSign) {
                    return err(
                        "chain_key_usage",
                        format!("{what} may not sign certificates"),
                    );
                }
            }
            if let Some(max) = bc.path_len_constraint {
                // CA certificates below this one, excluding the leaf.
                let below = n - 2 - i;
                if below > max as usize {
                    return err(
                        "chain_path_len",
                        format!("{what} allows {max} CAs below it, the chain has {below}"),
                    );
                }
            }
        } else {
            if bc.map(|b| b.ca).unwrap_or(false) {
                return err(
                    "chain_not_ca",
                    "leaf certificate is a CA (it must be an end-entity certificate)",
                );
            }
            if let Some(ku) = &ku {
                if !ku.0.contains(KeyUsages::DigitalSignature) {
                    return err(
                        "chain_key_usage",
                        "leaf certificate may not make digital signatures",
                    );
                }
            }
        }
        if i > 0 {
            let issuer = &certs[i - 1];
            let sig = Signature::from_der(c.cert.signature.raw_bytes()).map_err(|_| {
                AttestError::new("chain_signature", format!("{what}: malformed signature"))
            })?;
            let digest = Sha384::digest(&c.tbs);
            issuer.key.verify_prehash(&digest, &sig).map_err(|_| {
                AttestError::new(
                    "chain_signature",
                    format!("{what} is not signed by the certificate above it"),
                )
            })?;
        }
    }
    Ok(certs.pop().unwrap())
}
