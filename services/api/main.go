// Command api serves cases, rules, donations, appeals and donor tracking. It also hosts the
// rules engine (CEL via cel-go): POST /v1/evaluate/{id} runs the current signed rule on confirmed
// facts, logs case.decision and, if approved, signs a payout approval. See spec sections 5.3, 5.5
// and 7. It never moves money: the gateway and treasury tool do, and only against an approval
// this service signed.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/lib"
	"glassbox/services/api/migrations"
)

func main() {
	ctx := context.Background()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := waitFor(ctx, pool); err != nil {
		log.Fatal(err)
	}
	if err := migrations.Apply(ctx, pool); err != nil {
		log.Fatal(err)
	}

	app, err := NewApp(ctx, pool)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("api: charity %s (%s), rules signer %s", app.charityID, app.charityDID, app.rulesKey.DID)
	lib.Serve("api", lib.EnvOr("API_ADDR", ":8080"), lib.CORS(app.Routes()))
}

func waitFor(ctx context.Context, pool *pgxpool.Pool) error {
	var err error
	for i := 0; i < 30; i++ {
		if err = pool.Ping(ctx); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return err
}

// NewApp wires keys, the vault and the log client, and registers staff signing keys with the log.
func NewApp(ctx context.Context, pool *pgxpool.Pool) (*App, error) {
	a := &App{db: pool, charityID: lib.EnvOr("CHARITY_ID", "charity_demo"), specsDir: lib.EnvOr("SPECS_DIR", "../../specs"),
		internalTk: os.Getenv("INTERNAL_TOKEN"), staffTk: os.Getenv("STAFF_TOKEN"),
		approvalTT: time.Duration(lib.EnvInt("APPROVAL_TTL_HOURS", 24)) * time.Hour}
	if os.Getenv("GLASSBOX_DEV_KEYS") != "1" && (a.internalTk == "" || a.staffTk == "") {
		log.Fatal("INTERNAL_TOKEN and STAFF_TOKEN must be set (or GLASSBOX_DEV_KEYS=1 for local development)")
	}
	var err error
	if a.vault, err = NewVault(); err != nil {
		return nil, err
	}
	for role, dst := range map[string]**lib.Signer{lib.RoleAPI: &a.apiKey, lib.RoleRules: &a.rulesKey, lib.RoleCharity: &a.charityKey} {
		if *dst, err = lib.SignerFromEnv(role); err != nil {
			return nil, err
		}
	}
	a.charityDID = a.charityKey.DID
	a.ledger = lib.NewLogClient(lib.EnvOr("LOG_URL", "http://localhost:8081"), a.internalTk)

	// Keep the log's signer list in step with staff, so a named human can sign rule.publish.
	_ = a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT signing_did FROM staff WHERE signing_did IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var did string
			if rows.Scan(&did) == nil {
				if err := a.ledger.RegisterSigner(ctx, did); err != nil {
					log.Printf("could not register staff signer with the log: %v", err)
				}
			}
		}
		return nil
	})
	return a, nil
}

func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })

	// Public.
	mux.HandleFunc("GET /v1/charity", h(a.charity))
	mux.HandleFunc("GET /v1/programs", h(a.programs))
	mux.HandleFunc("GET /v1/rules", h(a.listRules))
	mux.HandleFunc("GET /v1/treasury", h(a.treasury))
	mux.HandleFunc("GET /track/{token}", h(a.track))
	mux.HandleFunc("POST /v1/donations", h(a.createDonation))

	// Applicants (authenticated by the access token returned at creation; SMS arrives via webhook).
	mux.HandleFunc("POST /v1/applications", h(a.createApplication))
	mux.HandleFunc("GET /v1/applications/{id}", h(a.getApplication))
	mux.HandleFunc("POST /v1/applications/{id}/confirm", h(a.confirmFacts))
	mux.HandleFunc("POST /v1/applications/{id}/appeal", h(a.openAppeal))

	// Rules engine: internal callers or the applicant themself. Idempotent.
	mux.HandleFunc("POST /v1/evaluate/{id}", h(a.evaluate))

	// Charity staff.
	mux.HandleFunc("POST /v1/rules", a.staff(rolesRules, a.createRule))
	mux.HandleFunc("GET /v1/rules/drafts", a.staff(rolesRules, a.listDrafts))
	mux.HandleFunc("POST /v1/rules/{id}/publish", a.staff(rolesRules, a.publishRule))
	mux.HandleFunc("GET /v1/me", a.staff(rolesAnyone, a.me))
	mux.HandleFunc("GET /v1/cases", a.staff(rolesAnyone, a.listCases))
	mux.HandleFunc("POST /v1/applications/{id}/verify-identity", a.staff(rolesReview, a.verifyIdentity))
	mux.HandleFunc("GET /v1/review-queue", a.staff(rolesReview, a.reviewQueue))
	mux.HandleFunc("POST /v1/decisions/{id}/review", a.staff(rolesReview, a.reviewDecision))
	mux.HandleFunc("GET /v1/appeals", a.staff(rolesReview, a.listAppeals))
	mux.HandleFunc("POST /v1/appeals/{id}/resolve", a.staff(rolesReview, a.resolveAppeal))
	mux.HandleFunc("GET /v1/delegations", a.staff(rolesAnyone, a.listDelegations))
	mux.HandleFunc("POST /v1/delegations", a.staff(rolesAdmin, a.createDelegation))
	mux.HandleFunc("POST /v1/delegations/{id}/revoke", a.staff(rolesAdmin, a.revokeDelegation))
	mux.HandleFunc("GET /v1/agent-actions", a.staff(rolesAnyone, a.listActions))

	// Internal (intake agent, gateway).
	mux.HandleFunc("POST /internal/applications/{id}/facts", a.internal(h(a.saveDraftFacts)))
	mux.HandleFunc("GET /internal/approvals/pending", a.internal(h(a.pendingApprovals)))
	mux.HandleFunc("POST /internal/delegation-status", a.internal(h(a.delegationStatus)))
	mux.HandleFunc("POST /internal/payout-context", a.internal(h(a.payoutContext)))
	mux.HandleFunc("POST /internal/payouts/reserve", a.internal(h(a.reservePayout)))
	mux.HandleFunc("POST /internal/payouts/{id}/complete", a.internal(h(a.completePayout)))
	mux.HandleFunc("POST /internal/agent-actions", a.internal(h(a.recordAgentAction)))
	return mux
}
