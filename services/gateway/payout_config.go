package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/secrets"
)

// Rails that settle asynchronously through MobileRail.
var mobileRails = map[string]bool{"mpesa": true, "mtn-momo": true, "flutterwave": true, "paystack": true, "simulated-async": true}

// railList splits PAYOUT_RAIL, which is one rail or a comma list.
func railList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// isMobileSelection reports whether PAYOUT_RAIL selects any asynchronous rail.
func isMobileSelection(v string) bool {
	for _, r := range railList(v) {
		if mobileRails[r] {
			return true
		}
	}
	return false
}

type railEnv struct {
	ctx    context.Context
	getenv func(string) string
	res    *secrets.Resolver
	rail   string
}

func (e railEnv) plain(name string) (string, error) {
	v := strings.TrimSpace(e.getenv(name))
	if v == "" {
		return "", fmt.Errorf("PAYOUT_RAIL=%s requires %s", e.rail, name)
	}
	return v, nil
}

// secret resolves a credential through lib/secrets (NAME, or NAME_SECRET_ID with Secrets Manager).
func (e railEnv) secret(name string) (*secrets.Source, error) {
	s, err := e.res.Secret(e.ctx, name)
	if err != nil {
		return nil, fmt.Errorf("PAYOUT_RAIL=%s: %w", e.rail, err)
	}
	if s.Value() == "" {
		return nil, fmt.Errorf("PAYOUT_RAIL=%s requires %s (or %s%s with Secrets Manager)", e.rail, name, name, secrets.IDSuffix)
	}
	return s, nil
}

// env reads the sandbox|production switch. There is no default: a missing or unknown value is a
// startup error, so a deployment cannot move real money by accident or by omission.
func (e railEnv) env(name string) (string, error) {
	v, err := e.plain(name)
	if err != nil {
		return "", fmt.Errorf("%w (sandbox or production, no default)", err)
	}
	if v != "sandbox" && v != "production" {
		return "", fmt.Errorf("%s must be sandbox or production, got %q", name, v)
	}
	return v, nil
}

// baseURL is the provider's base URL: the documented one for the environment, or an override (for
// tests and private endpoints). An override must be https, or http to a loopback host.
func (e railEnv) baseURL(overrideVar, sandbox, production, env string) (string, error) {
	o := strings.TrimSpace(e.getenv(overrideVar))
	if o == "" {
		if env == "production" {
			return production, nil
		}
		return sandbox, nil
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%s is not a valid URL", overrideVar)
	}
	loop := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && loop) {
		return "", fmt.Errorf("%s must be https (http is allowed only to localhost)", overrideVar)
	}
	return strings.TrimRight(o, "/"), nil
}

