# Glassbox top-level tasks. Requires GNU make, Docker, Go, Rust, Python 3.12, Node 22.
.PHONY: help dev down seed demo test test-go test-rust test-py test-web redteam wasm fmt

GO_SERVICES := services/log services/api services/gateway services/anchor
PY_PKGS     := agents redteam provenance

help:
	@echo "make dev | down | seed | demo | test | redteam | wasm | fmt"

dev:
	docker compose up -d --build

down:
	docker compose down

seed:
	cd services/api && go run ./cmd/seed

demo:
	cd agents && python -m glassbox_agents.demo

test: test-go test-rust test-py test-web

test-go:
	@for s in $(GO_SERVICES); do (cd $$s && go test ./...) || exit 1; done

test-rust:
	cargo test --workspace

test-py:
	@for p in $(PY_PKGS); do (cd $$p && python -m pytest -q) || exit 1; done

test-web:
	cd web && npm test --if-present

redteam:
	cd redteam && python -m glassbox_redteam.run attacks

wasm:
	cd crates/verifier && wasm-pack build --target web --out-dir ../../web/src/verifier-wasm

fmt:
	@for s in $(GO_SERVICES); do (cd $$s && gofmt -w .); done
	cargo fmt --all
