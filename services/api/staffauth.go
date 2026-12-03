package main

// Staff authentication: which methods are accepted (STAFF_AUTH), passkey sessions, the per-IP
// rate limiter for the ceremony endpoints, and the audit trail. See docs/passkeys.md.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/cache"
)

const (
	authToken   = "token"   // shared STAFF_TOKEN plus X-Staff-Id (the default)
	authPasskey = "passkey" // passkey sessions only
	authBoth    = "both"    // either; for migration and tests
)

// sessionHeader carries the opaque session id from the web app's server to this API.
const sessionHeader = "X-Staff-Session"

// staffAuthConfig is everything the passkey code reads from the environment.
type staffAuthConfig struct {
	mode           string
	sessionIdle    time.Duration
	sessionMax     time.Duration
	enrollmentTTL  time.Duration
	challengeTTL   time.Duration
	clientIPHeader string
}

type passkeys struct {
	wa      *webauthn.WebAuthn
	limiter *rateLimiter
}

func (a *App) passkeysOn() bool { return a.pk != nil }

// initStaffAuth reads STAFF_AUTH and, unless it is "token", the WEBAUTHN_* settings. There are no
// defaults for the relying party id or origins: a wrong value would silently break sign-in, and a
// permissive one would accept ceremonies from the wrong site.
func (a *App) initStaffAuth(getenv func(string) string) error {
	mode := strings.ToLower(strings.TrimSpace(getenv("STAFF_AUTH")))
	if mode == "" {
		mode = authToken
	}
	cfg := staffAuthConfig{
		mode:           mode,
		sessionIdle:    time.Duration(lib.EnvInt("STAFF_SESSION_IDLE_MINUTES", 30)) * time.Minute,
		sessionMax:     time.Duration(lib.EnvInt("STAFF_SESSION_MAX_HOURS", 12)) * time.Hour,
		enrollmentTTL:  time.Duration(lib.EnvInt("STAFF_ENROLLMENT_TTL_HOURS", 24)) * time.Hour,
		challengeTTL:   5 * time.Minute,
		clientIPHeader: strings.TrimSpace(getenv("STAFF_CLIENT_IP_HEADER")),
	}
	a.authCfg = cfg
	switch mode {
	case authToken:
		return nil
	case authPasskey, authBoth:
	default:
		return fmt.Errorf("STAFF_AUTH must be token, passkey or both, not %q", mode)
	}
	rpID := strings.TrimSpace(getenv("WEBAUTHN_RP_ID"))
	var origins []string
	for _, o := range strings.Split(getenv("WEBAUTHN_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	if rpID == "" || len(origins) == 0 {
		return errors.New("STAFF_AUTH=" + mode + " needs WEBAUTHN_RP_ID and WEBAUTHN_ORIGINS (comma list of full origins, for example https://charity.example.org)")
	}
	name := lib.EnvOr("WEBAUTHN_RP_NAME", "Glassbox")
	return a.enablePasskeys(rpID, name, origins, lib.EnvInt("STAFF_RATE_LIMIT_PER_MINUTE", 30))
}

func (a *App) enablePasskeys(rpID, name string, origins []string, perMinute int) error {
	for _, o := range origins {
		if !strings.HasPrefix(o, "https://") && !strings.HasPrefix(o, "http://localhost") && !strings.HasPrefix(o, "http://127.0.0.1") {
			return fmt.Errorf("WEBAUTHN_ORIGINS entry %q must be https (http is allowed only for localhost)", o)
		}
		if strings.HasSuffix(o, "/") {
			return fmt.Errorf("WEBAUTHN_ORIGINS entry %q must not end with a slash", o)
		}
	}
	wa, err := webauthn.New(&webauthn.Config{RPID: rpID, RPDisplayName: name, RPOrigins: origins})
	if err != nil {
		return fmt.Errorf("WebAuthn configuration: %w", err)
	}
	limiter := newRateLimiter(perMinute, time.Minute)
	limiter.shared, limiter.scope = a.cache, "staff-ceremony"
	a.pk = &passkeys{wa: wa, limiter: limiter}
	return nil
}

func (a *App) tokenAuthOn() bool   { return a.authCfg.mode != authPasskey }
func (a *App) sessionAuthOn() bool { return a.authCfg.mode != authToken }

// ---- request authentication ----

// authenticateStaff resolves the caller to a Staff row by whichever method the mode allows. A
// request that carries a session id is judged on that alone; it never falls back to the token.
func (a *App) authenticateStaff(r *http.Request) (Staff, error) {
	if sess := r.Header.Get(sessionHeader); sess != "" {
		if !a.sessionAuthOn() {
			return Staff{}, fail(http.StatusUnauthorized, "passkey sign-in is not enabled")
		}
		return a.staffFromSession(r.Context(), sess)
	}
	if !a.tokenAuthOn() {
		return Staff{}, fail(http.StatusUnauthorized, "sign in with a passkey")
	}
	if a.staffSrc.Value() != "" {
		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !a.staffSrc.Match(got) {
			return Staff{}, fail(http.StatusUnauthorized, "unauthorized")
		}
	}
	id := r.Header.Get("X-Staff-Id")
	if id == "" {
		return Staff{}, fail(http.StatusUnauthorized, "X-Staff-Id header is required")
	}
	var s Staff
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT id, display_name, role, COALESCE(signing_did,'') FROM staff WHERE id=$1`, id).
			Scan(&s.ID, &s.Name, &s.Role, &s.SigningDID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Staff{}, fail(http.StatusUnauthorized, "unknown staff member")
	}
	s.Via = "token"
	return s, err
}

func (a *App) staffFromSession(ctx context.Context, token string) (Staff, error) {
	var s Staff
	err := a.tx(ctx, func(tx pgx.Tx) error {
		var sid string
		err := tx.QueryRow(ctx, `
			SELECT st.id, st.display_name, st.role, COALESCE(st.signing_did,''), ss.id
			FROM staff_sessions ss
			JOIN staff st ON st.id = ss.staff_id
			JOIN staff_credentials c ON c.id = ss.credential_id
			WHERE ss.token_hash = $1 AND ss.revoked_at IS NULL AND ss.expires_at > now()
			  AND ss.last_seen_at > now() - make_interval(secs => $2::double precision)
			  AND c.revoked_at IS NULL AND NOT c.clone_flagged`,
			hashToken(token), a.authCfg.sessionIdle.Seconds()).Scan(&s.ID, &s.Name, &s.Role, &s.SigningDID, &sid)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE staff_sessions SET last_seen_at = now() WHERE id = $1`, sid)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Staff{}, fail(http.StatusUnauthorized, "your session has ended; sign in again")
	}
	s.Via = "session"
	return s, err
}

