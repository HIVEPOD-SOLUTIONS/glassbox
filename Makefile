# Glassbox top-level tasks. Requires GNU make, Docker, Go, Rust, Python 3.12, Node 22.
.PHONY: help dev down seed demo test test-go test-rust test-py test-web redteam wasm fmt

GO_SERVICES := lib services/log services/api services/gateway services/anchor
PY_PKGS     := agents redteam

help:
	@echo "make dev | down | seed | demo | test | redteam | wasm | fmt"

dev:
	docker compose up -d --build

down:
	docker compose down

# Needs `make dev` running. Reads .env; host ports are published by docker compose.
seed:
	set -a; . ./.env; set +a; cd services/api && \
	  DATABASE_URL=postgres://$$POSTGRES_USER:$$POSTGRES_PASSWORD@localhost:5432/$$POSTGRES_DB?sslmode=disable \
	  API_URL=http://localhost:8080 LOG_URL=http://localhost:8081 go run ./cmd/seed

demo:
	cd agents && SEED_FILE=$${SEED_FILE:-../services/api/secrets/seed.json} python -m glassbox_agents.demo

test: test-go test-rust test-py test-web

# API integration tests need Postgres: TEST_DATABASE_URL=postgres://... make test-go (skipped otherwise).
test-go:
	@for s in $(GO_SERVICES); do (cd $$s && go test ./...) || exit 1; done

test-rust:
	cargo test --workspace

# Install first: pip install -e provenance -e agents -e redteam
test-py:
	@for p in provenance $(PY_PKGS); do (cd $$p && python -m pytest -q) || exit 1; done

test-web:
	cd web && npm test --if-present

# Needs a running stack (make dev && make seed), or wrap it: scripts/with-stack.sh make redteam
redteam:
	cd redteam && SEED_FILE=$${SEED_FILE:-../services/api/secrets/seed.json} python -m glassbox_redteam.run attacks

wasm:
	cargo build -p glassbox-verifier -p glassbox-delegation-wasm --lib --release --target wasm32-unknown-unknown
	wasm-bindgen --target web --out-dir web/src/verifier-wasm --out-name verifier target/wasm32-unknown-unknown/release/glassbox_verifier.wasm
	wasm-bindgen --target web --out-dir web/src/delegation-wasm --out-name delegation target/wasm32-unknown-unknown/release/glassbox_delegation_wasm.wasm

fmt:
	@for s in $(GO_SERVICES); do (cd $$s && gofmt -w .); done
	cargo fmt --all
