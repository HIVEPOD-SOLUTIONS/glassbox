# ADR 0001: One public monorepo

- Status: accepted
- Date: 2026-11-25

## Context

Glassbox spans Go services, Rust crates, smart contracts, Python agents and a Next.js app. The
shared formats in `specs/` must stay in sync across all of them.

## Decision

Use one public Apache-2.0 monorepo. Each component builds on its own (own `go.mod`,
`Cargo.toml`, `pyproject.toml` or `package.json`); `go.work` and the root Cargo workspace tie
them together for local development. The root `Makefile` is the single entry point.

## Consequences

- A change to a spec and every component that uses it lands in one PR.
- CI must be path-filtered so a web-only change doesn't rebuild contracts.
