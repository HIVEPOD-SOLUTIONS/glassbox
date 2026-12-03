package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
)

// ME ID check (identity before paying).
//
// The ME Hub exposes ME ID through a REST query: GET {ME_REST_URL}/metaearth/did/did?address=<me1...>.
// Verified live on 2026-11-27 (read-only), the answer has this shape:
//
//	{"info":{"did":"2611255912050","address":"me1r7ss...","pubkey":"{\"@type\":...}",
//	         "status":"DID_STATUS_ACTIVE","regionId":"me_earth","kycLevel":"KYC_LEVEL_TWO","sub_account":""}}
//
// The check is configuration, off unless ME_ID_REQUIRED=1:
//
//	ME_ID_REGIONS=a,b       only accept ME IDs of these Hub regions (the API checks it; the contract does not)
//	ME_ID_REQUIRED=1        turn the check on (any other value than 1 or 0/empty is a startup error)
//	ME_REST_URL             the ME REST endpoint; required when on, no default
//	ME_ID_MIN_KYC           optional minimum, e.g. KYC_LEVEL_ONE; unset means "an active ME ID is enough"
//
// This is an API-side check. A compromised or modified API could skip it; it is not enforced by the
// treasury contract. It is applied where an address is accepted (application creation and the
// payout-address endpoint) and again, with a fresh lookup, in the internal chain-recipient endpoint
// the gateway calls just before paying, because identity can lapse between approval and payout.
// Every uncertainty fails closed: an unknown or unparsable KYC level, a mismatched address, an
// unreadable answer or an unreachable service is a refusal, never an acceptance.

// meIDStatusActive is the status value of a usable ME ID, as observed live.
const meIDStatusActive = "DID_STATUS_ACTIVE"

// kycLevels maps the KYC_LEVEL_<WORD> names to an order. The names and numbers are the ME Hub's own
// enum (proto/metaearth/did/did.proto in github.com/openmetaearth/me-hub: NONE=0, ONE=1, TWO=2,
// THREE=3, FOUR=4, FIVE=5), not a guess from the one value seen live. Any other name, including
// ZERO, a lowercase name or a level a future Hub adds, fails closed.
var kycLevels = map[string]int{
	"KYC_LEVEL_NONE":  0,
	"KYC_LEVEL_ONE":   1,
	"KYC_LEVEL_TWO":   2,
	"KYC_LEVEL_THREE": 3,
	"KYC_LEVEL_FOUR":  4,
	"KYC_LEVEL_FIVE":  5,
}

// ParseKYCLevel returns the order of a KYC_LEVEL_<WORD> name, or false if it is not a known name.
func ParseKYCLevel(s string) (int, bool) {
	n, ok := kycLevels[s]
	return n, ok
}

// MEIDChecker looks up ME IDs. A nil *MEIDChecker means the check is off.
type MEIDChecker struct {
	RESTURL string
	MinKYC  string // "" = no minimum beyond an active ME ID
	minRank int
	Regions []string // empty = any region; else the ME ID's region must be one of these (lower case)
	HTTP    *http.Client
}

// meIDOutcome says why a check failed.
type meIDOutcome int

const (
	meIDRefused     meIDOutcome = iota // the address does not qualify: a person can fix this
	meIDUnavailable                    // the check could not be made: nothing was accepted
)

type meIDError struct {
	outcome meIDOutcome
	msg     string
}

func (e *meIDError) Error() string { return e.msg }

// MEIDFromEnv builds the checker from configuration. It returns nil (check off) unless
// ME_ID_REQUIRED=1; with it on, every misconfiguration is an error that names the variable.
func MEIDFromEnv(getenv func(string) string) (*MEIDChecker, error) {
	switch strings.TrimSpace(getenv("ME_ID_REQUIRED")) {
	case "", "0":
		for _, k := range []string{"ME_ID_MIN_KYC", "ME_ID_REGIONS"} {
			if getenv(k) != "" {
				return nil, fmt.Errorf("%s is set but ME_ID_REQUIRED is not 1: refusing to ignore it (the ME ID check would silently be off)", k)
			}
		}
		return nil, nil
	case "1":
	default:
		return nil, errors.New("ME_ID_REQUIRED must be 1 or 0 (anything else would silently leave the check off)")
	}
	raw := strings.TrimSpace(getenv("ME_REST_URL"))
	if raw == "" {
		return nil, errors.New("ME_ID_REQUIRED=1 but ME_REST_URL is not set (it has no default)")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("ME_REST_URL must be an http(s) URL")
	}
	c := &MEIDChecker{RESTURL: strings.TrimRight(raw, "/"), HTTP: &http.Client{Timeout: 8 * time.Second}}
	if min := strings.TrimSpace(getenv("ME_ID_MIN_KYC")); min != "" {
		rank, ok := ParseKYCLevel(min)
		if !ok {
			return nil, fmt.Errorf("ME_ID_MIN_KYC %q is not a known level (known: KYC_LEVEL_NONE, KYC_LEVEL_ONE, KYC_LEVEL_TWO, KYC_LEVEL_THREE, KYC_LEVEL_FOUR, KYC_LEVEL_FIVE)", min)
		}
		c.MinKYC, c.minRank = min, rank
	}
	if raw := strings.TrimSpace(getenv("ME_ID_REGIONS")); raw != "" {
		for _, r := range strings.Split(raw, ",") {
			r = strings.ToLower(strings.TrimSpace(r))
			if r == "" {
				return nil, errors.New("ME_ID_REGIONS has an empty entry (a stray comma would leave a region unchecked)")
			}
			c.Regions = append(c.Regions, r)
		}
	}
	return c, nil
}

