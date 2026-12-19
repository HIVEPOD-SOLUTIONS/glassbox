package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/lib"
	"glassbox/lib/cache"
	"glassbox/lib/events"
	"glassbox/lib/secrets"
)

// App holds the API service's dependencies. One deployment serves one charity; every statement
// runs in a transaction that sets app.charity_id so row-level security applies.
type App struct {
	db             *pgxpool.Pool
	charityID      string
	charityDID     string
	vault          *Vault
	evidence       evidenceObjects // where new proof-of-need files go; nil means the database (evidence_store.go)
	evidencePrefix string
	notifier       *notifier // email, text and push for every role (notify.go); its channels are only what is configured, never what anyone wants
	ledger         *lib.LogClient
	apiKey         *lib.Signer     // donation and appeal records
	rulesKey       *lib.Signer     // decisions and payout approvals
	charityKey     *lib.Signer     // delegations; also the Biscuit root key
	internalSrc    *secrets.Source // INTERNAL_TOKEN, rotating when it comes from Secrets Manager
	staffSrc       *secrets.Source // STAFF_TOKEN
	donationSrc    *secrets.Source // DONATION_TOKEN (optional): when set, the only bearer that may record a gift, instead of the internal token
	meID           *MEIDChecker    // nil unless ME_ID_REQUIRED=1
	meLookup       *MEIDChecker    // nil unless ME_REST_URL is set: shows ME ID status even when not required
	meCache        meIDCache       // recent ME ID lookups, so staff lists do not re-ask the Hub
	giftWallets    *giftWallets    // nil unless GIFT_WALLETS=1: one-time deposit addresses for donors without a wallet (gift_wallet.go)
	ramp           *ramp           // nil unless RAMP_MODE is float or provider: converting mobile money and MEC for a donor wallet (ramp.go)
	donors         *donors         // nil unless DONOR_ACCOUNTS=1: donor profiles, each with a wallet the donor pays from (donor_auth.go)
	chainVerify    *chainVerifier  // nil unless ME_REST_URL and ME_TREASURY_CONTRACT are set: completing an ME payout is checked on chain
	dev            bool            // GLASSBOX_DEV_KEYS=1: development, where the simulated rail and unverified ME settlement are allowed
	payoutToken    string          // PAYOUT_TOKEN: when set, the endpoints that change payout state need it, not the internal token
	donationDemo   bool            // DONATION_MODE=demo: anyone may record a donation (development and demos only)
	approvalTT     time.Duration
	// The signing domain of the approvals this API issues on a chain rail (ME_CHAIN_ID and
	// ME_TREASURY_CONTRACT): the treasury contract refuses an approval that does not carry its own. Both
	// empty with no chain (the simulated rail).
	approvalChainID, approvalTreasury string
	specsDir                          string
	authCfg                           staffAuthConfig // STAFF_AUTH and session settings (staffauth.go)
	pk                                *passkeys       // nil when STAFF_AUTH=token
	attest                            attestState     // trust root for hardware attestation (attest.go)
	tadmin                            *treasuryAdmin  // nil unless ME_TREASURY_CONTRACT is set (treasury_admin.go)
	events                            *events.Client  // optional NATS notifications (NATS_ENABLED=1); nil or disabled otherwise. Never an input to a decision
	resolve                           resolveSettings // waiting periods for resolving a stuck payout (payout_resolution.go)
	cache                             *cache.Client   // optional Valkey (VALKEY_ENABLED=1); nil or disabled otherwise. Never a source of truth

	schemaMu sync.Mutex
	schemas  map[string]map[string]any
}

type Staff struct {
	ID         string `json:"id"`
	Name       string `json:"display_name"`
	Role       string `json:"role"`
	SigningDID string `json:"signing_did"`
	// Via is how this request signed in: "session" for a passkey session, "token" for the shared staff token plus an
	// X-Staff-Id header (which proves nobody's identity: whoever holds the token can claim any staff member).
	Via string `json:"-"`
}

// ---- errors and handler plumbing ----

