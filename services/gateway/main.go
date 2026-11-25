// Command gateway is the single choke point between agents and anything with
// side effects. Agents never hold DB credentials, wallet keys or API keys.
//
// Per-call algorithm (spec section 8):
//  1. Receive the MCP tool call + Biscuit token; reject if missing.
//  2. Verify the token chain back to the charity root key (crates/delegation).
//  3. Check revocation (Valkey revoked:{token_hash}, fall back to Postgres; cache positives <= 5s).
//  4. Build authorizer facts from TRUSTED sources only: time, amount from the signed
//     payout approval, rolling period total from payouts, recipient verification status.
//  5. Tool args must match the approval exactly (case ID, amount, recipient commitment).
//  6. Run the Biscuit authorizer, then Cedar org policy.
//  7. Deny: append gateway.block, publish gateway.blocked, return 403 with the log index.
//  8. Allow: run the tool in the sandbox (gVisor, no network unless allowlisted,
//     read-only root, 30s timeout, memory cap).
//  9. Append agent.action with args/result hashes; return the result.
package main

import (
	"log"
	"net/http"
	"os"
	"strings"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("POST /mcp/{server}", handleMCP)

	addr := envOr("GATEWAY_ADDR", ":8082")
	log.Printf("gateway listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func handleMCP(w http.ResponseWriter, r *http.Request) {
	// Step 1: no token, no call.
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Biscuit ") {
		http.Error(w, "missing Biscuit token", http.StatusUnauthorized)
		return
	}
	// Steps 2-9: TODO.
	http.Error(w, "not implemented", http.StatusNotImplemented)
}

func ok(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) }

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
