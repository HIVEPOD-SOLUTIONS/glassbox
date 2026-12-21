// Command api serves cases, rules, donations, appeals and donor tracking. It also hosts the
// rules engine (CEL via cel-go): POST /v1/evaluate/{id} runs the current signed rule on confirmed
// facts, logs case.decision and, if approved, signs a payout approval. See spec sections 5.3, 5.5
// and 7. It never moves money: the gateway and treasury tool do, and only against an approval
// this service signed.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/lib"
	"glassbox/lib/cache"
	"glassbox/lib/events"
	"glassbox/lib/secrets"
	"glassbox/services/api/migrations"
)

func main() {
	ctx := context.Background()
	res, err := secrets.NewResolver(ctx, os.Getenv, nil)
	if err != nil {
		log.Fatal(err)
	}
	dbSrc, err := res.DatabaseURL(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if dbSrc.Value() == "" {
		log.Fatal("DATABASE_URL is required")
	}
	pool, err := newPool(ctx, dbSrc)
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

	app, err := NewAppWith(ctx, pool, res)
	if err != nil {
		log.Fatal(err)
	}
	if err := app.checkPoolCurrency(ctx, os.Getenv); err != nil {
		log.Fatal(err)
	}
	res.Start(ctx)
	if app.giftWallets != nil {
		go app.runGiftWallets(ctx)
	}
	if app.noticesOn() {
		go app.runDonorNotices(ctx)
	}
	go app.runNotifier(ctx)
	if app.rampOn() && app.ramp.mode == "float" {
		go app.runRamp(ctx)
	}
	log.Printf("api: charity %s (%s), rules signer %s", app.charityID, app.charityDID, app.rulesKey.DID)
	lib.Serve("api", lib.EnvOr("API_ADDR", ":8080"), lib.CORS(app.Routes()))
}

// newPool opens the connection pool. When the database URL comes from Secrets Manager, every new
// connection is made with the current value (BeforeConnect), so a rotated database password is
// used for connections opened after the rotation; connections already open keep working until the
// server closes them.
func newPool(ctx context.Context, src *secrets.Source) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(src.Value())
	if err != nil {
		// pgx's error can quote part of the connection string, so say nothing about its content.
		return nil, errors.New("DATABASE_URL is not a valid PostgreSQL connection string")
	}
	if src.Refreshable() {
		cfg.BeforeConnect = func(_ context.Context, cc *pgx.ConnConfig) error {
			fresh, err := pgx.ParseConfig(src.Value())
			if err != nil {
				return errors.New("DATABASE_URL (refreshed) is not a valid PostgreSQL connection string")
			}
			cc.Host, cc.Port, cc.Database, cc.User, cc.Password = fresh.Host, fresh.Port, fresh.Database, fresh.User, fresh.Password
			return nil
		}
	}
	return pgxpool.NewWithConfig(ctx, cfg)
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

// NewApp is NewAppWith with a secrets resolver built from the environment.
func NewApp(ctx context.Context, pool *pgxpool.Pool) (*App, error) {
	res, err := secrets.NewResolver(ctx, os.Getenv, nil)
	if err != nil {
		return nil, err
	}
	return NewAppWith(ctx, pool, res)
}

// NewAppWith wires keys, the vault and the log client, and registers staff signing keys with the
// log. INTERNAL_TOKEN and STAFF_TOKEN come from res (the environment, or Secrets Manager).
func NewAppWith(ctx context.Context, pool *pgxpool.Pool, res *secrets.Resolver) (*App, error) {
	a := &App{db: pool, charityID: lib.EnvOr("CHARITY_ID", "charity_demo"), specsDir: lib.EnvOr("SPECS_DIR", "../../specs"),
		approvalTT: time.Duration(lib.EnvInt("APPROVAL_TTL_HOURS", 24)) * time.Hour}
	var err error
	if a.internalSrc, err = res.Secret(ctx, "INTERNAL_TOKEN"); err != nil {
		return nil, err
	}
	if a.staffSrc, err = res.Secret(ctx, "STAFF_TOKEN"); err != nil {
		return nil, err
	}
	if a.donationSrc, err = res.Optional(ctx, "DONATION_TOKEN"); err != nil {
		return nil, err
	}
	// Optional Valkey: off unless VALKEY_ENABLED=1 (docs/valkey.md). Built before the sign-in code, which
	// shares its rate limit through it.
	if a.cache, err = cache.FromEnv(os.Getenv, func() (string, error) {
		src, err := res.Secret(ctx, "VALKEY_URL")
		if err != nil {
			return "", err
		}
		return src.Value(), nil
	}); err != nil {
		return nil, err
	}
	log.Printf("api: valkey %s", a.cache.State())
	// Optional NATS notifications: off unless NATS_ENABLED=1 (docs/nats.md).
	if a.events, err = events.FromEnv(os.Getenv, "api", func() (string, error) {
		src, err := res.Secret(ctx, "NATS_URL")
		if err != nil {
			return "", err
		}
		return src.Value(), nil
	}); err != nil {
		return nil, err
	}
	log.Printf("api: nats events %s", a.events.State())
	if err := a.initStaffAuth(os.Getenv); err != nil {
		return nil, err
	}
	if os.Getenv("GLASSBOX_DEV_KEYS") != "1" && (a.internalSrc.Value() == "" || (a.staffSrc.Value() == "" && a.tokenAuthOn())) {
		log.Fatal("INTERNAL_TOKEN and STAFF_TOKEN must be set (or GLASSBOX_DEV_KEYS=1 for local development)")
	}
	log.Printf("api: staff sign-in mode %q", a.authCfg.mode)
	if a.meID, err = MEIDFromEnv(os.Getenv); err != nil {
		return nil, err
	}
	if a.meID != nil {
		log.Printf("api: ME ID check on (%s, minimum KYC %q)", a.meID.RESTURL, a.meID.MinKYC)
	}
	a.dev = os.Getenv("GLASSBOX_DEV_KEYS") == "1"
	if a.resolve, err = resolveSettingsFromEnv(os.Getenv, a.dev); err != nil {
		return nil, err
	}
	if a.approvalChainID, a.approvalTreasury, err = approvalDomainFromEnv(os.Getenv); err != nil {
		return nil, err
	}
	if a.approvalTreasury != "" {
		log.Printf("api: approvals are signed for chain %s, treasury %s", a.approvalChainID, a.approvalTreasury)
	}
	if a.chainVerify, err = chainVerifierFromEnv(os.Getenv); err != nil {
		return nil, err
	}
	if a.chainVerify != nil {
		log.Printf("api: completing an ME payout is verified against the treasury contract %s", a.chainVerify.contract)
	}
	if a.giftWallets, err = giftWalletsFromEnv(os.Getenv, a.chainVerify, a.dev); err != nil {
		return nil, err
	}
	if a.giftWallets != nil {
		log.Printf("api: one-time deposit addresses are on: gifts are deposited into the treasury %s", a.chainVerify.contract)
	}
	if a.donors, err = donorsFromEnv(os.Getenv, a.chainVerify, a.dev, a.pk); err != nil {
		return nil, err
	}
	if a.donors != nil {
		log.Printf("api: donor accounts are on: each has a wallet that pays into the treasury %s (email codes: %v)", a.chainVerify.contract, a.donors.mailer != nil)
	}
	if a.evidence, a.evidencePrefix, err = evidenceObjectsFromEnv(os.Getenv); err != nil {
		return nil, err
	}
	if a.evidence != nil {
		log.Printf("api: proof-of-need documents are kept in S3 (sealed first), under %s", a.evidencePrefix)
	}
	{
		var m donorMailer
		site := strings.TrimSpace(os.Getenv("DONOR_SITE_URL"))
		if a.donors != nil {
			m, site = a.donors.mailer, a.donors.siteURL
		} else if m, err = donorMailerFromEnv(os.Getenv, a.dev); err != nil {
			return nil, err
		}
		if a.notifier, err = notifierFromEnv(os.Getenv, a.dev, m, site); err != nil {
			return nil, err
		}
		log.Printf("api: notifications can use: email %v, text %v, push %v (each person chooses; nothing is on until they switch it on)",
			a.notifier.available("email"), a.notifier.available("sms"), a.notifier.available("push"))
	}
	if a.ramp, err = rampFromEnv(os.Getenv, a.dev, a.donors); err != nil {
		return nil, err
	}
	if a.ramp != nil {
		if a.donors == nil || a.chainVerify == nil {
			return nil, errors.New("RAMP_MODE needs DONOR_ACCOUNTS=1 and the chain settings")
		}
		if a.ramp.mode == "float" {
			a.ramp.partner = simPartner{a}
		}
		log.Printf("api: converting mobile money and MEC is on (mode %s, sandbox %v)", a.ramp.mode, a.ramp.sandbox)
	}
	ptok, err := res.Optional(ctx, "PAYOUT_TOKEN")
	if err != nil {
		return nil, err
	}
	if a.payoutToken = strings.TrimSpace(ptok.Value()); a.payoutToken != "" {
		log.Printf("api: PAYOUT_TOKEN is set: payout state changes need it, not the internal token")
	}
	if err := checkPayoutToken(a.dev, a.payoutToken); err != nil {
		return nil, err
	}
	if a.donationDemo, err = donationModeFromEnv(os.Getenv("DONATION_MODE"), a.dev); err != nil {
		return nil, err
	}
	if a.donationDemo {
		log.Printf("api: DONATION_MODE=demo: anyone can record a donation, so the pool figures prove nothing. Development and demos only.")
	}
	if a.meLookup, err = MEIDLookupFromEnv(os.Getenv); err != nil {
		return nil, err
	}
	if a.meLookup != nil {
		log.Printf("api: ME ID status lookup on (%s)", a.meLookup.RESTURL)
	}
	if err := a.initAttest(os.Getenv); err != nil {
		return nil, err
	}
	if a.tadmin, err = initTreasuryAdmin(os.Getenv); err != nil {
		return nil, err
	}
	if a.vault, err = NewVault(); err != nil {
		return nil, err
	}
	for role, dst := range map[string]**lib.Signer{lib.RoleAPI: &a.apiKey, lib.RoleRules: &a.rulesKey, lib.RoleCharity: &a.charityKey} {
		if *dst, err = lib.SignerFromEnv(role); err != nil {
			return nil, err
		}
	}
	a.charityDID = a.charityKey.DID
	a.ledger = lib.NewLogClient(lib.EnvOr("LOG_URL", "http://localhost:8081"), a.internalSrc.Value())
	a.ledger.TokenSource = a.internalSrc
	a.ledger.AttestedBy = os.Getenv("LOG_ATTESTED_TOKEN")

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
				if err := a.ledger.RegisterSigner(ctx, did, []string{"rule.publish"}); err != nil {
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
	mux.HandleFunc("GET /v1/network", h(a.networkInfo))
	mux.HandleFunc("POST /v1/intake/suggest", h(a.intakeSuggest))
	mux.HandleFunc("GET /v1/me-id/{address}", h(a.meIDStatus))
	mux.HandleFunc("GET /track/{token}", h(a.track))
	mux.HandleFunc("POST /v1/donations", a.donationGate(h(a.createDonation)))
	mux.HandleFunc("GET /v1/donations/chain", h(a.chainDonationInfo))
	mux.HandleFunc("POST /v1/donations/chain", h(a.createChainDonation))
	mux.HandleFunc("POST /v1/donations/wallet", h(a.createGiftWallet))
	mux.HandleFunc("GET /v1/donations/wallet/{id}", h(a.giftWalletStatus))
	mux.HandleFunc("POST /v1/donations/recover-link", h(a.recoverLink))

	// Donor accounts (donor_auth.go, donor_email.go, donor_wallet.go, donor_pay.go, donor_gifts.go). The ceremony and recovery calls are open and
	// limited per client; the rest need a donor session.
	mux.HandleFunc("GET /v1/donor/config", h(a.donorConfig))
	mux.HandleFunc("POST /v1/donor/register/begin", a.donorOpen(donorCeremonyLimit, a.donorRegisterBegin))
	mux.HandleFunc("POST /v1/donor/register/finish", a.donorOpen(donorCeremonyLimit, a.donorRegisterFinish))
	mux.HandleFunc("POST /v1/donor/login/begin", a.donorOpen(donorCeremonyLimit, a.donorLoginBegin))
	mux.HandleFunc("POST /v1/donor/login/finish", a.donorOpen(donorCeremonyLimit, a.donorLoginFinish))
	mux.HandleFunc("POST /v1/donor/logout", h(a.donorLogout))
	mux.HandleFunc("POST /v1/donor/recover/code/begin", a.donorOpen(donorRecoverLimit, a.donorRecoverCodeBegin))
	mux.HandleFunc("POST /v1/donor/recover/payment/begin", a.donorOpen(donorRecoverLimit, a.donorRecoverPaymentBegin))
	mux.HandleFunc("POST /v1/donor/recover/finish", a.donorOpen(donorCeremonyLimit, a.donorRecoverFinish))
	mux.HandleFunc("POST /v1/donor/email/signin/start", a.donorOpen(donorEmailLimit, a.donorEmailSignInStart))
	mux.HandleFunc("POST /v1/donor/email/signin/finish", a.donorOpen(donorRecoverLimit, a.donorEmailSignInFinish))
	mux.HandleFunc("POST /v1/donor/email/signup/start", a.donorOpen(donorEmailLimit, a.donorEmailSignUpStart))
	mux.HandleFunc("POST /v1/donor/email/signup/finish", a.donorOpen(donorRecoverLimit, a.donorEmailSignUpFinish))
	mux.HandleFunc("GET /v1/donor/me", a.donor(a.donorMe))
	mux.HandleFunc("GET /v1/donor/gifts", a.donor(a.donorGifts))
	mux.HandleFunc("POST /v1/donor/claim", a.donor(a.donorClaim))
	mux.HandleFunc("GET /v1/donor/passkeys", a.donor(a.donorPasskeys))
	mux.HandleFunc("POST /v1/donor/passkeys/begin", a.donor(a.donorAddPasskeyBegin))
	mux.HandleFunc("POST /v1/donor/passkeys/finish", a.donor(a.donorAddPasskeyFinish))
	mux.HandleFunc("POST /v1/donor/passkeys/{cred}/revoke", a.donor(a.donorRevokePasskey))
	mux.HandleFunc("POST /v1/donor/recovery-code", a.donor(a.donorNewRecoveryCode))
	mux.HandleFunc("POST /v1/donor/email/start", a.donor(a.donorEmailStart))
	mux.HandleFunc("POST /v1/donor/email/verify", a.donor(a.donorEmailVerify))
	mux.HandleFunc("POST /v1/donor/email/remove", a.donor(a.donorEmailRemove))
	mux.HandleFunc("POST /v1/donor/notifications", a.donor(a.donorNotices))
	mux.HandleFunc("GET /v1/donor/notify", a.donor(a.donorNotify("get")))
	mux.HandleFunc("POST /v1/donor/notify", a.donor(a.donorNotify("set")))
	mux.HandleFunc("POST /v1/donor/notify/push", a.donor(a.donorNotify("push")))
	mux.HandleFunc("POST /v1/donor/notify/push/remove", a.donor(a.donorNotify("unpush")))
	mux.HandleFunc("GET /v1/me/notify", a.staff(rolesAnyone, a.staffNotify("get")))
	mux.HandleFunc("POST /v1/me/notify", a.staff(rolesAnyone, a.staffNotify("set")))
	mux.HandleFunc("POST /v1/me/notify/push", a.staff(rolesAnyone, a.staffNotify("push")))
	mux.HandleFunc("POST /v1/me/notify/push/remove", a.staff(rolesAnyone, a.staffNotify("unpush")))
	mux.HandleFunc("GET /v1/applications/{id}/notify", h(a.applicantNotify("get")))
	mux.HandleFunc("POST /v1/applications/{id}/notify", h(a.applicantNotify("set")))
	mux.HandleFunc("POST /v1/applications/{id}/notify/push", h(a.applicantNotify("push")))
	mux.HandleFunc("POST /v1/applications/{id}/notify/push/remove", h(a.applicantNotify("unpush")))
	mux.HandleFunc("GET /v1/ramp/config", h(a.rampConfig))
	mux.HandleFunc("POST /v1/donor/ramp/quote", a.donor(a.rampQuoteHandler))
	mux.HandleFunc("POST /v1/donor/ramp/topup", a.donor(a.rampTopup))
	mux.HandleFunc("GET /v1/donor/ramp/orders", a.donor(a.rampOrders))
	mux.HandleFunc("GET /v1/donor/ramp/orders/{id}", a.donor(a.rampOrderGet))
	mux.HandleFunc("POST /v1/donor/ramp/orders/{id}/simulate", a.donor(a.rampSimulate))
	mux.HandleFunc("POST /v1/donor/ramp/cashout/begin", a.donor(a.rampCashoutBegin))
	mux.HandleFunc("POST /v1/donor/ramp/cashout/finish", a.donor(a.rampCashoutFinish))
	mux.HandleFunc("GET /v1/ramp", a.staff(rolesAdmin, a.rampAdminStatus))
	mux.HandleFunc("POST /v1/ramp/reserve", a.staff(rolesAdmin, a.rampAdminReserve))
	mux.HandleFunc("POST /v1/ramp/float", a.staff(rolesAdmin, a.rampAdminFloat))
	mux.HandleFunc("POST /v1/ramp/pause", a.staff(rolesAdmin, a.rampAdminPause))
	mux.HandleFunc("POST /v1/donor/pay/begin", a.donor(a.donorPayBegin))
	mux.HandleFunc("POST /v1/donor/pay/finish", a.donor(a.donorPayFinish))

	// Applicants (authenticated by the access token returned at creation; SMS arrives via webhook).
	mux.HandleFunc("POST /v1/applications", h(a.createApplication))
	mux.HandleFunc("GET /v1/applications/{id}", h(a.getApplication))
	mux.HandleFunc("POST /v1/applications/{id}/confirm", h(a.confirmFacts))
	mux.HandleFunc("POST /v1/applications/{id}/appeal", h(a.openAppeal))
	// How the applicant is reached: text, email, both or neither (notifications.go).
	mux.HandleFunc("GET /v1/applications/{id}/notifications", h(a.getNotifications))
	mux.HandleFunc("POST /v1/applications/{id}/notifications", h(a.setNotifications))
	mux.HandleFunc("PUT /v1/applications/{id}/payout-address", h(a.setPayoutAddress))
	mux.HandleFunc("GET /v1/applications/{id}/evidence", h(a.evidenceList))
	mux.HandleFunc("POST /v1/applications/{id}/evidence", h(a.evidenceAdd))
	mux.HandleFunc("POST /v1/applications/{id}/evidence/{eid}/remove", h(a.evidenceRemove))
	mux.HandleFunc("GET /v1/cases/{id}/evidence", a.staff(rolesReview, a.staffEvidenceList))
	mux.HandleFunc("GET /v1/cases/{id}/evidence/{eid}", a.staff(rolesReview, a.staffEvidenceGet))

	// Rules engine: internal callers or the applicant themself. Idempotent.
	mux.HandleFunc("POST /v1/evaluate/{id}", h(a.evaluate))

	// Charity staff.
	mux.HandleFunc("POST /v1/rules", a.staff(rolesRules, a.createRule))
	mux.HandleFunc("GET /v1/rules/drafts", a.staff(rolesRules, a.listDrafts))
	mux.HandleFunc("POST /v1/rules/{id}/publish", a.staff(rolesRules, a.publishRule))
	mux.HandleFunc("POST /v1/programs/{id}/donor-settings", a.staff(rolesAdmin, a.setProgramDonorSettings))
	mux.HandleFunc("GET /v1/me", a.staff(rolesAnyone, a.me))
	mux.HandleFunc("GET /v1/me/signing-keys", a.staff(rolesAnyone, a.mySigningKeys))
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
	// Resolving a payout the provider never answered takes two people (payout_resolution.go).
	mux.HandleFunc("GET /v1/payouts/stuck", a.staff(rolesAnyone, a.stuckPayouts))
	mux.HandleFunc("GET /v1/payout-resolutions", a.staff(rolesAnyone, a.listPayoutResolutions))
	mux.HandleFunc("POST /v1/payouts/{id}/resolutions", a.staff(rolesProposers, a.proposePayoutResolution))
	mux.HandleFunc("POST /v1/payout-resolutions/{id}/approve", a.staff(rolesAdmin, a.approvePayoutResolution))
	mux.HandleFunc("POST /v1/payout-resolutions/{id}/reject", a.staff(rolesProposers, a.rejectPayoutResolution))

	// Staff sign-in: passkeys (STAFF_AUTH=passkey or both). See docs/passkeys.md.
	mux.HandleFunc("GET /v1/auth/config", h(a.authConfig))
	mux.HandleFunc("POST /v1/passkeys/login/begin", a.ceremony(a.loginBegin))
	mux.HandleFunc("POST /v1/passkeys/login/finish", a.ceremony(a.loginFinish))
	mux.HandleFunc("POST /v1/passkeys/register/begin", a.ceremony(a.registerBegin))
	mux.HandleFunc("POST /v1/passkeys/register/finish", a.ceremony(a.registerFinish))
	mux.HandleFunc("POST /v1/session/logout", h(a.sessionLogout))
	mux.HandleFunc("GET /v1/staff", a.staff(rolesAdmin, a.listStaff))
	mux.HandleFunc("POST /v1/staff", a.staff(rolesAdmin, a.createStaff))
	mux.HandleFunc("GET /v1/cases/{id}/contact", a.staff(rolesReview, a.supportContactView))
	mux.HandleFunc("POST /v1/cases/{id}/contact", a.staff(rolesReview, a.supportContact))
	mux.HandleFunc("POST /v1/cases/{id}/access-code", a.staff(rolesReview, a.supportAccessCode))
	mux.HandleFunc("GET /v1/payouts", a.staff(rolesAnyone, a.listPayouts))
	mux.HandleFunc("GET /v1/donations", a.staff(rolesAnyone, a.listDonations))
	mux.HandleFunc("GET /v1/settings", a.staff(rolesAdmin, a.systemSettings))
	mux.HandleFunc("POST /v1/staff/{id}/passkey-enrollments", a.staff(rolesAdmin, a.createEnrollment))
	mux.HandleFunc("GET /v1/staff/{id}/passkeys", a.staff(rolesAnyone, a.listPasskeys))
	mux.HandleFunc("POST /v1/staff/{id}/passkeys/{cred}/revoke", a.staff(rolesAnyone, a.revokePasskey))

	// Hardware attestation of inference (attest.go).
	a.attestRoutes(mux)

	// Treasury admin controls from the dashboard (treasury_admin.go).
	a.treasuryRoutes(mux)

	// Internal (intake agent, gateway).
	mux.HandleFunc("POST /internal/applications/{id}/facts", a.internal(h(a.saveDraftFacts)))
	mux.HandleFunc("GET /internal/approvals/pending", a.internal(h(a.pendingApprovals)))
	mux.HandleFunc("POST /internal/delegation-status", a.internal(h(a.delegationStatus)))
	mux.HandleFunc("POST /internal/payout-context", a.internal(h(a.payoutContext)))
	mux.HandleFunc("GET /internal/payouts/chain-recipient", a.internal(h(a.chainRecipient)))
	mux.HandleFunc("POST /internal/notify-recipient", a.internal(h(a.notifyRecipient)))
	mux.HandleFunc("POST /internal/payouts/reserve", a.payoutWrite(h(a.reservePayout)))
	mux.HandleFunc("POST /internal/payouts/{id}/complete", a.payoutWrite(h(a.completePayout)))
	// Asynchronous (mobile money) payout rails: see mobile.go and migration 0007.
	mux.HandleFunc("GET /internal/payouts/mobile-recipient", a.internal(h(a.mobileRecipient)))
	mux.HandleFunc("POST /internal/payouts/{id}/provider/begin", a.payoutWrite(h(a.providerBegin)))
	mux.HandleFunc("POST /internal/payouts/{id}/provider/update", a.payoutWrite(h(a.providerUpdate)))
	mux.HandleFunc("GET /internal/payouts/provider-open", a.internal(h(a.providerOpen)))
	mux.HandleFunc("GET /internal/payouts/provider-lookup", a.internal(h(a.providerLookup)))
	mux.HandleFunc("GET /internal/payouts/daily-total", a.internal(h(a.dailyTotal)))
	mux.HandleFunc("POST /internal/agent-actions", a.internal(h(a.recordAgentAction)))
	return mux
}

// checkPayoutToken refuses to start outside development without PAYOUT_TOKEN. The internal token is held by the
// log, the API, the gateway, the anchor, chainsync and the agents' tooling; with only that one, a leak from any of
// them could mark a payout sent or failed, fake a provider's confirmation, or record a donation. PAYOUT_TOKEN is
// the separate credential for the right to change payout state, held by the API and the gateway only.
func checkPayoutToken(dev bool, token string) error {
	if !dev && token == "" {
		return errors.New("PAYOUT_TOKEN must be set (or PAYOUT_TOKEN_SECRET_ID with Secrets Manager): the right to change payout state must not be the internal token shared by every internal service. For local development set GLASSBOX_DEV_KEYS=1")
	}
	return nil
}

// donationModeFromEnv reads DONATION_MODE. "demo" lets anyone record a donation, which inflates the pool every
// payout is checked against, so outside development it is refused rather than logged.
func donationModeFromEnv(mode string, dev bool) (demo bool, err error) {
	switch strings.TrimSpace(mode) {
	case "", "verified":
		return false, nil
	case "demo":
		if !dev {
			return false, errors.New("DONATION_MODE=demo lets anyone record a donation, so the pool means nothing: it is for development only (GLASSBOX_DEV_KEYS=1). Use verified")
		}
		return true, nil
	default:
		return false, fmt.Errorf("DONATION_MODE must be verified or demo, not %q", strings.TrimSpace(mode))
	}
}