type httpErr struct {
	code int
	msg  string
	// errCode, when set, is sent as "code" beside "error" so a machine caller (the gateway) can tell
	// this refusal from others.
	errCode string
}

func (e httpErr) Error() string { return e.msg }

func fail(code int, format string, args ...any) error {
	return httpErr{code: code, msg: fmt.Sprintf(format, args...)}
}

// h adapts an error-returning handler.
func h(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := fn(w, r)
		if err == nil {
			return
		}
		var he httpErr
		switch {
		case errors.As(err, &he):
			if he.errCode != "" {
				lib.WriteJSON(w, he.code, map[string]string{"error": he.msg, "code": he.errCode})
				return
			}
			lib.WriteError(w, he.code, he.msg)
		case errors.Is(err, pgx.ErrNoRows):
			lib.WriteError(w, http.StatusNotFound, "not found")
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			lib.WriteError(w, http.StatusInternalServerError, "internal error")
		}
	}
}

func (a *App) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.charity_id', $1, true)`, a.charityID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ---- authentication ----

// internal guards service-to-service endpoints (mTLS in production).
func (a *App) internal(next http.HandlerFunc) http.HandlerFunc {
	return lib.BearerAuthSource(a.internalSrc, next)
}

// staff authenticates a charity staff member and checks the role. Depending on STAFF_AUTH that is
// a passkey session (X-Staff-Session) or the shared token plus X-Staff-Id; see authenticateStaff.
func (a *App) staff(roles []string, next func(w http.ResponseWriter, r *http.Request, s Staff) error) http.HandlerFunc {
	return h(func(w http.ResponseWriter, r *http.Request) error {
		s, err := a.authenticateStaff(r)
		if err != nil {
			return err
		}
		if len(roles) > 0 {
			ok := false
			for _, ro := range roles {
				ok = ok || ro == s.Role
			}
			if !ok {
				return fail(http.StatusForbidden, "role %q may not do this", s.Role)
			}
		}
		return next(w, r, s)
	})
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func newToken(prefix string) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// applicant authenticates the person who made an application by its access token.
func (a *App) applicantOwns(r *http.Request, tx pgx.Tx, appID string) error {
	tok := r.Header.Get("X-Access-Token")
	var want *string
	if err := tx.QueryRow(r.Context(), `SELECT access_token_hash FROM applications WHERE id=$1`, appID).Scan(&want); err != nil {
		return err
	}
	if tok == "" || want == nil || hashToken(tok) != *want {
		return fail(http.StatusUnauthorized, "missing or wrong X-Access-Token")
	}
	return nil
}

// ---- ledger helper ----

// record signs and appends a log record, returning its index and leaf hash.
func (a *App) record(ctx context.Context, signer *lib.Signer, typ, subject string, body map[string]any, prev string) (uint64, string, error) {
	rec := lib.NewRecord(typ, a.charityDID, subject, body)
	rec.Prev = prev
	if err := rec.Sign(signer); err != nil {
		return 0, "", err
	}
	res, err := a.ledger.Append(ctx, rec)
	if err != nil {
		return 0, "", fmt.Errorf("append %s: %w", typ, err)
	}
	return res.Index, res.LeafHash, nil
}

// ---- specs ----

var schemaName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// factsSchema loads specs/facts/<name>.json, where name is the base of a rule's facts_schema.
func (a *App) factsSchema(ref string) (map[string]any, error) {
	name := strings.TrimSuffix(filepath.Base(ref), ".json")
	if !schemaName.MatchString(name) {
		return nil, fmt.Errorf("bad facts_schema %q", ref)
	}
	a.schemaMu.Lock()
	defer a.schemaMu.Unlock()
	if s, ok := a.schemas[name]; ok {
		return s, nil
	}
	raw, err := os.ReadFile(filepath.Join(a.specsDir, "facts", name+".json"))
	if err != nil {
		return nil, fmt.Errorf("facts schema %q not found", ref)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	if a.schemas == nil {
		a.schemas = map[string]map[string]any{}
	}
	a.schemas[name] = s
	return s, nil
}
