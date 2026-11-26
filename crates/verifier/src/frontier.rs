//! A compact Merkle range ("frontier"): one hash per set bit of the size, left to right. It is all
//! that is needed to append leaves and recompute the root, so a browser can verify a log of any
//! length in a stream, remember where it got to, and later verify only the new records.

use crate::{merkle, Error};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Frontier {
    pub size: u64,
    /// `sha256:<hex>`, one per set bit of `size`, highest bit first.
    pub hashes: Vec<String>,
}

impl Frontier {
    fn raw(&self) -> Result<Vec<[u8; 32]>, Error> {
        if self.hashes.len() != self.size.count_ones() as usize {
            return Err(Error::new("frontier does not match its size"));
        }
        self.hashes.iter().map(|h| merkle::parse_hash(h)).collect()
    }

    /// Append already-hashed leaves.
    pub fn extend(&self, leaves: &[[u8; 32]]) -> Result<Frontier, Error> {
        let mut stack = self.raw()?;
        let mut size = self.size;
        for leaf in leaves {
            let mut carry = *leaf;
            let mut n = size;
            while n & 1 == 1 {
                let left = stack.pop().ok_or_else(|| Error::new("corrupt frontier"))?;
                carry = merkle::hash_children(&left, &carry);
                n >>= 1;
            }
            stack.push(carry);
            size += 1;
        }
        Ok(Frontier {
            size,
            hashes: stack.iter().map(|h| merkle::hash_to_string(h)).collect(),
        })
    }

    /// The RFC 6962 tree hash of everything appended so far.
    pub fn root(&self) -> Result<[u8; 32], Error> {
        let stack = self.raw()?;
        let Some((last, rest)) = stack.split_last() else {
            return Ok(Sha256::digest([]).into());
        };
        Ok(rest
            .iter()
            .rev()
            .fold(*last, |acc, left| merkle::hash_children(left, &acc)))
    }
}