// mobileRailFromEnv builds the asynchronous rail(s) PAYOUT_RAIL selects, or fails naming the first
// missing or invalid variable. No credential is ever included in an error.
func mobileRailFromEnv(ctx context.Context, getenv func(string) string, res *secrets.Resolver, g *Gateway, internal *secrets.Source) (*MobileRail, error) {
	names := railList(getenv("PAYOUT_RAIL"))
	for _, n := range names {
		if !mobileRails[n] {
			return nil, fmt.Errorf("PAYOUT_RAIL=%s cannot be combined with mobile-money rails (%s)", n, strings.Join(names, ","))
		}
	}
	var provs []Provider
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			return nil, fmt.Errorf("PAYOUT_RAIL lists %s twice", n)
		}
		seen[n] = true
		e := railEnv{ctx, getenv, res, n}
		var p Provider
		var err error
		switch n {
		case "mpesa":
			p, err = mpesaFromEnv(e)
		case "mtn-momo":
			p, err = mtnFromEnv(e)
		case "flutterwave":
			p, err = flutterwaveFromEnv(e)
		case "paystack":
			p, err = paystackFromEnv(e)
		case "simulated-async":
			if getenv("GLASSBOX_DEV_KEYS") != "1" {
				return nil, errors.New("PAYOUT_RAIL=simulated-async confirms any reference as paid without moving money: it is for development only (GLASSBOX_DEV_KEYS=1)")
			}
			if len(names) > 1 {
				return nil, errors.New("PAYOUT_RAIL=simulated-async cannot be combined with other rails")
			}
			delay := 1500 * time.Millisecond
			if v := strings.TrimSpace(getenv("SIMULATED_ASYNC_DELAY_MS")); v != "" {
				ms, err := strconv.Atoi(v)
				if err != nil || ms < 0 {
					return nil, errors.New("SIMULATED_ASYNC_DELAY_MS must be a non-negative integer")
				}
				delay = time.Duration(ms) * time.Millisecond
			}
			cb := strings.TrimSpace(getenv("SIMULATED_ASYNC_CALLBACK_URL"))
			if cb == "" {
				addr := lib.EnvOr("GATEWAY_ADDR", ":8082")
				if strings.HasPrefix(addr, ":") {
					addr = "localhost" + addr
				}
				cb = "http://" + addr + "/webhooks/simulated-async"
			}
			p = &SimulatedAsync{Delay: delay, CallbackURL: cb, Secret: internal}
		}
		if err != nil {
			return nil, err
		}
		provs = append(provs, p)
	}
	var routes []Route
	var fx *FX
	var limits map[string]Limit
	if !(len(names) == 1 && names[0] == "simulated-async") {
		raw := strings.TrimSpace(getenv("PAYOUT_ROUTES"))
		if raw == "" {
			return nil, errors.New("PAYOUT_RAIL selects a mobile-money rail, which requires PAYOUT_ROUTES (phone prefix to provider, currency and network; no default)")
		}
		var err error
		if routes, err = parseRoutes(raw); err != nil {
			return nil, err
		}
		used := map[string]bool{}
		needFX := false
		for _, r := range routes {
			if !seen[r.Provider] {
				return nil, fmt.Errorf("PAYOUT_ROUTES sends %s to %s, which PAYOUT_RAIL does not enable", r.Prefix, r.Provider)
			}
			used[r.Provider] = true
			if r.Currency != "USD" {
				needFX = true
			}
		}
		for _, n := range names {
			if !used[n] {
				return nil, fmt.Errorf("PAYOUT_RAIL enables %s but PAYOUT_ROUTES has no route for it", n)
			}
		}
		for i, p := range provs {
			for _, r := range routes {
				if r.Provider == p.Name() {
					if err := p.Supports(r, r.Prefix+"700000000"); err != nil {
						return nil, fmt.Errorf("PAYOUT_ROUTES %s via %s: %v", r.Prefix, provs[i].Name(), err)
					}
				}
			}
		}
		fx = &FX{Rates: map[string]fxEntry{}}
		if needFX {
			rates := strings.TrimSpace(getenv("PAYOUT_FX_RATES"))
			if rates == "" {
				return nil, errors.New("PAYOUT_FX_RATES is required: approvals are in USD and mobile money pays local currency, e.g. {\"KES\":\"129.50\"} with PAYOUT_FX_AS_OF")
			}
			if fx, err = parseFX(rates, strings.TrimSpace(getenv("PAYOUT_FX_AS_OF")), strings.TrimSpace(getenv("PAYOUT_FX_MAX_AGE_HOURS"))); err != nil {
				return nil, err
			}
			for _, r := range routes {
				if _, ok := fx.Rates[r.Currency]; !ok && r.Currency != "USD" {
					return nil, fmt.Errorf("PAYOUT_FX_RATES has no rate for %s (used by route %s)", r.Currency, r.Prefix)
				}
			}
		}
		raw = strings.TrimSpace(getenv("PAYOUT_LIMITS"))
		if raw == "" {
			return nil, errors.New("PAYOUT_LIMITS is required (no default): per provider and currency minimum and maximum, e.g. {\"mpesa:KES\":{\"min\":\"10\",\"max\":\"150000\"}}")
		}
		if limits, err = parseLimits(raw); err != nil {
			return nil, err
		}
		for _, r := range routes {
			if _, ok := limits[r.Provider+":"+r.Currency]; !ok {
				return nil, fmt.Errorf("PAYOUT_LIMITS has no entry for %s:%s", r.Provider, r.Currency)
			}
			if _, ok := minorExp[r.Currency]; !ok {
				return nil, fmt.Errorf("currency %s is not supported by this gateway (no minor-unit size)", r.Currency)
			}
		}
	} else {
		fx, limits = &FX{Rates: map[string]fxEntry{}}, map[string]Limit{}
	}
	m := NewMobileRail(g, provs, routes, fx, limits)
	for _, d := range []struct {
		name string
		dst  *time.Duration
	}{{"PAYOUT_POLL_BASE_SECONDS", &m.pollBase}, {"PAYOUT_POLL_CAP_SECONDS", &m.pollCap}, {"PAYOUT_POLL_SLOW_SECONDS", &m.slowEvery},
		{"PAYOUT_POLL_MAX_AGE_HOURS", &m.maxAge}, {"PAYOUT_NOTFOUND_GRACE_SECONDS", &m.notFoundGrace}} {
		if v := strings.TrimSpace(getenv(d.name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("%s must be a positive integer", d.name)
			}
			if d.name == "PAYOUT_NOTFOUND_GRACE_SECONDS" && n < minNotFoundGraceSecs {
				// For the providers that can be asked by our own reference, "no record of it" after this long
				// means it was never sent, and the payout is failed and may be paid again. Too short, and a request
				// that is merely slow to appear after a timeout would be paid twice.
				return nil, fmt.Errorf("%s must be at least %d seconds", d.name, minNotFoundGraceSecs)
			}
			unit := time.Second
			if strings.HasSuffix(d.name, "HOURS") {
				unit = time.Hour
			}
			*d.dst = time.Duration(n) * unit
		}
	}
	return m, nil
}