// newSession opens a session for a staff member who just proved possession of credential credRow.
func (a *App) newSession(ctx context.Context, tx pgx.Tx, staffID, credRow string) (string, time.Time, error) {
	token := newToken("gbs_")
	var exp time.Time
	err := tx.QueryRow(ctx, `INSERT INTO staff_sessions (id, charity_id, token_hash, staff_id, credential_id, expires_at)
		VALUES ($1,$2,$3,$4,$5, now() + make_interval(secs => $6::double precision)) RETURNING expires_at`,
		newToken("ses_"), a.charityID, hashToken(token), staffID, credRow, a.authCfg.sessionMax.Seconds()).Scan(&exp)
	return token, exp, err
}

func revokeSessionsOf(ctx context.Context, tx pgx.Tx, credRow, reason string) error {
	_, err := tx.Exec(ctx, `UPDATE staff_sessions SET revoked_at = now(), revoked_reason = $2 WHERE credential_id = $1 AND revoked_at IS NULL`, credRow, reason)
	return err
}

// audit records an authentication event. staffID and actor may be empty.
func (a *App) audit(ctx context.Context, tx pgx.Tx, kind, staffID, actor, credRow, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO staff_auth_events (id, charity_id, kind, staff_id, actor_id, credential_id, detail)
		VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),NULLIF($7,''))`,
		newToken("ev_"), a.charityID, kind, staffID, actor, credRow, detail)
	return err
}

// ---- rate limiting ----

// rateLimiter allows limit events per window for each key. The in-memory count (per replica) always
// applies. With Valkey on, a count shared by every replica applies too, so the limit holds however many
// replicas there are. Both must allow, so Valkey can only make the limiter stricter, and when it is off
// or down the limiter is exactly the in-memory one.
type rateLimiter struct {
	shared *cache.Client // nil, or a cache that may be disabled
	scope  string        // names this limiter's counters in the shared cache

	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string][]time.Time
	now    func() time.Time
	sweep  time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, hits: map[string][]time.Time{}, now: time.Now}
}

func (l *rateLimiter) allow(key string) bool {
	if !l.allowLocal(key) {
		return false
	}
	if l.shared.Active() {
		n, err := l.shared.Hit(context.Background(), l.scope, key, l.window)
		if err == nil && n > int64(l.limit) {
			return false
		}
	}
	return true
}

func (l *rateLimiter) allowLocal(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.sweep) > l.window {
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > l.window {
				delete(l.hits, k)
			}
		}
		l.sweep = now
	}
	keep := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.limit {
		l.hits[key] = keep
		return false
	}
	l.hits[key] = append(keep, now)
	return true
}

// clientIP is the caller's address. Behind the web app's server every request comes from that one
// host, so STAFF_CLIENT_IP_HEADER can name a header (set by a proxy you trust, and overwritten
// by it) that carries the browser's address instead.
func (a *App) clientIP(r *http.Request) string {
	if h := a.authCfg.clientIPHeader; h != "" {
		if v := strings.TrimSpace(strings.Split(r.Header.Get(h), ",")[0]); v != "" {
			return v
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ceremony wraps a passkey endpoint that anyone can reach: it is off unless passkeys are enabled,
// and limited per client address.
func (a *App) ceremony(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return h(func(w http.ResponseWriter, r *http.Request) error {
		if !a.passkeysOn() {
			return fail(http.StatusNotFound, "passkey sign-in is not enabled")
		}
		if !a.pk.limiter.allow(a.clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			return fail(http.StatusTooManyRequests, "too many attempts; wait a minute and try again")
		}
		return fn(w, r)
	})
}

// ---- small endpoints ----

// authConfig tells the sign-in page which forms to offer. Public.
func (a *App) authConfig(w http.ResponseWriter, _ *http.Request) error {
	lib.WriteJSON(w, http.StatusOK, map[string]any{"mode": a.authCfg.mode, "passkey": a.sessionAuthOn(), "token": a.tokenAuthOn()})
	return nil
}

// sessionLogout ends the session whose id the caller holds. Idempotent, and it needs no other
// credential: holding the id is the proof.
func (a *App) sessionLogout(w http.ResponseWriter, r *http.Request) error {
	if tok := r.Header.Get(sessionHeader); tok != "" && a.sessionAuthOn() {
		err := a.tx(r.Context(), func(tx pgx.Tx) error {
			var staffID, credRow string
			err := tx.QueryRow(r.Context(), `UPDATE staff_sessions SET revoked_at = now(), revoked_reason = 'logout'
				WHERE token_hash = $1 AND revoked_at IS NULL RETURNING staff_id, credential_id`, hashToken(tok)).Scan(&staffID, &credRow)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			} else if err != nil {
				return err
			}
			return a.audit(r.Context(), tx, "logout", staffID, "", credRow, "")
		})
		if err != nil {
			return err
		}
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}
