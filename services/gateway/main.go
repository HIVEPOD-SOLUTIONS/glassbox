// Command gateway is the single choke point between agents and anything with side effects.
// Agents never hold DB credentials, wallet keys or API keys; only tools behind the gateway do.
//
// Per-call algorithm (spec section 8):
//  1. Receive the MCP tool call + Biscuit token; reject if missing.
//  2. Verify the token chain back to the charity root key (lib/delegation).
//  3. Check revocation (the API is the source of truth; positives are cached <= 5s).
//  4. Build authorizer facts from TRUSTED sources only: time, amount from the signed
//     payout approval, rolling period total from payouts, recipient verification status.
//  5. Tool args must match the approval exactly (case ID, amount, recipient commitment).
//  6. Run the Biscuit authorizer. (Cedar organisation policy is not implemented yet.)
//  7. Deny: append gateway.block, return 403 with the log index.
//  8. Allow: run the tool through the Runner under its manifest (timeout, scoped secrets).
//  9. Append agent.action with args/result hashes; return the result.
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"glassbox/lib"
)

func main() {
	signer, err := lib.SignerFromEnv(lib.RoleGateway)
	if err != nil {
		log.Fatal(err)
	}
	payer, err := lib.SignerFromEnv(lib.RolePayout)
	if err != nil {
		log.Fatal(err)
	}
	manifests, err := LoadManifests(lib.EnvOr("TOOLS_DIR", "./tools"))
	if err != nil {
		log.Fatal(err)
	}
	internal := os.Getenv("INTERNAL_TOKEN")
	if internal == "" && os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		log.Fatal("INTERNAL_TOKEN must be set")
	}
	g := &Gateway{
		manifests: manifests, signer: signer, internal: internal, now: time.Now,
		ledger: lib.NewLogClient(lib.EnvOr("LOG_URL", "http://localhost:8081"), internal),
		apiURL: lib.EnvOr("API_URL", "http://localhost:8080"), httpc: &http.Client{Timeout: 20 * time.Second},
		revoked: map[string]time.Time{}, revokeTTL: 5 * time.Second,
	}
	var conn PayoutConnector = SimulatedConnector{}
	if os.Getenv("PAYOUT_RAIL") == "me" {
		conn = MEConnector{RPCURL: os.Getenv("ME_RPC_URL"), Contract: os.Getenv("ME_TREASURY_CONTRACT")}
	}
	outbox := &SMSOutbox{}
	g.runner = NewBuiltinRunner(map[string]ToolFunc{
		"treasury.pay":     g.treasuryPay(conn, payer),
		"sms.send":         outbox.send,
		"facts.save_draft": g.saveDraftFacts,
		"approval.pending": g.pendingApprovals,
		"case.status":      g.caseStatus,
	})
	mux := http.NewServeMux()
	mux.Handle("/", g.Routes())
	if os.Getenv("SMS_PROVIDER") == "" || os.Getenv("SMS_PROVIDER") == "simulator" {
		mux.HandleFunc("GET /sms/outbox", lib.BearerAuth(internal, outbox.handle))
	}
	log.Printf("gateway: %d tool(s), signer %s, payout rail %s", len(manifests), signer.DID, conn.Rail())
	lib.Serve("gateway", lib.EnvOr("GATEWAY_ADDR", ":8082"), mux)
}
