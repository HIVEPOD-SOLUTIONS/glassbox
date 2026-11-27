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
	"time"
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
		if getenv("ME_ID_MIN_KYC") != "" {
			return nil, errors.New("ME_ID_MIN_KYC is set but ME_ID_REQUIRED is not 1: refusing to ignore it (the ME ID check would silently be off)")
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
	return c, nil
}

// Check returns nil if address has an active ME ID of at least the minimum KYC level, else a
// *meIDError. The error text is for the applicant: plain language, no internals.
func (c *MEIDChecker) Check(ctx context.Context, address string) error {
	if c == nil {
		return nil
	}
	unavailable := &meIDError{meIDUnavailable, "We could not check this address's ME ID right now, so it cannot be accepted yet. Please try again later."}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.RESTURL+"/metaearth/did/did?address="+url.QueryEscape(address), nil)
	if err != nil {
		return unavailable
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 8 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return unavailable
	}
	noID := &meIDError{meIDRefused, "This address has no ME ID. Create and verify your ME ID first, then enter the address again."}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return noID
	case resp.StatusCode != http.StatusOK:
		return unavailable
	}
	var out struct {
		Info *struct {
			DID      string `json:"did"`
			Address  string `json:"address"`
			Status   string `json:"status"`
			KYCLevel string `json:"kycLevel"`
		} `json:"info"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return unavailable
	}
	if out.Info == nil || out.Info.DID == "" {
		return noID
	}
	if out.Info.Address != address {
		// An answer about some other address is never evidence about this one.
		return unavailable
	}
	if out.Info.Status != meIDStatusActive {
		return &meIDError{meIDRefused, "The ME ID for this address is not active, so it cannot receive a payout. Check its status in your ME account."}
	}
	if c.MinKYC != "" {
		rank, ok := ParseKYCLevel(out.Info.KYCLevel)
		if !ok {
			return &meIDError{meIDRefused, "We could not tell what identity verification level the ME ID for this address has, so it cannot be accepted."}
		}
		if rank < c.minRank {
			return &meIDError{meIDRefused, "The ME ID for this address has not completed enough identity verification to receive a payout. Complete your ME identity verification, then enter the address again."}
		}
	}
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