// MEIDInfo is what the Hub says about an address. It leaves out the DID itself and the public key:
// neither is needed to decide or to show a person where they stand.
type MEIDInfo struct {
	HasID    bool
	Active   bool
	KYCLevel string // the Hub's KYC_LEVEL_<WORD> name, "" when there is no ME ID
	RegionID string // the ME region the ID belongs to (the Hub's regionId, e.g. "me_earth")
	// ViaSubAccount: the address is an ETH-derived sub-account bound to the ME ID, not the main account.
	ViaSubAccount bool
}

var errMEIDUnavailable = &meIDError{meIDUnavailable, "We could not check this address's ME ID right now, so it cannot be accepted yet. Please try again later."}

// isDIDNotFound recognises the Hub's own "this address has no ME ID" answer. Observed live on
// 2026-12-01: an address with no ME ID gets HTTP 500 and
// {"code":2,"message":"codespace did code 111: DID not found","details":[]}, not a 404. Only that
// exact signature counts; any other error body stays "unavailable" so an outage is never read as
// "no ME ID".
func isDIDNotFound(body []byte) bool {
	var e struct {
		Message string `json:"message"`
	}
	return json.Unmarshal(body, &e) == nil && strings.Contains(e.Message, "codespace did code 111") && strings.Contains(e.Message, "DID not found")
}

// isSubAccountNotFound recognises the Hub's "this address is not a bound sub-account" answer,
// observed live on 2026-12-01 as HTTP 500 {"code":13,"message":"failed to get DID by sub-account"}.
// It is also the wording the Meta Earth JS SDK treats as a missing record. Same rule as above: only
// this signature means "none"; anything else is an unavailable lookup.
func isSubAccountNotFound(body []byte) bool {
	var e struct {
		Message string `json:"message"`
	}
	return json.Unmarshal(body, &e) == nil && strings.Contains(e.Message, "failed to get DID by sub-account")
}