// minNotFoundGraceSecs is the shortest PAYOUT_NOTFOUND_GRACE_SECONDS the gateway accepts.
const minNotFoundGraceSecs = 120

func mpesaFromEnv(e railEnv) (Provider, error) {
	p := &MPesa{}
	var err error
	if p.Env, err = e.env("MPESA_ENV"); err != nil {
		return nil, err
	}
	if p.Base, err = e.baseURL("MPESA_BASE_URL", "https://sandbox.safaricom.co.ke", "https://api.safaricom.co.ke", p.Env); err != nil {
		return nil, err
	}
	// Sandbox only: the portal's own encrypted initiator password, for when the sandbox certificate cannot be
	// found. It replaces the initiator password and the certificate; production never accepts it.
	if p.PresetCredential, err = e.res.Optional(e.ctx, "MPESA_SECURITY_CREDENTIAL"); err != nil {
		return nil, err
	}
	preset := p.PresetCredential.Value() != ""
	if preset {
		if p.Env != "sandbox" {
			return nil, errors.New("MPESA_SECURITY_CREDENTIAL is only for MPESA_ENV=sandbox: production encrypts the initiator password with the production certificate (MPESA_CERT_PATH)")
		}
		if strings.TrimSpace(e.getenv("MPESA_CERT_PATH")) != "" || strings.TrimSpace(e.getenv("MPESA_CERT_PEM")) != "" || strings.TrimSpace(e.getenv("MPESA_CERT_PEM_SECRET_ID")) != "" {
			return nil, errors.New("set either MPESA_SECURITY_CREDENTIAL or the certificate (MPESA_CERT_PATH), not both")
		}
		if raw, derr := base64.StdEncoding.DecodeString(p.PresetCredential.Value()); derr != nil || len(raw) < 128 {
			return nil, errors.New("MPESA_SECURITY_CREDENTIAL is not an encrypted credential: copy the whole base64 value the portal's Generate Security Credential tool made")
		}
		log.Printf("gateway: M-Pesa uses MPESA_SECURITY_CREDENTIAL (sandbox only); production uses the certificate")
	}
	needs := []struct {
		name string
		dst  **secrets.Source
	}{{"MPESA_CONSUMER_KEY", &p.ConsumerKey}, {"MPESA_CONSUMER_SECRET", &p.ConsumerSecret}, {"MPESA_CALLBACK_SECRET", &p.CallbackSecret}}
	if !preset {
		needs = append(needs, struct {
			name string
			dst  **secrets.Source
		}{"MPESA_INITIATOR_PASSWORD", &p.InitiatorPass})
	}
	for _, f := range needs {
		if *f.dst, err = e.secret(f.name); err != nil {
			return nil, err
		}
	}
	if p.Shortcode, err = e.plain("MPESA_SHORTCODE"); err != nil {
		return nil, err
	}
	if p.InitiatorName, err = e.plain("MPESA_INITIATOR_NAME"); err != nil {
		return nil, err
	}
	if p.CallbackBase, err = e.plain("MPESA_CALLBACK_BASE_URL"); err != nil {
		return nil, err
	}
	if u, err := url.Parse(p.CallbackBase); err != nil || u.Scheme != "https" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
		return nil, errors.New("MPESA_CALLBACK_BASE_URL must be the gateway's public https URL")
	}
	if len(p.CallbackSecret.Value()) < 24 {
		return nil, errors.New("MPESA_CALLBACK_SECRET must be at least 24 characters (it is the callback URL's secret path segment)")
	}
	if strings.ContainsAny(p.CallbackSecret.Value(), "/?# ") {
		return nil, errors.New("MPESA_CALLBACK_SECRET must not contain / ? # or spaces (it is a URL path segment)")
	}
	var pemText string
	if preset {
		// no certificate: the credential is already encrypted
	} else if path := strings.TrimSpace(e.getenv("MPESA_CERT_PATH")); path != "" {
		b, err := readFile(path)
		if err != nil {
			return nil, errors.New("MPESA_CERT_PATH cannot be read")
		}
		pemText = string(b)
	} else {
		s, err := e.res.Secret(e.ctx, "MPESA_CERT_PEM")
		if err != nil || s.Value() == "" {
			return nil, errors.New("PAYOUT_RAIL=mpesa requires MPESA_CERT_PATH (the Safaricom public certificate) or MPESA_CERT_PEM_SECRET_ID")
		}
		pemText = s.Value()
	}
	if !preset {
		if p.Cert, err = ParseCert(pemText); err != nil {
			return nil, fmt.Errorf("the M-Pesa certificate is unusable: %v", err)
		}
	}
	if p.AllowedNets, err = parseCIDRs(e.getenv("MPESA_CALLBACK_IPS")); err != nil {
		return nil, err
	}
	if p.Env == "production" && len(p.AllowedNets) == 0 {
		// A callback body is believed once its URL secret checks out; in production that is not the only
		// thing standing between the internet and a payout record.
		return nil, errors.New("MPESA_CALLBACK_IPS is required when MPESA_ENV=production (Safaricom's callback source addresses)")
	}
	return p, nil
}

