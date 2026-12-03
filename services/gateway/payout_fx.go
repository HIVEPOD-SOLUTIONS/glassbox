package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ---- phone numbers and routes ----

var e164 = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

// Route says where a phone-number prefix is paid: which provider, in which currency, on which
// network. It is deployment configuration (PAYOUT_ROUTES); cases carry no country of their own, so
// the recipient's own number decides, and a prefix with no route is refused.
type Route struct {
	Prefix   string `json:"prefix"`   // E.164 prefix, for example "+254"
	Provider string `json:"provider"` // mpesa, mtn-momo, flutterwave, paystack, simulated-async
	Currency string `json:"currency"` // ISO 4217
	Network  string `json:"network"`  // the provider's operator code (Flutterwave account_bank, Paystack bank_code, ...)
}

func parseRoutes(raw string) ([]Route, error) {
	var rs []Route
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rs); err != nil || len(rs) == 0 {
		return nil, errors.New("PAYOUT_ROUTES must be a JSON list like [{\"prefix\":\"+254\",\"provider\":\"mpesa\",\"currency\":\"KES\",\"network\":\"MPESA\"}]")
	}
	seen := map[string]bool{}
	for i := range rs {
		r := &rs[i]
		r.Currency = strings.ToUpper(strings.TrimSpace(r.Currency))
		if !regexp.MustCompile(`^\+[1-9][0-9]{0,5}$`).MatchString(r.Prefix) || r.Provider == "" || len(r.Currency) != 3 {
			return nil, fmt.Errorf("PAYOUT_ROUTES entry %d: prefix (E.164, like +254), provider and a 3-letter currency are required", i+1)
		}
		if seen[r.Prefix] {
			return nil, fmt.Errorf("PAYOUT_ROUTES: prefix %s appears twice", r.Prefix)
		}
		seen[r.Prefix] = true
	}
	return rs, nil
}

// routeFor picks the longest matching prefix.
func routeFor(routes []Route, phone string) (Route, bool) {
	best := Route{}
	for _, r := range routes {
		if strings.HasPrefix(phone, r.Prefix) && len(r.Prefix) > len(best.Prefix) {
			best = r
		}
	}
	return best, best.Prefix != ""
}

// ---- exchange rates ----

// minorExp is the number of minor-unit digits of a currency as this gateway handles it.
var minorExp = map[string]int{"KES": 2, "GHS": 2, "ZMW": 2, "TZS": 2, "NGN": 2, "USD": 2, "EUR": 2, "UGX": 0, "RWF": 0, "XOF": 0, "XAF": 0}

type fxEntry struct {
	Rate *big.Rat // local units per 1 USD
	Text string
	AsOf time.Time
}

// FX holds the configured rates. Every rate is a decimal string parsed exactly; a JSON number is
// refused, so no float ever enters a money calculation.
type FX struct {
	Rates  map[string]fxEntry
	MaxAge time.Duration
}

// parseFX reads PAYOUT_FX_RATES: {"KES":"129.50"} (as_of then comes from defaultAsOf, the
// PAYOUT_FX_AS_OF variable) or {"KES":{"rate":"129.50","as_of":"2026-11-27T08:00:00Z"}}.
func parseFX(raw, defaultAsOf string, maxAgeHours string) (*FX, error) {
	hours, ok := new(big.Rat).SetString(strings.TrimSpace(maxAgeHours))
	if maxAgeHours == "" || !ok || hours.Sign() <= 0 {
		return nil, errors.New("PAYOUT_FX_MAX_AGE_HOURS is required (no default): the oldest exchange rate a payout may use, in hours")
	}
	f, _ := hours.Float64()
	fx := &FX{Rates: map[string]fxEntry{}, MaxAge: time.Duration(f * float64(time.Hour))}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) == 0 {
		return nil, errors.New("PAYOUT_FX_RATES must be a JSON object of decimal strings, like {\"KES\":\"129.50\"}")
	}
	for cur, v := range m {
		var rate, asOf string
		v = []byte(strings.TrimSpace(string(v)))
		switch {
		case len(v) > 0 && v[0] == '"':
			if err := json.Unmarshal(v, &rate); err != nil {
				return nil, fmt.Errorf("PAYOUT_FX_RATES %s: unreadable", cur)
			}
			asOf = defaultAsOf
		case len(v) > 0 && v[0] == '{':
			var o struct {
				Rate string `json:"rate"`
				AsOf string `json:"as_of"`
			}
			dec := json.NewDecoder(strings.NewReader(string(v)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&o); err != nil {
				return nil, fmt.Errorf("PAYOUT_FX_RATES %s: want {\"rate\":\"...\",\"as_of\":\"...\"} with strings", cur)
			}
			rate, asOf = o.Rate, o.AsOf
		default:
			return nil, fmt.Errorf("PAYOUT_FX_RATES %s: a rate must be a decimal string, not a JSON number", cur)
		}
		r, ok := parseDecimal(rate)
		if !ok || r.Sign() <= 0 {
			return nil, fmt.Errorf("PAYOUT_FX_RATES %s: %q is not a positive decimal", cur, rate)
		}
		t, err := time.Parse(time.RFC3339, asOf)
		if err != nil {
			return nil, fmt.Errorf("PAYOUT_FX_RATES %s needs an as_of time (RFC 3339), in the entry or in PAYOUT_FX_AS_OF", cur)
		}
		if t.After(time.Now().Add(10 * time.Minute)) {
			// A rate dated in the future would never go stale (age is now minus as_of), so a typo in the date would
			// freeze the rate for good.
			return nil, fmt.Errorf("PAYOUT_FX_RATES %s: as_of %s is in the future", cur, asOf)
		}
		fx.Rates[strings.ToUpper(cur)] = fxEntry{Rate: r, Text: strings.TrimSpace(rate), AsOf: t}
	}
	return fx, nil
}

var decimalRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

func parseDecimal(s string) (*big.Rat, bool) {
	s = strings.TrimSpace(s)
	if !decimalRE.MatchString(s) {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

var (
	errNoRate    = errors.New("no exchange rate is configured for this currency")
	errStaleRate = errors.New("the exchange rate is older than PAYOUT_FX_MAX_AGE_HOURS")
)

// Convert turns an approved amount in USD cents into the currency's minor units.
//
// Rounding rule: the exact product is rounded DOWN, first to a minor unit and then to a multiple of
// step (the provider's smallest amount, in minor units), so the recipient is never paid more than
// the approved dollars. The rate used is returned so it is stored with the payout.
func (f *FX) Convert(usdCents int64, cur string, step int64, now time.Time) (minor int64, rate string, asOf string, err error) {
	if cur == "USD" {
		return usdCents, "1", "", nil
	}
	e, ok := f.Rates[cur]
	if !ok {
		return 0, "", "", fmt.Errorf("%w (%s)", errNoRate, cur)
	}
	if now.Sub(e.AsOf) > f.MaxAge {
		return 0, "", "", fmt.Errorf("%w (%s, as of %s)", errStaleRate, cur, e.AsOf.UTC().Format(time.RFC3339))
	}
	exp, ok := minorExp[cur]
	if !ok {
		return 0, "", "", fmt.Errorf("currency %s has no configured minor-unit size", cur)
	}
	// local minor = usdCents/100 * rate * 10^exp
	v := new(big.Rat).Mul(new(big.Rat).SetInt64(usdCents), e.Rate)
	v.Mul(v, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)))
	v.Quo(v, big.NewRat(100, 1))
	n := new(big.Int).Quo(v.Num(), v.Denom()) // positive, so Quo truncates toward zero: round down
	if step > 1 {
		n.Sub(n, new(big.Int).Mod(n, big.NewInt(step)))
	}
	if !n.IsInt64() || n.Sign() <= 0 {
		return 0, "", "", errors.New("the converted amount is zero or too large")
	}
	return n.Int64(), e.Text, e.AsOf.UTC().Format(time.RFC3339), nil
}

// ---- per-provider minimum and maximum ----

// Limit is the smallest and largest amount, in the currency's major units, one provider accepts.
type Limit struct{ Min, Max *big.Rat }

// parseLimits reads PAYOUT_LIMITS: {"mpesa:KES":{"min":"10","max":"150000"}}. Limits depend on the
// provider account, so there are no defaults.
func parseLimits(raw string) (map[string]Limit, error) {
	var m map[string]struct {
		Min string `json:"min"`
		Max string `json:"max"`
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, errors.New("PAYOUT_LIMITS must be a JSON object like {\"mpesa:KES\":{\"min\":\"10\",\"max\":\"150000\"}} (decimal strings, major units)")
	}
	out := map[string]Limit{}
	for k, v := range m {
		lo, ok1 := parseDecimal(v.Min)
		hi, ok2 := parseDecimal(v.Max)
		if !ok1 || !ok2 || hi.Cmp(lo) < 0 || lo.Sign() <= 0 {
			return nil, fmt.Errorf("PAYOUT_LIMITS %s: min and max must be positive decimal strings with min <= max", k)
		}
		out[k] = Limit{lo, hi}
	}
	return out, nil
}

// checkLimit refuses an amount outside the provider's limits.
func checkLimit(limits map[string]Limit, provider, cur string, minor int64) error {
	l, ok := limits[provider+":"+cur]
	if !ok {
		return fmt.Errorf("no PAYOUT_LIMITS entry for %s:%s", provider, cur)
	}
	exp := minorExp[cur]
	amt := new(big.Rat).SetFrac(big.NewInt(minor), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil))
	if amt.Cmp(l.Min) < 0 {
		return fmt.Errorf("the amount is below the %s minimum for %s", provider, cur)
	}
	if amt.Cmp(l.Max) > 0 {
		return fmt.Errorf("the amount is above the %s maximum for %s", provider, cur)
	}
	return nil
}

// major formats minor units as a decimal string in major units, exactly.
func major(minor int64, cur string) string {
	exp := minorExp[cur]
	if exp == 0 {
		return fmt.Sprintf("%d", minor)
	}
	p := int64(1)
	for i := 0; i < exp; i++ {
		p *= 10
	}
	return fmt.Sprintf("%d.%0*d", minor/p, exp, minor%p)
}

// minorFromDecimal parses a provider's decimal amount (major units) into minor units; ok is false
// unless it is exactly representable.
func minorFromDecimal(s, cur string) (int64, bool) {
	r, ok := parseDecimal(s)
	if !ok {
		return 0, false
	}
	exp, known := minorExp[cur]
	if !known {
		return 0, false
	}
	r.Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)))
	if !r.IsInt() || !r.Num().IsInt64() {
		return 0, false
	}
	return r.Num().Int64(), true
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func newRat(n int64) *big.Rat { return new(big.Rat).SetInt64(n) }