// getDID makes one DID query: by main address (/metaearth/did/did) or by ETH-derived sub-account
// (/metaearth/kyc/QuerySubAccountDidResponse), whose answer names the MAIN account in `address`
// and the queried sub-account in `sub_account`. An answer that is not about exactly the address
// asked for is never evidence about it.
func (c *MEIDChecker) getDID(ctx context.Context, address string, bySub bool) (MEIDInfo, error) {
	path, param := "/metaearth/did/did", "address"
	if bySub {
		path, param = "/metaearth/kyc/QuerySubAccountDidResponse", "sub_account"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.RESTURL+path+"?"+param+"="+url.QueryEscape(address), nil)
	if err != nil {
		return MEIDInfo{}, errMEIDUnavailable
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 8 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return MEIDInfo{}, errMEIDUnavailable
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return MEIDInfo{}, errMEIDUnavailable
	}
	notFound := isDIDNotFound(body)
	if bySub {
		// A Hub without the sub-account query (404/501) simply has no sub-accounts.
		notFound = isSubAccountNotFound(body) || resp.StatusCode == http.StatusNotImplemented
	}
	switch {
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode != http.StatusOK && notFound:
		return MEIDInfo{}, nil
	case resp.StatusCode != http.StatusOK:
		return MEIDInfo{}, errMEIDUnavailable
	}
	var out struct {
		Info *struct {
			DID        string `json:"did"`
			Address    string `json:"address"`
			Status     string `json:"status"`
			RegionID   string `json:"regionId"`
			KYCLevel   string `json:"kycLevel"`
			SubAccount string `json:"sub_account"`
		} `json:"info"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return MEIDInfo{}, errMEIDUnavailable
	}
	if out.Info == nil || out.Info.DID == "" {
		return MEIDInfo{}, nil
	}
	if bySub {
		if out.Info.SubAccount != address {
			return MEIDInfo{}, errMEIDUnavailable
		}
	} else if out.Info.Address != address {
		return MEIDInfo{}, errMEIDUnavailable
	}
	return MEIDInfo{HasID: true, Active: out.Info.Status == meIDStatusActive, KYCLevel: out.Info.KYCLevel, RegionID: out.Info.RegionID, ViaSubAccount: bySub}, nil
}

// Lookup asks the Hub about address: first as a main account, and when that has no ME ID, as an
// ETH-derived sub-account bound to someone's ME ID (a wallet made with an ETH-style key shows up
// that way). An address with no ME ID either way is an answer (HasID false), not an error; the only
// error is an unavailable lookup, and it is never to be read as "no ME ID", including when only
// the second query could not be made.
func (c *MEIDChecker) Lookup(ctx context.Context, address string) (MEIDInfo, error) {
	info, err := c.getDID(ctx, address, false)
	if err != nil || info.HasID {
		return info, err
	}
	return c.getDID(ctx, address, true)
}

// Check returns nil if address has an active ME ID of at least the minimum KYC level, else a
// *meIDError. The error text is for the applicant: plain language, no internals.
func (c *MEIDChecker) Check(ctx context.Context, address string) error {
	if c == nil {
		return nil
	}
	info, err := c.Lookup(ctx, address)
	if err != nil {
		return err
	}
	if e := c.judge(info); e != nil { // not `return c.judge(info)`: a nil *meIDError is a non-nil error
		return e
	}
	return nil
}

// judge applies the rule to an answer already in hand, so a caller that has looked an address up
// (to show it) need not ask the Hub a second time to decide.
func (c *MEIDChecker) judge(info MEIDInfo) *meIDError {
	if !info.HasID {
		return &meIDError{meIDRefused, "This address has no ME ID. Create and verify your ME ID first, then enter the address again."}
	}
	if info.ViaSubAccount {
		// The ME ID is real, but the address is an ETH-derived sub-account bound to it. The treasury
		// contract cannot verify a sub-account (the Hub does not let contracts ask), so a payout to one
		// would be refused on chain; refuse it here, early, and say what to do.
		return &meIDError{meIDRefused, "This address is a sub-account linked to an ME ID, and payouts cannot be checked against a sub-account. Please use your main ME address, the one your ME ID was created with."}
	}
	if !info.Active {
		return &meIDError{meIDRefused, "The ME ID for this address is not active, so it cannot receive a payout. Check its status in your ME account."}
	}
	if c.MinKYC != "" {
		rank, ok := ParseKYCLevel(info.KYCLevel)
		if !ok {
			return &meIDError{meIDRefused, "We could not tell what identity verification level the ME ID for this address has, so it cannot be accepted."}
		}
		if rank < c.minRank {
			return &meIDError{meIDRefused, "The ME ID for this address has not completed enough identity verification to receive a payout. Complete your ME identity verification, then enter the address again."}
		}
	}
	if len(c.Regions) > 0 {
		ok := false
		for _, r := range c.Regions {
			if strings.EqualFold(info.RegionID, r) {
				ok = true
			}
		}
		if !ok {
			return &meIDError{meIDRefused, "The ME ID for this address belongs to a region this programme does not serve."}
		}
	}
	return nil
}

// MEIDLookupFromEnv builds the lookup-only client: ME_REST_URL alone is enough to show people
// their ME ID status, whether or not payouts require one. nil when ME_REST_URL is unset.
func MEIDLookupFromEnv(getenv func(string) string) (*MEIDChecker, error) {
	raw := strings.TrimSpace(getenv("ME_REST_URL"))
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("ME_REST_URL must be an http(s) URL")
	}
	return &MEIDChecker{RESTURL: strings.TrimRight(raw, "/"), HTTP: &http.Client{Timeout: 8 * time.Second}}, nil
}

// meIDStatus answers GET /v1/me-id/{address}: where an address stands with ME ID, for the apply
// page and the case page to show before anything is submitted. It is read-only and public (ME IDs
// are public on the chain); it returns the status, level and region, never the DID or key. Only
// me1... addresses are looked up, so this is not a general proxy to the Hub.
func (a *App) meIDStatus(w http.ResponseWriter, r *http.Request) error {
	address := r.PathValue("address")
	if err := validatePayoutAddress(address); err != nil {
		return err
	}
	type reply struct {
		Configured bool   `json:"configured"`
		Required   bool   `json:"required"`
		MinKYC     string `json:"min_kyc,omitempty"`
		HasID      bool   `json:"has_id"`
		Active     bool   `json:"active"`
		KYCLevel   string `json:"kyc_level,omitempty"`
		RegionID   string `json:"region_id,omitempty"`
		SubAccount bool   `json:"via_sub_account,omitempty"`
		Qualifies  bool   `json:"qualifies"`
	}
	if a.meLookup == nil || !strings.HasPrefix(address, "me1") {
		lib.WriteJSON(w, http.StatusOK, reply{Qualifies: a.meID == nil})
		return nil
	}
	info, err := a.meLookup.Lookup(r.Context(), address)
	if err != nil {
		return fail(http.StatusServiceUnavailable, "%s", "We could not check this address's ME ID right now. Please try again later.")
	}
	out := reply{Configured: true, Required: a.meID != nil, HasID: info.HasID, Active: info.Active, KYCLevel: info.KYCLevel, RegionID: info.RegionID, SubAccount: info.ViaSubAccount}
	if a.meID != nil {
		out.MinKYC = a.meID.MinKYC
		out.Qualifies = a.meID.judge(info) == nil
	} else {
		out.Qualifies = true
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// checkPayoutIdentity applies the ME ID check where an applicant supplies an address: a refusal is
// a 400 the applicant can act on, an unavailable lookup is a 503, never an acceptance.
func (a *App) checkPayoutIdentity(ctx context.Context, address string) error {
	err := a.meID.Check(ctx, address)
	var me *meIDError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &me) && me.outcome == meIDRefused:
		return fail(http.StatusBadRequest, "%s", me.msg)
	default:
		return fail(http.StatusServiceUnavailable, "%s", "We could not check this address's ME ID right now, so it cannot be accepted yet. Please try again later.")
	}
}

// checkRecipientIdentity is the second application of the check, in the gateway's pre-payment
// call. The refusal carries a code the gateway turns into a distinct error and a failure reason.
func (a *App) checkRecipientIdentity(ctx context.Context, address string) error {
	err := a.meID.Check(ctx, address)
	var me *meIDError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &me) && me.outcome == meIDRefused:
		return httpErr{code: http.StatusForbidden, msg: "payout refused: " + me.msg, errCode: "me_id_refused"}
	default:
		return httpErr{code: http.StatusServiceUnavailable, msg: "payout paused: the recipient's ME ID could not be checked, so no payment was made", errCode: "me_id_unavailable"}
	}
}

// meIDCache remembers successful lookups briefly, so a staff page that lists many cases does not
// ask the Hub about the same addresses on every refresh. The zero value is ready to use.
type meIDCache struct {
	mu sync.Mutex
	m  map[string]meIDCacheEntry
}

type meIDCacheEntry struct {
	info MEIDInfo
	at   time.Time
}

const (
	meIDCacheTTL  = 60 * time.Second
	meIDCacheSize = 2000
)

func (c *meIDCache) get(addr string, now time.Time) (MEIDInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[addr]
	if !ok || now.Sub(e.at) > meIDCacheTTL {
		return MEIDInfo{}, false
	}
	return e.info, true
}

func (c *meIDCache) put(addr string, info MEIDInfo, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= meIDCacheSize {
		c.m = map[string]meIDCacheEntry{}
	}
	c.m[addr] = meIDCacheEntry{info, now}
}

// walletState is what staff see about a case's payout wallet: where its ME ID stands, never the
// address. state is one of "none" (no ME ID), "inactive", "active", "unknown" (the Hub could not be
// asked in time) or "other_chain" (not a me1... address, so not looked up).
func (a *App) walletState(info MEIDInfo, err error) map[string]any {
	if err != nil {
		return map[string]any{"state": "unknown"}
	}
	out := map[string]any{"state": "none"}
	if info.HasID {
		out["state"] = "inactive"
		if info.Active {
			out["state"] = "active"
		}
		out["kyc_level"], out["region_id"] = info.KYCLevel, info.RegionID
		if info.ViaSubAccount {
			out["via_sub_account"] = true
		}
	}
	if a.meID != nil {
		out["qualifies"] = a.meID.judge(info) == nil
	}
	return out
}

// walletStates looks up the distinct addresses concurrently (at most 8 at a time, 6 seconds in all)
// and returns the state for each. nil when ME ID lookup is not configured.
func (a *App) walletStates(ctx context.Context, addrs []string) map[string]map[string]any {
	if a.meLookup == nil || len(addrs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	out := map[string]map[string]any{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	seen := map[string]bool{}
	for _, addr := range addrs {
		if seen[addr] {
			continue
		}
		seen[addr] = true
		if !strings.HasPrefix(addr, "me1") {
			mu.Lock() // the goroutines below write out too
			out[addr] = map[string]any{"state": "other_chain"}
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(addr string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			now := time.Now()
			info, ok := a.meCache.get(addr, now)
			var err error
			if !ok {
				if info, err = a.meLookup.Lookup(ctx, addr); err == nil {
					a.meCache.put(addr, info, now)
				}
			}
			st := a.walletState(info, err)
			mu.Lock()
			out[addr] = st
			mu.Unlock()
		}(addr)
	}
	wg.Wait()
	return out
}
