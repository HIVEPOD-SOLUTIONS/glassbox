//! RFC 9162 inclusion and consistency proof verification, matching `lib/merkle.go`.

use crate::{Error, NODE_PREFIX};
use sha2::{Digest, Sha256};

/// SHA-256(0x01 || l || r).
pub fn hash_children(l: &[u8], r: &[u8]) -> [u8; 32] {
    let mut h = Sha256::new();
    h.update([NODE_PREFIX]);
    h.update(l);
    h.update(r);
    h.finalize().into()
}

/// RFC 6962 Merkle tree hash over leaf hashes that are already hashed (an empty tree hashes "").
pub fn root_from_leaves(leaves: &[[u8; 32]]) -> [u8; 32] {
    match leaves.len() {
        0 => Sha256::digest([]).into(),
        1 => leaves[0],
        n => {
            // Left subtree is the largest power of two strictly below n.
            let k = 1usize << (usize::BITS - 1 - (n - 1).leading_zeros());
            hash_children(
                &root_from_leaves(&leaves[..k]),
                &root_from_leaves(&leaves[k..]),
            )
        }
    }
}

/// Turn `sha256:<hex>` (lower-case hex, 64 chars) into raw bytes.
pub fn parse_hash(s: &str) -> Result<[u8; 32], Error> {
    let bad = || Error::new(format!("bad hash {s:?}"));
    let hex = s.strip_prefix("sha256:").ok_or_else(bad)?;
    if hex.len() != 64
        || !hex
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    {
        return Err(bad());
    }
    let mut out = [0u8; 32];
    for (i, o) in out.iter_mut().enumerate() {
        *o = u8::from_str_radix(&hex[2 * i..2 * i + 2], 16).map_err(|_| bad())?;
    }
    Ok(out)
}

/// `sha256:<hex>`.
pub fn hash_to_string(b: &[u8]) -> String {
    let mut s = String::with_capacity(7 + b.len() * 2);
    s.push_str("sha256:");
    for x in b {
        s.push_str(&format!("{x:02x}"));
    }
    s
}

/// Check an inclusion proof over raw hashes.
pub fn verify_inclusion_bytes(
    leaf: &[u8],
    index: u64,
    size: u64,
    proof: &[Vec<u8>],
    root: &[u8],
) -> bool {
    if index >= size {
        return false;
    }
    let (mut fnn, mut sn) = (index, size - 1);
    let mut r = leaf.to_vec();
    for p in proof {
        if sn == 0 {
            return false;
        }
        if fnn & 1 == 1 || fnn == sn {
            r = hash_children(p, &r).to_vec();
            if fnn & 1 == 0 {
                while fnn & 1 == 0 && fnn != 0 {
                    fnn >>= 1;
                    sn >>= 1;
                }
            }
        } else {
            r = hash_children(&r, p).to_vec();
        }
        fnn >>= 1;
        sn >>= 1;
    }
    sn == 0 && r == root
}

/// Check an inclusion proof given as `sha256:<hex>` strings. Malformed hashes fail the check.
pub fn verify_inclusion<S: AsRef<str>>(
    leaf: &str,
    index: u64,
    size: u64,
    proof: &[S],
    root: &str,
) -> bool {
    let (Ok(leaf), Ok(root)) = (parse_hash(leaf), parse_hash(root)) else {
        return false;
    };
    let Some(proof) = parse_all(proof) else {
        return false;
    };
    verify_inclusion_bytes(&leaf, index, size, &proof, &root)
}

/// Check a consistency proof over raw hashes.
pub fn verify_consistency_bytes(
    first: u64,
    second: u64,
    root1: &[u8],
    root2: &[u8],
    proof: &[Vec<u8>],
) -> bool {
    if first == 0 || first > second {
        return false;
    }
    if first == second {
        return proof.is_empty() && root1 == root2;
    }
    let mut proof = proof.to_vec();
    if first & (first - 1) == 0 {
        proof.insert(0, root1.to_vec());
    }
    if proof.is_empty() {
        return false;
    }
    let (mut fnn, mut sn) = (first - 1, second - 1);
    while fnn & 1 == 1 {
        fnn >>= 1;
        sn >>= 1;
    }
    let (mut fr, mut sr) = (proof[0].clone(), proof[0].clone());
    for c in &proof[1..] {
        if sn == 0 {
            return false;
        }
        if fnn & 1 == 1 || fnn == sn {
            fr = hash_children(c, &fr).to_vec();
            sr = hash_children(c, &sr).to_vec();
            if fnn & 1 == 0 {
                while fnn & 1 == 0 && fnn != 0 {
                    fnn >>= 1;
                    sn >>= 1;
                }
            }
        } else {
            sr = hash_children(&sr, c).to_vec();
        }
        fnn >>= 1;
        sn >>= 1;
    }
    fr == root1 && sr == root2 && sn == 0
}

/// Check a consistency proof given as `sha256:<hex>` strings. Malformed hashes fail the check.
pub fn verify_consistency<S: AsRef<str>>(
    first: u64,
    second: u64,
    root1: &str,
    root2: &str,
    proof: &[S],
) -> bool {
    let (Ok(r1), Ok(r2)) = (parse_hash(root1), parse_hash(root2)) else {
        return false;
    };
    let Some(proof) = parse_all(proof) else {
        return false;
    };
    verify_consistency_bytes(first, second, &r1, &r2, &proof)
}

fn parse_all<S: AsRef<str>>(proof: &[S]) -> Option<Vec<Vec<u8>>> {
    proof
        .iter()
        .map(|p| parse_hash(p.as_ref()).ok().map(|h| h.to_vec()))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn leaf(i: u8) -> [u8; 32] {
        Sha256::digest([0, i]).into()
    }

    #[test]
    fn two_leaf_tree() {
        let (a, b) = (leaf(0), leaf(1));
        let root = hash_children(&a, &b);
        assert!(verify_inclusion_bytes(&a, 0, 2, &[b.to_vec()], &root));
        assert!(verify_inclusion_bytes(&b, 1, 2, &[a.to_vec()], &root));
        assert!(!verify_inclusion_bytes(&a, 1, 2, &[b.to_vec()], &root));
        assert!(!verify_inclusion_bytes(&a, 2, 2, &[b.to_vec()], &root));
    }

    #[test]
    fn hash_round_trip() {
        let h = leaf(7);
        assert_eq!(parse_hash(&hash_to_string(&h)).unwrap(), h);
        assert!(parse_hash("sha256:ABCD").is_err());
    }
}
