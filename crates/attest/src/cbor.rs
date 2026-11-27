//! A small strict CBOR (RFC 8949) reader, enough for COSE_Sign1 and Nitro attestation documents.
//!
//! Definite lengths only, no floats, bounded nesting, the whole input must be consumed. It is kept
//! deliberately tiny so it can be read in one sitting and compiled to WASM without a dependency.

const MAX_DEPTH: usize = 16;

#[derive(Debug, Clone, PartialEq)]
pub enum Value {
    Uint(u64),
    /// A negative integer -1 - n, holding n.
    Nint(u64),
    Bytes(Vec<u8>),
    Text(String),
    Array(Vec<Value>),
    Map(Vec<(Value, Value)>),
    Tag(u64, Box<Value>),
    Bool(bool),
    Null,
}

struct Reader<'a> {
    b: &'a [u8],
    pos: usize,
}

impl<'a> Reader<'a> {
    fn take(&mut self, n: usize) -> Result<&'a [u8], &'static str> {
        let end = self.pos.checked_add(n).ok_or("length overflow")?;
        if end > self.b.len() {
            return Err("truncated");
        }
        let s = &self.b[self.pos..end];
        self.pos = end;
        Ok(s)
    }

    fn head(&mut self) -> Result<(u8, u64), &'static str> {
        let ib = self.take(1)?[0];
        let (major, ai) = (ib >> 5, ib & 31);
        let arg = match ai {
            0..=23 => u64::from(ai),
            24 => u64::from(self.take(1)?[0]),
            25 => u64::from(u16::from_be_bytes(self.take(2)?.try_into().unwrap())),
            26 => u64::from(u32::from_be_bytes(self.take(4)?.try_into().unwrap())),
            27 => u64::from_be_bytes(self.take(8)?.try_into().unwrap()),
            31 => return Err("indefinite length is not accepted"),
            _ => return Err("reserved additional information"),
        };
        Ok((major, arg))
    }

    fn value(&mut self, depth: usize) -> Result<Value, &'static str> {
        if depth > MAX_DEPTH {
            return Err("nested too deeply");
        }
        let (major, arg) = self.head()?;
        match major {
            0 => Ok(Value::Uint(arg)),
            1 => Ok(Value::Nint(arg)),
            2 => Ok(Value::Bytes(self.take(to_len(arg)?)?.to_vec())),
            3 => {
                let s = self.take(to_len(arg)?)?;
                String::from_utf8(s.to_vec())
                    .map(Value::Text)
                    .map_err(|_| "text is not UTF-8")
            }
            4 => {
                let n = self.count(arg, 1)?;
                let mut v = Vec::with_capacity(n);
                for _ in 0..n {
                    v.push(self.value(depth + 1)?);
                }
                Ok(Value::Array(v))
            }
            5 => {
                let n = self.count(arg, 2)?;
                let mut v: Vec<(Value, Value)> = Vec::with_capacity(n);
                for _ in 0..n {
                    let k = self.value(depth + 1)?;
                    if v.iter().any(|(k2, _)| *k2 == k) {
                        return Err("duplicate map key");
                    }
                    let val = self.value(depth + 1)?;
                    v.push((k, val));
                }
                Ok(Value::Map(v))
            }
            6 => Ok(Value::Tag(arg, Box::new(self.value(depth + 1)?))),
            7 => match arg {
                20 => Ok(Value::Bool(false)),
                21 => Ok(Value::Bool(true)),
                22 => Ok(Value::Null),
                _ => Err("unsupported simple value or float"),
            },
            _ => unreachable!(),
        }
    }

    /// An item count, refused when the input cannot possibly hold that many items.
    fn count(&self, arg: u64, min_bytes_each: usize) -> Result<usize, &'static str> {
        let n = to_len(arg)?;
        if n.checked_mul(min_bytes_each).ok_or("length overflow")? > self.b.len() - self.pos {
            return Err("truncated");
        }
        Ok(n)
    }
}

fn to_len(arg: u64) -> Result<usize, &'static str> {
    usize::try_from(arg).map_err(|_| "length overflow")
}

/// Decode exactly one item; any trailing byte is an error.
pub fn decode(input: &[u8]) -> Result<Value, &'static str> {
    let mut r = Reader { b: input, pos: 0 };
    let v = r.value(0)?;
    if r.pos != input.len() {
        return Err("trailing bytes");
    }
    Ok(v)
}

/// Encode a definite-length byte string header and body (used to rebuild the COSE Sig_structure).
pub fn push_bstr(out: &mut Vec<u8>, data: &[u8]) {
    push_head(out, 2, data.len() as u64);
    out.extend_from_slice(data);
}

pub fn push_head(out: &mut Vec<u8>, major: u8, n: u64) {
    let m = major << 5;
    if n < 24 {
        out.push(m | n as u8);
    } else if n <= 0xff {
        out.extend_from_slice(&[m | 24, n as u8]);
    } else if n <= 0xffff {
        out.push(m | 25);
        out.extend_from_slice(&(n as u16).to_be_bytes());
    } else if n <= 0xffff_ffff {
        out.push(m | 26);
        out.extend_from_slice(&(n as u32).to_be_bytes());
    } else {
        out.push(m | 27);
        out.extend_from_slice(&n.to_be_bytes());
    }
}

impl Value {
    pub fn as_map(&self) -> Option<&[(Value, Value)]> {
        match self {
            Value::Map(m) => Some(m),
            _ => None,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn decodes_the_shapes_attestation_documents_use() {
        // {"a": [1, -1, h'01', "x", null]}
        let b = [
            0xa1, 0x61, b'a', 0x85, 0x01, 0x20, 0x41, 0x01, 0x61, b'x', 0xf6,
        ];
        let v = decode(&b).unwrap();
        let m = v.as_map().unwrap();
        assert_eq!(m[0].0, Value::Text("a".into()));
        assert_eq!(
            m[0].1,
            Value::Array(vec![
                Value::Uint(1),
                Value::Nint(0),
                Value::Bytes(vec![1]),
                Value::Text("x".into()),
                Value::Null
            ])
        );
    }

    #[test]
    fn refuses_what_it_does_not_understand() {
        assert!(decode(&[0x44, 1, 2]).is_err(), "truncated byte string");
        assert!(decode(&[0x01, 0x02]).is_err(), "trailing bytes");
        assert!(decode(&[0x9f, 0xff]).is_err(), "indefinite array");
        assert!(decode(&[0xf9, 0x3c, 0x00]).is_err(), "float");
        assert!(
            decode(&[0xa2, 0x01, 0x01, 0x01, 0x02]).is_err(),
            "duplicate map key"
        );
        assert!(
            decode(&[0x9b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff]).is_err(),
            "huge count"
        );
        assert!(decode(&[0x81; 40]).is_err(), "nesting too deep");
    }

    #[test]
    fn heads_round_trip() {
        for n in [
            0u64,
            23,
            24,
            255,
            256,
            65535,
            65536,
            u32::MAX as u64,
            u32::MAX as u64 + 1,
        ] {
            let mut out = Vec::new();
            push_head(&mut out, 0, n);
            assert_eq!(decode(&out).unwrap(), Value::Uint(n));
        }
    }
}
