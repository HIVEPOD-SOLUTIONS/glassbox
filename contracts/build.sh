#!/usr/bin/env bash
# Build the five contracts (anchor, delegations, treasury, multisig, stablecoin) as wasm that cosmwasm-vm 1.4 (wasmvm 1.4.1, wasmd 0.43.0) accepts, write
# them to contracts/artifacts/ with sha256 sums, and check them with the wasm-check tests.
#
# Why not plain `cargo build --release --target wasm32-unknown-unknown` on current stable: rustc
# 1.96 emits bulk-memory (memory.copy / memory.fill), and from 1.82 also reference-types and
# multi-value. cosmwasm-vm 1.4's gatekeeper rejects bulk memory and reference types, and its
# singlepass compiler has multi-value off. Rust 1.81.0 (LLVM 18) emits MVP + sign-extension, which
# cosmwasm-vm >= 1.1 allows, and ships a precompiled wasm32 std without those features.
#
# Modes (GLASSBOX_WASM_MODE):
#   pinned  (default)  rustup toolchain 1.81.0 with its installed wasm32-unknown-unknown target.
#   buildstd           nightly (GLASSBOX_WASM_NIGHTLY, default nightly-2025-08-02) with rust-src,
#                      -Zbuild-std and -C target-cpu=mvp. Slower; produces MVP + sign-ext too.
# Nothing is installed by this script. If a toolchain is missing it says what to `rustup` yourself.
#
# Optional: if `wasm-opt` is on PATH and GLASSBOX_WASM_OPT=1, it is run with the lowering passes
# for belt and braces; the default does not need it.
set -euo pipefail
cd "$(dirname "$0")"

MODE="${GLASSBOX_WASM_MODE:-pinned}"
PKGS=(-p glassbox-anchor -p glassbox-delegations -p glassbox-treasury -p glassbox-multisig -p glassbox-stablecoin)
NAMES=(glassbox_anchor glassbox_delegations glassbox_treasury glassbox_multisig glassbox_stablecoin)
REMAP="--remap-path-prefix=$PWD=/src --remap-path-prefix=${CARGO_HOME:-$HOME/.cargo}=/cargo"
# RUSTFLAGS replaces .cargo/config.toml's rustflags, so --import-undefined is repeated here.
BASEFLAGS="-C link-arg=--import-undefined $REMAP"

case "$MODE" in
pinned)
  TC="${GLASSBOX_WASM_TOOLCHAIN:-1.81.0}"
  TARGET_DIR="target/wasm"
  if ! rustc "+$TC" --version >/dev/null 2>&1; then
    echo "toolchain $TC is not installed. Install it yourself: rustup toolchain install $TC --target wasm32-unknown-unknown" >&2
    exit 1
  fi
  if [ ! -d "$(rustc "+$TC" --print sysroot)/lib/rustlib/wasm32-unknown-unknown" ]; then
    echo "toolchain $TC has no wasm32-unknown-unknown std. Run: rustup target add wasm32-unknown-unknown --toolchain $TC" >&2
    exit 1
  fi
  export RUSTFLAGS="$BASEFLAGS"
  CARGO_TARGET_DIR="$TARGET_DIR" cargo "+$TC" build --locked --release --target wasm32-unknown-unknown "${PKGS[@]}"
  ;;
buildstd)
  TC="${GLASSBOX_WASM_NIGHTLY:-nightly-2025-08-02}"
  TARGET_DIR="target/wasm-buildstd"
  if ! rustc "+$TC" --version >/dev/null 2>&1; then
    echo "toolchain $TC is not installed (needs the rust-src component)." >&2
    exit 1
  fi
  export RUSTFLAGS="$BASEFLAGS -C target-cpu=mvp -C target-feature=+mutable-globals,+sign-ext"
  CARGO_TARGET_DIR="$TARGET_DIR" cargo "+$TC" build --locked --release --target wasm32-unknown-unknown \
    -Zbuild-std=std,panic_abort "${PKGS[@]}"
  ;;
*)
  echo "unknown GLASSBOX_WASM_MODE=$MODE (pinned|buildstd)" >&2
  exit 1
  ;;
esac

rm -rf artifacts
mkdir -p artifacts
for n in "${NAMES[@]}"; do
  cp "$TARGET_DIR/wasm32-unknown-unknown/release/$n.wasm" "artifacts/$n.wasm"
  if [ "${GLASSBOX_WASM_OPT:-0}" = 1 ]; then
    command -v wasm-opt >/dev/null || { echo "GLASSBOX_WASM_OPT=1 but wasm-opt is not on PATH" >&2; exit 1; }
    wasm-opt -Os --signext-lowering --llvm-memory-copy-fill-lowering --strip-debug \
      "artifacts/$n.wasm" -o "artifacts/$n.wasm"
  fi
done
(cd artifacts && sha256sum "${NAMES[@]/%/.wasm}" > checksums.txt && cat checksums.txt)

# Static validation against the cosmwasm-vm 1.4 rules; fails if an artifact is missing or bad.
env -u RUSTFLAGS GLASSBOX_REQUIRE_WASM=1 cargo test --locked -p glassbox-wasm-check
echo "OK: contracts/artifacts/ built with $MODE ($TC) and checked. Not uploaded anywhere."
