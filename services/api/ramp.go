package main

// Converting between mobile money and MEC for a donor's wallet (docs/ramp.md).
//
//	top-up    the donor pays mobile money; the charity's RESERVE wallet sends the matching MEC to the donor's wallet.
//	cash-out  the donor's wallet sends MEC to the reserve wallet; the charity pays the matching mobile money.
//
// RAMP_MODE=float is the charity's own swap at a fixed rate (never a market price: test MEC has none). The charity holds a MEC reserve and a float
// of each local currency, both kept to the cent in the database, and takes the other side of every order, within limits. RAMP_MODE=provider hands
// the top-up to a hosted ramp provider instead: the donor is sent to the provider's checkout with their wallet address, the provider delivers MEC
// there, and the balance shows it; nothing is held or trusted from the provider but what the chain shows.
//
// The mobile-money side of float mode goes through a `rampPartner`. The only one built is the sandbox simulator (RAMP_PARTNER=simulated, allowed
// only on a test network, said so on every answer): a real collection and disbursement adapter needs a provider account and is the next piece, not
// something to guess at. Every order is a row that survives a restart, moves one step at a time under a lock, and is finished or refunded by a
// worker; a donor's phone number is sealed and never appears in an event, a log line or a chain transaction.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	rampPoll        = 10 * time.Second
	rampPayWindow   = 15 * time.Minute // how long a top-up waits for the donor to approve on their phone
	rampMaxAttempts = 5
)

var (
	rampLimit  = newRateLimiter(30, time.Hour) // orders a client may start per hour
	e164Phone  = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	decimalRe  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	rampMinorX = map[string]int{"KES": 2, "GHS": 2, "ZMW": 2, "TZS": 2, "NGN": 2, "UGX": 0, "RWF": 0, "XOF": 0, "XAF": 0}
)

// ---- configuration ----

type rampRate struct {
	rate *big.Rat // local units per 1 USD
	text string
	asOf time.Time
}

type ramp struct {
	mode           string // float | provider
	partner        rampPartner
	sandbox        bool
	rates          map[string]rampRate
	maxAge         time.Duration
	buyBps         int64 // what the charity adds when a donor buys MEC (top-up)
	sellBps        int64 // what the charity keeps when a donor sells MEC (cash-out)
	minCents       int64
	maxCents       int64 // per order
	donorDayCents  int64
	globalDayCents int64
	checkoutURL    string // provider mode: hosted checkout, with {address} {usd} {currency}
	sellURL        string // provider mode: the provider's own sell page (a link only)
}

func (a *App) rampOn() bool { return a.ramp != nil && a.donors != nil && a.chainVerify != nil }

