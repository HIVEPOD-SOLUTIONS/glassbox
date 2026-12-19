//! Static checks of the built contract wasm files against the rules of cosmwasm-vm 1.4.x, the VM
//! inside wasmvm 1.4.1 (ME Hub: wasmd v0.43.0).
//!
//! The rules below were read from the cosmwasm-vm 1.4.1 / 1.4.5 sources (`src/compatibility.rs`,
//! `src/parsed_wasm.rs`, `src/wasm_backend/gatekeeper.rs`, `src/wasm_backend/engine.rs`) and from
//! wasmer-compiler-singlepass 4.1.2 (`config.rs`: `features.multi_value(false)`):
//!
//! * exports: `allocate`, `deallocate`, `instantiate` are required, exactly one
//!   `interface_version_8` marker, plus a single exported memory; `requires_*` markers must be
//!   capabilities the chain offers (wasmd 0.43 default: iterator, staking, stargate).
//! * imports: only the functions listed in `SUPPORTED_IMPORTS`, all from module `env`, at most 100.
//! * memory: exactly one, initial <= 512 pages, no maximum. Table: at most one, with a maximum
//!   <= 2500.
//! * gatekeeper middleware: rejects every float operator (incl. conversions and the
//!   saturating truncations), bulk memory, reference types, SIMD, threads, exception handling.
//!   Sign-extension operators are allowed (cosmwasm-vm >= 1.1).
//! * singlepass compiler: multi-value is off, so functions or blocks with more than one result
//!   fail to compile.
//!
//! The `.wasm` files are produced by `contracts/build.sh` into `contracts/artifacts/`. If they are
//! absent these tests print a SKIP line and pass; CI runs build.sh first and sets
//! `GLASSBOX_REQUIRE_WASM=1` so that absence is a failure.

use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;

use wasmparser::{
    BlockType, CompositeInnerType, ExternalKind, FuncType, Operator, Parser, Payload, TypeRef,
};

const CONTRACTS: &[&str] = &[
    "glassbox_anchor",
    "glassbox_delegations",
    "glassbox_treasury",
    "glassbox_multisig",
    "glassbox_stablecoin",
];

/// `SUPPORTED_IMPORTS` of cosmwasm-vm 1.4.1 (identical in 1.4.5). The `db_scan`, `db_next*`
/// entries exist when the vm is built with the `iterator` feature, which wasmvm enables.
const SUPPORTED_IMPORTS: &[&str] = &[
    "env.abort",
    "env.db_read",
    "env.db_write",
    "env.db_remove",
    "env.addr_validate",
    "env.addr_canonicalize",
    "env.addr_humanize",
    "env.secp256k1_verify",
    "env.secp256k1_recover_pubkey",
    "env.ed25519_verify",
    "env.ed25519_batch_verify",
    "env.debug",
    "env.query_chain",
    "env.db_scan",
    "env.db_next",
    "env.db_next_key",
    "env.db_next_value",
];

const REQUIRED_EXPORTS: &[&str] = &["allocate", "deallocate", "instantiate"];
const SUPPORTED_INTERFACE_VERSIONS: &[&str] = &["interface_version_8"];
/// Capabilities of a default wasmd 0.43 chain (`iterator`, `staking`, `stargate`, plus the
/// `cosmwasm_1_1` .. `cosmwasm_1_4` feature flags that wasmd 0.43 / cosmwasm 1.4 offer).
const AVAILABLE_CAPABILITIES: &[&str] = &[
    "iterator",
    "staking",
    "stargate",
    "cosmwasm_1_1",
    "cosmwasm_1_2",
    "cosmwasm_1_3",
    "cosmwasm_1_4",
];
const MEMORY_LIMIT_PAGES: u64 = 512;
const TABLE_SIZE_LIMIT: u64 = 2500;
const MAX_IMPORTS: usize = 100;
const MAX_SIZE_BYTES: usize = 800 * 1024;

fn artifacts_dir() -> PathBuf {
    if let Some(d) = std::env::var_os("GLASSBOX_ARTIFACTS") {
        return PathBuf::from(d);
    }
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../artifacts")
}

