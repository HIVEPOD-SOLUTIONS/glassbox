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
)

// App holds the API service's dependencies. One deployment serves one charity; every statement
// runs in a transaction that sets app.charity_id so row-level security applies.
type App struct {
	db         *pgxpool.Pool
	charityID  string
	charityDID string
	vault      *Vault
	ledger     *lib.LogClient
	apiKey     *lib.Signer // donation and appeal records
	rulesKey   *lib.Signer // decisions and payout approvals
	charityKey *lib.Signer // delegations; also the Biscuit root key
	internalTk string
	staffTk    string
	approvalTT time.Duration
	specsDir   string

	schemaMu sync.Mutex
	schemas  map[string]map[string]any
}

type Staff struct {
	ID         string `json:"id"`
	Name       string `json:"display_name"`
	Role       string `json:"role"`
	SigningDID string `json:"signing_did"`
}

// ---- errors and handler plumbing ----

type httpErr struct {
	code int
	msg  string
}

func (e httpErr) Error() string { return e.msg }

func fail(code int, format string, args ...any) error {
	return httpErr{code, fmt.Sprintf(format, args...)}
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
	return lib.BearerAuth(a.internalTk, next)
}

// staff authenticates a charity staff member: bearer STAFF_TOKEN plus X-Staff-Id. This stands in
// for passkey sessions; the role check is what the endpoints rely on.
func (a *App) staff(roles []string, next func(w http.ResponseWriter, r *http.Request, s Staff) error) http.HandlerFunc {
	return lib.BearerAuth(a.staffTk, h(func(w http.ResponseWriter, r *http.Request) error {
		id := r.Header.Get("X-Staff-Id")
		if id == "" {
			return fail(http.StatusUnauthorized, "X-Staff-Id header is required")
		}
		var s Staff
		err := a.tx(r.Context(), func(tx pgx.Tx) error {
			return tx.QueryRow(r.Context(), `SELECT id, display_name, role, COALESCE(signing_did,'') FROM staff WHERE id=$1`, id).
				Scan(&s.ID, &s.Name, &s.Role, &s.SigningDID)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(http.StatusUnauthorized, "unknown staff member")
		} else if err != nil {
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
	}))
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