// rampFromEnv returns nil unless RAMP_MODE is float or provider. Everything it needs it asks for by name; none of it has a default that moves
// money: rates, their age, the partner and the sandbox acknowledgement are all explicit.
func rampFromEnv(getenv func(string) string, dev bool, d *donors) (*ramp, error) {
	mode := strings.ToLower(strings.TrimSpace(getenv("RAMP_MODE")))
	if mode == "" || mode == "off" {
		return nil, nil
	}
	if mode != "float" && mode != "provider" {
		return nil, fmt.Errorf("RAMP_MODE must be float or provider, not %q", mode)
	}
	if d == nil {
		return nil, errors.New("RAMP_MODE needs donor accounts: set DONOR_ACCOUNTS=1")
	}
	r := &ramp{mode: mode, minCents: 100}
	num := func(name string, def int64) (int64, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return def, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s must be a whole number, not %q", name, v)
		}
		return n, nil
	}
	usd := func(name string, def int64) (int64, error) {
		n, err := num(name, def)
		return n * 100, err
	}
	var err error
	if r.maxCents, err = usd("RAMP_MAX_ORDER_USD", 100); err != nil {
		return nil, err
	}
	if r.donorDayCents, err = usd("RAMP_DONOR_DAILY_USD", 300); err != nil {
		return nil, err
	}
	if r.globalDayCents, err = usd("RAMP_GLOBAL_DAILY_USD", 3000); err != nil {
		return nil, err
	}
	if r.buyBps, err = num("RAMP_BUY_SPREAD_BPS", 0); err != nil {
		return nil, err
	}
	if r.sellBps, err = num("RAMP_SELL_SPREAD_BPS", 0); err != nil {
		return nil, err
	}
	if r.buyBps > 2000 || r.sellBps > 2000 {
		return nil, errors.New("a spread above 2000 basis points (20%) is refused as a typo")
	}
	if r.maxCents < r.minCents {
		return nil, errors.New("RAMP_MAX_ORDER_USD is below the $1 minimum")
	}
	if mode == "provider" {
		r.checkoutURL = strings.TrimSpace(getenv("RAMP_PROVIDER_CHECKOUT_URL"))
		r.sellURL = strings.TrimSpace(getenv("RAMP_PROVIDER_SELL_URL"))
		if err := checkRampURL("RAMP_PROVIDER_CHECKOUT_URL", r.checkoutURL, "{address}"); err != nil {
			return nil, err
		}
		if r.sellURL != "" {
			if err := checkRampURL("RAMP_PROVIDER_SELL_URL", r.sellURL, ""); err != nil {
				return nil, err
			}
		}
		return r, nil
	}
	// float mode
	r.sandbox = strings.TrimSpace(getenv("RAMP_SANDBOX")) == "1"
	switch p := strings.ToLower(strings.TrimSpace(getenv("RAMP_PARTNER"))); p {
	case "simulated":
		if !dev && !r.sandbox {
			return nil, errors.New("RAMP_PARTNER=simulated moves no real mobile money: it is for a test network. Say so with RAMP_SANDBOX=1, or use RAMP_MODE=provider")
		}
		r.sandbox = true
	case "":
		return nil, errors.New("RAMP_MODE=float needs RAMP_PARTNER: simulated (a test network) is the only adapter built; a real mobile-money partner needs its own")
	default:
		return nil, fmt.Errorf("RAMP_PARTNER=%s has no adapter in this build: simulated is the only one (see docs/ramp.md)", p)
	}
	age := strings.TrimSpace(getenv("RAMP_FX_MAX_AGE_HOURS"))
	hours, ok := new(big.Rat).SetString(age)
	if age == "" || !ok || hours.Sign() <= 0 {
		return nil, errors.New("RAMP_FX_MAX_AGE_HOURS is required (no default): the oldest exchange rate an order may use, in hours")
	}
	hf, _ := hours.Float64()
	r.maxAge = time.Duration(hf * float64(time.Hour))
	if r.rates, err = parseRampRates(getenv("RAMP_FX_RATES"), getenv("RAMP_FX_AS_OF")); err != nil {
		return nil, err
	}
	return r, nil
}

func checkRampURL(name, raw, placeholder string) error {
	u, err := url.Parse(raw)
	if err != nil || raw == "" || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		return fmt.Errorf("%s must be an https address (http only for localhost)", name)
	}
	if placeholder != "" && !strings.Contains(raw, placeholder) {
		return fmt.Errorf("%s must contain %s, where the wallet address goes", name, placeholder)
	}
	return nil
}

