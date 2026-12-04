#!/usr/bin/env bash
# Build the WASM bindings the web app commits (web/src/verifier-wasm, web/src/delegation-wasm, web/src/attest-wasm).
#
# The output must be reproducible, because CI rebuilds it and fails if the committed files differ.
# That needs the same rustc (crates/WASM_TOOLCHAIN), the same wasm-bindgen as Cargo.lock, and build
# paths that do not depend on where the repository or the cargo home live.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

want="$(tr -d '[:space:]' < crates/WASM_TOOLCHAIN)"
have="$(rustc --version | awk '{print $2}')"
if [ "$have" != "$want" ]; then
  echo "make wasm needs rustc $want (this is $have): the committed bindings must be reproducible." >&2
  echo "  rustup toolchain install $want --target wasm32-unknown-unknown && rustup override set $want" >&2
  exit 1
fi

bg_want="$(awk '/^name = "wasm-bindgen"$/ {getline; gsub(/"/, "", $3); print $3; exit}' Cargo.lock)"
bg_have="$(wasm-bindgen --version 2>/dev/null | awk '{print $2}' || true)"
if [ "$bg_have" != "$bg_want" ]; then
  echo "make wasm needs wasm-bindgen-cli $bg_want to match Cargo.lock (found '${bg_have:-none}'):" >&2
  echo "  cargo install wasm-bindgen-cli --version $bg_want --locked" >&2
  exit 1
fi

# One codegen unit: with the default 16 the order in which units are merged can vary from run to run, which swapped two
# branches in delegation_bg.wasm between two CI builds of the same commit (same size, 10 bytes moved).
export CARGO_PROFILE_RELEASE_CODEGEN_UNITS=1

# Strip machine-specific paths out of the binary (panic messages and the like).
export RUSTFLAGS="--remap-path-prefix=$root=/glassbox --remap-path-prefix=${CARGO_HOME:-$HOME/.cargo}=/cargo --remap-path-prefix=$(rustc --print sysroot)=/rustc"

cargo build -p glassbox-verifier -p glassbox-delegation-wasm --lib --release --target wasm32-unknown-unknown
# A separate invocation: Cargo unifies dependency features across the packages of one build, and the
# attest crate's dependencies must not change the bytes of the other two bindings.
cargo build -p glassbox-attest --lib --release --target wasm32-unknown-unknown
rm -rf web/src/verifier-wasm web/src/delegation-wasm web/src/attest-wasm
wasm-bindgen --target web --out-dir web/src/verifier-wasm --out-name verifier target/wasm32-unknown-unknown/release/glassbox_verifier.wasm
wasm-bindgen --target web --out-dir web/src/delegation-wasm --out-name delegation target/wasm32-unknown-unknown/release/glassbox_delegation_wasm.wasm
wasm-bindgen --target web --out-dir web/src/attest-wasm --out-name attest target/wasm32-unknown-unknown/release/glassbox_attest.wasm
