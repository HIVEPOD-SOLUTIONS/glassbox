//! RFC 8785 JSON canonicalisation, matching `lib/jcs.go`.
//!
//! Numbers are read as IEEE doubles (exactly as the Go code does through `json.Number.Float64`)
//! and printed like ECMAScript `Number::toString`. Object keys sort by UTF-16 code units.

use crate::Error;
use serde_json::Value;

/// Canonicalise a JSON document given as text.
pub fn canonicalize_str(json: &str) -> Result<String, Error> {
    let v: Value = serde_json::from_str(json)?;
    canonicalize(&v)
}

/// Canonicalise an already-parsed value.
pub fn canonicalize(v: &Value) -> Result<String, Error> {
    let mut out = String::new();
    write_value(&mut out, v)?;
    Ok(out)
}

fn write_value(out: &mut String, v: &Value) -> Result<(), Error> {
    match v {
        Value::Null => out.push_str("null"),
        Value::Bool(b) => out.push_str(if *b { "true" } else { "false" }),
        Value::String(s) => write_string(out, s),
        Value::Number(n) => {
            let f = n
                .as_f64()
                .ok_or_else(|| Error::new("jcs: unrepresentable number"))?;
            out.push_str(&es_number(f)?);
        }
        Value::Array(a) => {
            out.push('[');
            for (i, e) in a.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_value(out, e)?;
            }
            out.push(']');
        }
        Value::Object(m) => {
            let mut keys: Vec<&String> = m.keys().collect();
            keys.sort_by(|a, b| a.encode_utf16().cmp(b.encode_utf16()));
            out.push('{');
            for (i, k) in keys.into_iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_string(out, k);
                out.push(':');
                write_value(out, &m[k])?;
            }
            out.push('}');
        }
    }
    Ok(())
}

fn write_string(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{8}' => out.push_str("\\b"),
            '\t' => out.push_str("\\t"),
            '\n' => out.push_str("\\n"),
            '\u{c}' => out.push_str("\\f"),
            '\r' => out.push_str("\\r"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
}

/// Format like ECMAScript `Number::toString` (the form RFC 8785 requires).
pub fn es_number(f: f64) -> Result<String, Error> {
    if !f.is_finite() {
        return Err(Error::new("jcs: non-finite number"));
    }
    if f == 0.0 {
        return Ok("0".into());
    }
    let neg = f < 0.0;
    // Rust's `{:e}` prints the shortest round-trip digits: d.ddde-x.
    let e = format!("{:e}", f.abs());
    let (mant, exp_str) = e
        .split_once('e')
        .ok_or_else(|| Error::new("jcs: bad float format"))?;
    let exp: i32 = exp_str
        .parse()
        .map_err(|_| Error::new("jcs: bad float exponent"))?;
    let digits: String = mant.chars().filter(|c| *c != '.').collect();
    let k = digits.len() as i32;
    let n = exp + 1;
    let mut out = String::new();
    if neg {
        out.push('-');
    }
    if k <= n && n <= 21 {
        out.push_str(&digits);
        out.push_str(&"0".repeat((n - k) as usize));
    } else if 0 < n && n <= 21 {
        out.push_str(&digits[..n as usize]);
        out.push('.');
        out.push_str(&digits[n as usize..]);
    } else if -6 < n && n <= 0 {
        out.push_str("0.");
        out.push_str(&"0".repeat((-n) as usize));
        out.push_str(&digits);
    } else {
        let ex = n - 1;
        let sign = if ex < 0 { '-' } else { '+' };
        out.push_str(&digits[..1]);
        if k > 1 {
            out.push('.');
            out.push_str(&digits[1..]);
        }
        out.push('e');
        out.push(sign);
        out.push_str(&ex.abs().to_string());
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn numbers() {
        for (inp, want) in [
            ("1e21", "1e+21"),
            ("1e-7", "1e-7"),
            ("0.000001", "0.000001"),
            ("-0", "0"),
            ("4.5", "4.5"),
            ("100", "100"),
            ("1e20", "100000000000000000000"),
            ("123456789012345680000", "123456789012345680000"),
            ("-1.5e-9", "-1.5e-9"),
            ("1.7976931348623157e308", "1.7976931348623157e+308"),
        ] {
            assert_eq!(canonicalize_str(inp).unwrap(), want, "{inp}");
        }
    }

    #[test]
    fn rfc8785_example() {
        let got = canonicalize_str(
            r#"{"b":1,"a":[true,null,"x<y"],"n":4.5,"big":1e21,"small":0.000001,"e":1e-7}"#,
        )
        .unwrap();
        assert_eq!(
            got,
            r#"{"a":[true,null,"x<y"],"b":1,"big":1e+21,"e":1e-7,"n":4.5,"small":0.000001}"#
        );
    }

    #[test]
    fn utf16_key_order() {
        // U+1F600 is the surrogate pair D83D DE00, which sorts before U+FF5E.
        let got = canonicalize_str("{\"\u{ff5e}\":1,\"\u{1f600}\":2,\"a\":3}").unwrap();
        assert_eq!(got, "{\"a\":3,\"\u{1f600}\":2,\"\u{ff5e}\":1}");
    }

    #[test]
    fn escapes() {
        let got = canonicalize_str("\"a\\u0001\\u001f\\n\\\"\\\\\\/\u{7f}\"").unwrap();
        assert_eq!(got, "\"a\\u0001\\u001f\\n\\\"\\\\/\u{7f}\"");
    }
}