/// Everything learned about one module.
#[derive(Default, Debug)]
struct Report {
    exports: BTreeMap<String, ExternalKind>,
    imports: Vec<String>,
    non_function_imports: Vec<String>,
    memories: Vec<(u64, Option<u64>)>,
    tables: Vec<(u64, Option<u64>)>,
    /// Operators the gatekeeper would reject, with a reason.
    forbidden_ops: BTreeMap<String, &'static str>,
    /// Function types or block types with more than one result.
    multi_value: Vec<String>,
    sign_ext_ops: BTreeSet<String>,
    code_ops: usize,
}

fn op_name(op: &Operator) -> String {
    let d = format!("{op:?}");
    d.split([' ', '{', '(']).next().unwrap().to_string()
}

fn classify(name: &str) -> Option<&'static str> {
    // sign-extension (I32Extend8S ...) is allowed; I64ExtendI32S/U are plain MVP.
    if name.contains("F32") || name.contains("F64") {
        // F32Add, I32TruncF32S, F64ConvertI32S, I64ReinterpretF64, F32DemoteF64 ... but not
        // the V128 ones, which are caught below first.
        if !name.starts_with("V128") && !name.contains("x") {
            return Some("float");
        }
    }
    if name.contains("TruncSat") {
        return Some("float (saturating truncation)");
    }
    if name.starts_with("V128")
        || name.contains("x16")
        || name.contains("x8")
        || name.contains("x4")
        || name.contains("x2")
        || name.contains("Relaxed")
    {
        return Some("simd");
    }
    match name {
        "MemoryInit" | "DataDrop" | "MemoryCopy" | "MemoryFill" | "TableInit" | "ElemDrop"
        | "TableCopy" | "TableFill" => Some("bulk memory"),
        "RefNull" | "RefIsNull" | "RefFunc" | "TypedSelect" | "TableGet" | "TableSet"
        | "TableGrow" | "TableSize" => Some("reference types"),
        "ReturnCall" | "ReturnCallIndirect" => Some("tail call"),
        "Try" | "Catch" | "Throw" | "Rethrow" | "Delegate" | "CatchAll" => {
            Some("exception handling")
        }
        n if n.contains("Atomic") => Some("threads/atomics"),
        _ => None,
    }
}

fn analyze(bytes: &[u8]) -> Report {
    let mut r = Report::default();
    let mut types: Vec<FuncType> = Vec::new();
    for payload in Parser::new(0).parse_all(bytes) {
        match payload.expect("wasm must parse") {
            Payload::TypeSection(s) => {
                for g in s {
                    for st in g.expect("type").into_types() {
                        match st.composite_type.inner {
                            CompositeInnerType::Func(f) => {
                                if f.results().len() > 1 {
                                    r.multi_value.push(format!("func type {f:?}"));
                                }
                                types.push(f);
                            }
                            other => panic!("unexpected non-function type {other:?}"),
                        }
                    }
                }
            }
            Payload::ImportSection(s) => {
                for i in s {
                    let i = i.expect("import");
                    let full = format!("{}.{}", i.module, i.name);
                    if !matches!(i.ty, TypeRef::Func(_)) {
                        r.non_function_imports.push(full.clone());
                    }
                    r.imports.push(full);
                }
            }
            Payload::ExportSection(s) => {
                for e in s {
                    let e = e.expect("export");
                    r.exports.insert(e.name.to_string(), e.kind);
                }
            }
            Payload::MemorySection(s) => {
                for m in s {
                    let m = m.expect("memory");
                    r.memories.push((m.initial, m.maximum));
                }
            }
            Payload::TableSection(s) => {
                for t in s {
                    let t = t.expect("table");
                    r.tables.push((t.ty.initial, t.ty.maximum));
                }
            }
            Payload::CodeSectionEntry(body) => {
                let mut reader = body.get_operators_reader().expect("operators");
                while !reader.eof() {
                    let op = reader.read().expect("operator");
                    r.code_ops += 1;
                    let name = op_name(&op);
                    if let Some(why) = classify(&name) {
                        r.forbidden_ops.insert(name.clone(), why);
                    }
                    if matches!(
                        name.as_str(),
                        "I32Extend8S"
                            | "I32Extend16S"
                            | "I64Extend8S"
                            | "I64Extend16S"
                            | "I64Extend32S"
                    ) {
                        r.sign_ext_ops.insert(name.clone());
                    }
                    if let Operator::Block { blockty }
                    | Operator::Loop { blockty }
                    | Operator::If { blockty } = &op
                    {
                        match blockty {
                            BlockType::FuncType(i) => {
                                let t = &types[*i as usize];
                                if t.results().len() > 1 || !t.params().is_empty() {
                                    r.multi_value.push(format!("block type {t:?}"));
                                }
                            }
                            BlockType::Empty | BlockType::Type(_) => {}
                        }
                    }
                }
            }
            _ => {}
        }
    }
    r
}