// parseRampRates reads RAMP_FX_RATES: {"KES":"129.50"} with RAMP_FX_AS_OF, or {"KES":{"rate":"129.50","as_of":"2026-12-01T08:00:00Z"}}. Rates are decimal
// strings, parsed exactly: a JSON number is refused, so no float enters a money calculation.
func parseRampRates(raw, defaultAsOf string) (map[string]rampRate, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) == 0 {
		return nil, errors.New(`RAMP_FX_RATES must be a JSON object of decimal strings, like {"KES":"129.50"}`)
	}
	out := map[string]rampRate{}
	for cur, v := range m {
		cur = strings.ToUpper(cur)
		if _, ok := rampMinorX[cur]; !ok {
			return nil, fmt.Errorf("RAMP_FX_RATES %s: this currency has no configured minor-unit size", cur)
		}
		var rate, asOf string
		v = []byte(strings.TrimSpace(string(v)))
		switch {
		case len(v) > 0 && v[0] == '"':
			if err := json.Unmarshal(v, &rate); err != nil {
				return nil, fmt.Errorf("RAMP_FX_RATES %s: unreadable", cur)
			}
			asOf = defaultAsOf
		case len(v) > 0 && v[0] == '{':
			var o struct {
				Rate string `json:"rate"`
				AsOf string `json:"as_of"`
			}
			if err := json.Unmarshal(v, &o); err != nil {
				return nil, fmt.Errorf("RAMP_FX_RATES %s: want {\"rate\":\"...\",\"as_of\":\"...\"} with strings", cur)
			}
			rate, asOf = o.Rate, o.AsOf
		default:
			return nil, fmt.Errorf("RAMP_FX_RATES %s: a rate must be a decimal string, not a JSON number", cur)
		}
		rate = strings.TrimSpace(rate)
		if !decimalRe.MatchString(rate) {
			return nil, fmt.Errorf("RAMP_FX_RATES %s: %q is not a positive decimal", cur, rate)
		}
		r, _ := new(big.Rat).SetString(rate)
		if r.Sign() <= 0 {
			return nil, fmt.Errorf("RAMP_FX_RATES %s: the rate must be above zero", cur)
		}
		t, err := time.Parse(time.RFC3339, asOf)
		if err != nil {
			return nil, fmt.Errorf("RAMP_FX_RATES %s needs an as_of time (RFC 3339), in the entry or in RAMP_FX_AS_OF", cur)
		}
		if t.After(time.Now().Add(10 * time.Minute)) {
			return nil, fmt.Errorf("RAMP_FX_RATES %s: as_of %s is in the future, which would keep the rate from ever going stale", cur, asOf)
		}
		out[cur] = rampRate{rate: r, text: rate, asOf: t}
	}
	return out, nil
}

// ---- quotes ----

type rampQuote struct {
	Currency  string
	LocalMin  int64 // minor units of the local currency
	Cents     int64 // US cents of MEC
	Units     *big.Int
	Rate      string
	SpreadBps int64
}

// quote prices an order of cents US cents of MEC. A top-up (the donor buys) rounds the local amount UP and adds the buy spread; a cash-out
// (the donor sells) rounds it DOWN and takes the sell spread, so rounding and spread always favour the charity's books, never the donor's
// wallet or the float. The rate must be fresh.
func (r *ramp) quote(kind string, cents int64, cur string, per *big.Int, now time.Time) (*rampQuote, error) {
	cur = strings.ToUpper(strings.TrimSpace(cur))
	e, ok := r.rates[cur]
	if !ok {
		return nil, fail(http.StatusBadRequest, "%s is not offered", cur)
	}
	if now.Sub(e.asOf) > r.maxAge {
		return nil, fail(http.StatusServiceUnavailable, "the exchange rate for %s is out of date: the charity must refresh it before orders can be made", cur)
	}
	if cents < r.minCents || cents > r.maxCents {
		return nil, fail(http.StatusBadRequest, "an order must be between $%d and $%d", r.minCents/100, r.maxCents/100)
	}
	exp := rampMinorX[cur]
	v := new(big.Rat).Mul(new(big.Rat).SetInt64(cents), e.rate)
	v.Mul(v, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)))
	v.Quo(v, big.NewRat(100, 1))
	var spread int64
	n := new(big.Int)
	if kind == "topup" {
		spread = r.buyBps
		v.Mul(v, big.NewRat(10000+spread, 10000))
		n.Quo(v.Num(), v.Denom())
		if new(big.Int).Mul(n, v.Denom()).Cmp(v.Num()) != 0 {
			n.Add(n, big.NewInt(1)) // up
		}
	} else {
		spread = r.sellBps
		v.Mul(v, big.NewRat(10000-spread, 10000))
		n.Quo(v.Num(), v.Denom()) // down
	}
	if !n.IsInt64() || n.Sign() <= 0 {
		return nil, fail(http.StatusBadRequest, "that amount is too small or too large to convert")
	}
	return &rampQuote{Currency: cur, LocalMin: n.Int64(), Cents: cents, Units: new(big.Int).Mul(big.NewInt(cents), per), Rate: e.text, SpreadBps: spread}, nil
}

