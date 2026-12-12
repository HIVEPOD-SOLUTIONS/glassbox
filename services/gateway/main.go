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
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/cache"
	"glassbox/lib/events"
	"glassbox/lib/secrets"
)

func main() {
	ctx := context.Background()
	res, err := secrets.NewResolver(ctx, os.Getenv, nil)
	if err != nil {
		log.Fatal(err)
	}
	internalSrc, err := res.Secret(ctx, "INTERNAL_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	res.Start(ctx)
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
	internal := internalSrc.Value()
	if internal == "" && os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		log.Fatal("INTERNAL_TOKEN must be set")
	}
	ledger := lib.NewLogClient(lib.EnvOr("LOG_URL", "http://localhost:8081"), internal)
	ledger.TokenSource = internalSrc
	g := &Gateway{
		manifests: manifests, signer: signer, internal: internal, internalSrc: internalSrc, now: time.Now,
		ledger: ledger,
		apiURL: lib.EnvOr("API_URL", "http://localhost:8080"), httpc: &http.Client{Timeout: 20 * time.Second},
		revoked: map[string]time.Time{}, revokeTTL: 5 * time.Second,
	}
	g.payer = payer
	ptok, err := res.Optional(ctx, "PAYOUT_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	g.payoutToken = strings.TrimSpace(ptok.Value())
	if g.payoutToken == "" && os.Getenv("GLASSBOX_DEV_KEYS") != "1" {
		log.Fatal("PAYOUT_TOKEN must be set (or PAYOUT_TOKEN_SECRET_ID with Secrets Manager): the API requires it for every payout state change outside development")
	}
	if g.cache, err = cache.FromEnv(os.Getenv, func() (string, error) {
		src, err := res.Secret(ctx, "VALKEY_URL")
		if err != nil {
			return "", err
		}
		return src.Value(), nil
	}); err != nil {
		log.Fatal(err)
	}
	log.Printf("valkey: %s", g.cache.State())
	if g.events, err = events.FromEnv(os.Getenv, "gateway", func() (string, error) {
		src, err := res.Secret(ctx, "NATS_URL")
		if err != nil {
			return "", err
		}
		return src.Value(), nil
	}); err != nil {
		log.Fatal(err)
	}
	log.Printf("nats events: %s", g.events.State())
	if g.delegationTTL, err = delegationCacheTTL(os.Getenv("VALKEY_DELEGATION_TTL_SECONDS")); err != nil {
		log.Fatal(err)
	}
	g.pausedFile = os.Getenv("PAYOUT_PAUSED_FILE")
	if g.dailyCapCents, err = parseDailyCap(os.Getenv("PAYOUT_DAILY_CAP_USD")); err != nil {
		log.Fatal(err)
	}
	var conn PayoutConnector = SimulatedConnector{}
	var mobile *MobileRail
	switch rail := os.Getenv("PAYOUT_RAIL"); {
	case rail == "" || rail == "simulated" || rail == "me":
	case isMobileSelection(rail):
		// Asynchronous rails settle later: a worker polls the providers and webhooks prompt it.
		mobile, err = mobileRailFromEnv(ctx, os.Getenv, res, g, internalSrc)
		if err != nil {
			log.Fatal(err)
		}
		conn = mobile
		tick := 5 * time.Second
		go mobile.Run(ctx, tick)
	default:
		log.Fatalf("PAYOUT_RAIL=%q is not a rail (simulated, me, simulated-async, mpesa, mtn-momo, flutterwave, paystack)", rail)
	}
	if os.Getenv("PAYOUT_RAIL") == "me" {
		// Misconfiguration must stop the gateway now, not at the first payout.
		me, err := meConnectorFromEnv(os.Getenv, g.apiURL, internal)
		if err != nil {
			log.Fatal(err)
		}
		me.TokenSource = internalSrc
		log.Printf("gateway: ME payouts sign as %s", me.Chain.Address())
		conn = me
	}
	sms, err := SMSSenderFromEnv(ctx, os.Getenv)
	if err != nil {
		log.Fatal(err) // a bad SMS config must stop the gateway now, not at the first text
	}
	email, err := EmailSenderFromEnv(ctx, os.Getenv)
	if err != nil {
		log.Fatal(err) // likewise for email
	}
	// Every provider sits behind the resolver: the agent names a case, never a number or an address.
	resolving := &ResolvingNotify{SMS: sms, Email: email, Resolve: g.resolveRecipient}
	g.runner = NewBuiltinRunner(map[string]ToolFunc{
		"treasury.pay":     g.treasuryPay(conn, payer),
		"sms.send":         resolving.Send,
		"facts.save_draft": g.saveDraftFacts,
		"approval.pending": g.pendingApprovals,
		"case.status":      g.caseStatus,
	})
	mux := http.NewServeMux()
	mux.Handle("/", g.Routes())
	if mobile != nil {
		mobile.Mount(mux) // provider webhooks: authenticated by each provider's own scheme, not the internal token
	}
	if sim, ok := sms.(*SimulatorSMS); ok {
		mux.HandleFunc("GET /sms/outbox", lib.BearerAuthSource(internalSrc, sim.Outbox.handle))
	}
	if sim, ok := email.(*SimulatorEmail); ok {
		mux.HandleFunc("GET /email/outbox", lib.BearerAuthSource(internalSrc, sim.Outbox.handle))
	}
	log.Printf("gateway: %d tool(s), signer %s, payout rail %s, sms provider %s, email provider %s", len(manifests), signer.DID, conn.Rail(), sms.Provider(), email.Provider())
	if g.pausedFile != "" || g.dailyCapCents > 0 {
		log.Printf("gateway: payout kill switch file %q, daily cap %d cents (0 = none)", g.pausedFile, g.dailyCapCents)
	}
	lib.Serve("gateway", lib.EnvOr("GATEWAY_ADDR", ":8082"), mux)
}

// delegationCacheTTL reads VALKEY_DELEGATION_TTL_SECONDS: how long an "active" delegation answer may be
// reused from Valkey. Unset gives 5 seconds, 0 turns it off, and the most is 30. Anything else stops the
// gateway at start. The cache is off when Valkey is, whatever this says.
func delegationCacheTTL(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 5 * time.Second, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 30 {
		return 0, fmt.Errorf("VALKEY_DELEGATION_TTL_SECONDS=%q: use a whole number of seconds from 0 (off) to 30", v)
	}
	return time.Duration(n) * time.Second, nil
}