/// Returns the (name, bytes) of every artifact, or None after printing a SKIP line.
fn load() -> Option<Vec<(String, Vec<u8>)>> {
    let dir = artifacts_dir();
    let mut out = Vec::new();
    for c in CONTRACTS {
        let p = dir.join(format!("{c}.wasm"));
        match std::fs::read(&p) {
            Ok(b) => out.push((c.to_string(), b)),
            Err(_) => {
                if std::env::var_os("GLASSBOX_REQUIRE_WASM").is_some() {
                    panic!("{} is missing; run contracts/build.sh first", p.display());
                }
                eprintln!(
                    "SKIP: {} not found. Run contracts/build.sh to produce contracts/artifacts/*.wasm, then re-run `cargo test -p glassbox-wasm-check`.",
                    p.display()
                );
                return None;
            }
        }
    }
    Some(out)
}

#[test]
fn entry_points_and_markers() {
    let Some(files) = load() else { return };
    for (name, bytes) in files {
        let r = analyze(&bytes);
        for req in REQUIRED_EXPORTS {
            assert_eq!(
                r.exports.get(*req),
                Some(&ExternalKind::Func),
                "{name}: missing exported function {req}"
            );
        }
        for entry in ["execute", "query"] {
            assert_eq!(
                r.exports.get(entry),
                Some(&ExternalKind::Func),
                "{name}: missing exported function {entry}"
            );
        }
        let versions: Vec<_> = r
            .exports
            .keys()
            .filter(|k| k.starts_with("interface_version_"))
            .collect();
        assert_eq!(
            versions.len(),
            1,
            "{name}: exactly one marker, got {versions:?}"
        );
        assert!(
            SUPPORTED_INTERFACE_VERSIONS.contains(&versions[0].as_str()),
            "{name}: unsupported marker {}",
            versions[0]
        );
        assert_eq!(
            r.exports.get("memory"),
            Some(&ExternalKind::Memory),
            "{name}: memory export"
        );
        for k in r.exports.keys().filter(|k| k.starts_with("requires_")) {
            let cap = k.trim_start_matches("requires_");
            assert!(
                AVAILABLE_CAPABILITIES.contains(&cap),
                "{name}: requires capability {cap}, which the target chain is not known to offer"
            );
        }
        // anchor, delegations, treasury and the stablecoin have a migrate entry point (the CosmWasm admin set at
        // instantiate can upgrade them); the multisig has none (its code is fixed). None has
        // sudo, reply or IBC. None declares `stargate` as a required capability: the treasury's ME ID query is
        // a stargate query sent as hand-written JSON, so the contract uploads to a chain without
        // the stargate capability and simply fails closed if it is ever asked to check an ME ID there.
        let migrates = name != "glassbox_multisig";
        assert_eq!(
            r.exports.contains_key("migrate"),
            migrates,
            "{name}: migrate entry point"
        );
        assert!(
            !r.exports.contains_key("requires_stargate"),
            "{name}: declares the stargate capability"
        );
        for k in r.exports.keys() {
            assert!(
                matches!(
                    k.as_str(),
                    "allocate"
                        | "deallocate"
                        | "instantiate"
                        | "execute"
                        | "query"
                        | "migrate"
                        | "memory"
                        | "__data_end"
                        | "__heap_base"
                ) || k.starts_with("interface_version_")
                    || k.starts_with("requires_"),
                "{name}: unexpected export {k}"
            );
        }
    }
}

#[test]
fn only_vm_provided_imports() {
    let Some(files) = load() else { return };
    for (name, bytes) in files {
        let r = analyze(&bytes);
        assert!(r.imports.len() <= MAX_IMPORTS, "{name}: too many imports");
        assert!(
            r.non_function_imports.is_empty(),
            "{name}: non-function imports {:?}",
            r.non_function_imports
        );
        for i in &r.imports {
            assert!(
                SUPPORTED_IMPORTS.contains(&i.as_str()),
                "{name}: import {i} is not provided by cosmwasm-vm 1.4 (supported: {SUPPORTED_IMPORTS:?})"
            );
        }
        // sanity: a contract that stores data and checks addresses must use these.
        for must in ["env.db_read", "env.db_write", "env.addr_validate"] {
            assert!(
                r.imports.iter().any(|i| i == must),
                "{name}: expected import {must}"
            );
        }
    }
}