// money formats minor units: 129500 KES minor (2 digits) is "1,295.00"; UGX has none.
func formatMinor(minor int64, cur string) string {
	exp := rampMinorX[cur]
	s := strconv.FormatInt(minor, 10)
	if exp == 0 {
		return groupDigits(s)
	}
	for len(s) <= exp {
		s = "0" + s
	}
	return groupDigits(s[:len(s)-exp]) + "." + s[len(s)-exp:]
}

func groupDigits(s string) string {
	var out []string
	for len(s) > 3 {
		out = append([]string{s[len(s)-3:]}, out...)
		s = s[:len(s)-3]
	}
	return strings.Join(append([]string{s}, out...), ",")
}

// ---- the mobile-money partner ----

type partnerState string

const (
	partnerPending partnerState = "pending"
	partnerPaid    partnerState = "paid"
	partnerFailed  partnerState = "failed"
)

// rampPartner is the mobile-money network. A collection asks a donor's phone to approve a payment to the charity; a disbursement pays a donor's phone.
// Both are keyed by the order id, so asking twice never pays or collects twice, and both are resolved by asking the partner, never by trusting a
// message it sent.
type rampPartner interface {
	Name() string
	Collect(ctx context.Context, ref, phone, currency string, minor int64) error
	CollectStatus(ctx context.Context, ref string) (partnerState, error)
	Disburse(ctx context.Context, ref, phone, currency string, minor int64) error
	DisburseStatus(ctx context.Context, ref string) (partnerState, error)
}

// simPartner is the sandbox: a pretend mobile-money network whose memory is a table. A collection stays pending until the donor "approves" it
// (Approve, which the page offers as a button on a test network); a number ending 0000 fails to pay, and a disbursement to a number ending
// 9999 fails. Nothing here moves real money.
type simPartner struct{ a *App }

func (simPartner) Name() string { return "simulated" }

func (s simPartner) put(ctx context.Context, ref, kind string) error {
	return s.a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO ramp_sim_requests (ref, charity_id, kind, state) VALUES ($1,$2,$3,'pending') ON CONFLICT (ref) DO NOTHING`, ref, s.a.charityID, kind)
		return err
	})
}

func (s simPartner) state(ctx context.Context, ref string) (partnerState, error) {
	var st string
	err := s.a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state FROM ramp_sim_requests WHERE ref=$1`, ref).Scan(&st)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("the partner has no such request")
	}
	return partnerState(st), err
}

func (s simPartner) Collect(ctx context.Context, ref, _, _ string, _ int64) error {
	return s.put(ctx, ref+":c", "collect")
}
func (s simPartner) CollectStatus(ctx context.Context, ref string) (partnerState, error) {
	return s.state(ctx, ref+":c")
}
func (s simPartner) Disburse(ctx context.Context, ref, phone, _ string, _ int64) error {
	if err := s.put(ctx, ref+":d", "disburse"); err != nil {
		return err
	}
	st := "paid"
	if strings.HasSuffix(phone, "9999") {
		st = "failed"
	}
	return s.a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ramp_sim_requests SET state=$2 WHERE ref=$1 AND state='pending'`, ref+":d", st)
		return err
	})
}
func (s simPartner) DisburseStatus(ctx context.Context, ref string) (partnerState, error) {
	return s.state(ctx, ref+":d")
}

// approve is the donor pressing "approve" on the pretend prompt on their phone.
func (s simPartner) approve(ctx context.Context, ref, phone string) error {
	st := "paid"
	if strings.HasSuffix(phone, "0000") {
		st = "failed"
	}
	return s.a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ramp_sim_requests SET state=$2 WHERE ref=$1 AND state='pending'`, ref+":c", st)
		return err
	})
}