func mtnFromEnv(e railEnv) (Provider, error) {
	p := &MTNMoMo{}
	var err error
	if p.Env, err = e.env("MTN_ENV"); err != nil {
		return nil, err
	}
	if p.TargetEnv, err = e.plain("MTN_TARGET_ENV"); err != nil {
		return nil, err
	}
	if (p.Env == "sandbox") != (p.TargetEnv == "sandbox") {
		return nil, errors.New("MTN_ENV and MTN_TARGET_ENV disagree: sandbox must use target environment \"sandbox\", production must not")
	}
	if p.Base, err = e.baseURL("MTN_BASE_URL", "https://sandbox.momodeveloper.mtn.com", "https://proxy.momoapi.mtn.com", p.Env); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		name string
		dst  **secrets.Source
	}{{"MTN_SUBSCRIPTION_KEY", &p.SubscriptionKey}, {"MTN_API_USER", &p.APIUser}, {"MTN_API_KEY", &p.APIKey}} {
		if *f.dst, err = e.secret(f.name); err != nil {
			return nil, err
		}
	}
	if p.CallbackKey, err = e.res.Optional(e.ctx, "MTN_CALLBACK_KEY"); err != nil {
		return nil, err
	}
	p.CallbackBase = strings.TrimSpace(e.getenv("MTN_CALLBACK_BASE_URL"))
	if p.CallbackBase != "" {
		if len(p.CallbackKey.Value()) < 24 || strings.ContainsAny(p.CallbackKey.Value(), "/?# ") {
			return nil, errors.New("MTN_CALLBACK_KEY must be at least 24 characters without / ? # or spaces when MTN_CALLBACK_BASE_URL is set")
		}
	}
	return p, nil
}

func flutterwaveFromEnv(e railEnv) (Provider, error) {
	p := &Flutterwave{}
	var err error
	if p.Env, err = e.env("FLW_ENV"); err != nil {
		return nil, err
	}
	if p.Base, err = e.baseURL("FLW_BASE_URL", "https://api.flutterwave.com/v3", "https://api.flutterwave.com/v3", p.Env); err != nil {
		return nil, err
	}
	if p.SecretKey, err = e.secret("FLW_SECRET_KEY"); err != nil {
		return nil, err
	}
	if p.WebhookHash, err = e.secret("FLW_WEBHOOK_HASH"); err != nil {
		return nil, err
	}
	// The key says which environment it belongs to; refuse a mismatch with the switch.
	if test := strings.Contains(p.SecretKey.Value(), "_TEST"); test != (p.Env == "sandbox") {
		return nil, errors.New("FLW_ENV and FLW_SECRET_KEY disagree: a test key (FLWSECK_TEST...) needs FLW_ENV=sandbox and a live key needs production")
	}
	return p, nil
}

func paystackFromEnv(e railEnv) (Provider, error) {
	p := &Paystack{}
	var err error
	if p.Env, err = e.env("PAYSTACK_ENV"); err != nil {
		return nil, err
	}
	if p.Base, err = e.baseURL("PAYSTACK_BASE_URL", "https://api.paystack.co", "https://api.paystack.co", p.Env); err != nil {
		return nil, err
	}
	if p.SecretKey, err = e.secret("PAYSTACK_SECRET_KEY"); err != nil {
		return nil, err
	}
	if test := strings.HasPrefix(p.SecretKey.Value(), "sk_test_"); test != (p.Env == "sandbox") {
		return nil, errors.New("PAYSTACK_ENV and PAYSTACK_SECRET_KEY disagree: sk_test_ needs PAYSTACK_ENV=sandbox and sk_live_ needs production")
	}
	return p, nil
}

// parseDailyCap reads PAYOUT_DAILY_CAP_USD (a decimal string of dollars) into cents; empty is no cap.
func parseDailyCap(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	r, ok := parseDecimal(v)
	if !ok || r.Sign() <= 0 {
		return 0, errors.New("PAYOUT_DAILY_CAP_USD must be a positive decimal number of dollars")
	}
	r.Mul(r, newRat(100))
	if !r.IsInt() {
		return 0, errors.New("PAYOUT_DAILY_CAP_USD cannot have fractions of a cent")
	}
	return r.Num().Int64(), nil
}