#[test]
fn memory_and_table_limits() {
    let Some(files) = load() else { return };
    for (name, bytes) in files {
        let r = analyze(&bytes);
        assert_eq!(r.memories.len(), 1, "{name}: exactly one memory");
        let (initial, max) = r.memories[0];
        assert!(
            initial <= MEMORY_LIMIT_PAGES,
            "{name}: memory minimum {initial} pages"
        );
        assert_eq!(max, None, "{name}: memory maximum must be unset");
        assert!(r.tables.len() <= 1, "{name}: more than one table");
        for (_, max) in &r.tables {
            assert!(
                matches!(max, Some(m) if *m <= TABLE_SIZE_LIMIT),
                "{name}: table needs a maximum <= {TABLE_SIZE_LIMIT}, got {max:?}"
            );
        }
    }
}

#[test]
fn no_disallowed_features_or_opcodes() {
    let Some(files) = load() else { return };
    for (name, bytes) in files {
        let r = analyze(&bytes);
        assert!(
            r.code_ops > 1000,
            "{name}: suspiciously little code ({})",
            r.code_ops
        );
        assert!(
            r.forbidden_ops.is_empty(),
            "{name}: operators rejected by the cosmwasm-vm gatekeeper: {:?}",
            r.forbidden_ops
        );
        assert!(
            r.multi_value.is_empty(),
            "{name}: multi-value is off in wasmer singlepass: {:?}",
            r.multi_value
        );
        if std::env::var_os("GLASSBOX_WASM_REPORT").is_some() {
            eprintln!(
                "{name}: {} bytes, {} operators, sign-ext ops used: {:?}, imports {:?}",
                bytes.len(),
                r.code_ops,
                r.sign_ext_ops,
                r.imports
            );
        }
    }
}

/// The VM accepts sign-extension; this documents that the files do or do not rely on it.
#[test]
fn wasm_binary_is_valid_for_mvp_plus_sign_ext() {
    let Some(files) = load() else { return };
    // Validate with exactly the features cosmwasm-vm 1.4 leaves on in `ParsedWasm::parse`
    // (the wasmparser defaults) minus the ones its gatekeeper and singlepass compiler then
    // reject: bulk memory, reference types, multi-value, SIMD, threads, floats' saturating ops.
    use wasmparser::{Validator, WasmFeatures};
    for (name, bytes) in files {
        let mut features = WasmFeatures::empty();
        features |= WasmFeatures::MUTABLE_GLOBAL | WasmFeatures::SIGN_EXTENSION;
        features |= WasmFeatures::FLOATS; // float *types* validate; float operators are rejected above
        let mut v = Validator::new_with_features(features);
        v.validate_all(&bytes).unwrap_or_else(|e| {
            panic!("{name}: not valid MVP + sign-ext + mutable-global wasm: {e}")
        });
    }
}

#[test]
fn size_limit() {
    let Some(files) = load() else { return };
    for (name, bytes) in files {
        assert!(
            bytes.len() < MAX_SIZE_BYTES,
            "{name}: {} bytes is not under {MAX_SIZE_BYTES}",
            bytes.len()
        );
    }
}

/// artifacts/checksums.txt must match the files, so the sums in the repo are the sums of what was
/// checked.
#[test]
fn checksums_file_matches() {
    let Some(files) = load() else { return };
    use sha2::{Digest, Sha256};
    use std::fmt::Write as _;
    let sums = std::fs::read_to_string(artifacts_dir().join("checksums.txt"))
        .expect("artifacts/checksums.txt (written by build.sh)");
    for (name, bytes) in files {
        let hex = Sha256::digest(&bytes)
            .iter()
            .fold(String::new(), |mut s, b| {
                let _ = write!(s, "{b:02x}");
                s
            });
        let want = format!("{hex}  {name}.wasm");
        assert!(
            sums.lines().any(|l| l == want),
            "{name}: checksums.txt has no line `{want}`"
        );
    }
}
