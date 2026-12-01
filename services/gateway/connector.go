package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/secrets"
)

// PayRequest is what a payout connector receives. Every field is established by the gateway: the
// approval was verified against the rules key, the case and amount are the approval's, and the
// delegation id is the one the token was issued under. None of it comes from the agent's tool
// arguments. The connector resolves where the money goes from its own records.
type PayRequest struct {
	CaseID              string
	AmountUSD           float64
	RecipientCommitment string
	IdempotencyKey      string
	Approval            lib.Approval // verified by the gateway
	DelegationID        string
}

// PayoutConnector moves money on one rail. ME Network is the first implementation; mobile money
// and other chains add a connector without touching the gateway.
type PayoutConnector interface {
	Rail() string
	Pay(ctx context.Context, req PayRequest) (txRef string, err error)
}

// SimulatedConnector is the local-development rail. It moves nothing, and its references say so.
type SimulatedConnector struct{}

func (SimulatedConnector) Rail() string { return "simulated" }

func (SimulatedConnector) Pay(_ context.Context, req PayRequest) (string, error) {
	h := lib.SHA256Hex([]byte(req.IdempotencyKey + req.RecipientCommitment))
	return "SIM-" + h[7:23], nil
}

// executor is the part of chain.Client the connector uses: send a message, and ask the chain
// (smart query and event search) whether a payout already exists.
type executor interface {
	chain.ChainQuerier
	Address() string
}

// MEConnector pays through the glassbox-treasury contract on ME Network. The transaction is
// signed by the agent's own chain account: the treasury requires the sender to equal the agent
// address registered in the delegation on chain (registered out of band, see chainctl).
type MEConnector struct {
	Chain    executor
	Contract string // treasury contract address
	APIURL   string // case API base URL
	Token    string // INTERNAL_TOKEN for the API
	// TokenSource, when set, supplies the token instead of Token and lets it rotate.
	TokenSource *secrets.Source
	HTTP        *http.Client
}

// Errors the case API reports when the recipient's ME ID check fails just before paying. They are
// distinct so the payout is recorded as failed with a reason a person can read and act on, rather
// than as a generic transport error.
var (
	// ErrIdentityRefused: the address has no ME ID, it is not active, or its KYC level is too low.
	ErrIdentityRefused = errors.New("the recipient's ME ID check failed")
	// ErrIdentityUnavailable: the ME ID lookup could not be made, so the payout was not allowed.
	ErrIdentityUnavailable = errors.New("the recipient's ME ID could not be checked")
)

func (MEConnector) Rail() string { return "me-treasury" }

// chainRecipient is the API's answer for a case that has a payout address.
type chainRecipient struct {
	Recipient string `json:"recipient"`
	Salt      string `json:"salt"` // base64 of the raw salt
}

func (c MEConnector) recipient(ctx context.Context, caseID string) (string, []byte, error) {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	send := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.APIURL, "/")+"/internal/payouts/chain-recipient?case_id="+url.QueryEscape(caseID), nil)
		if err != nil {
			return nil, err
		}
		tok := c.Token
		if c.TokenSource != nil {
			tok = c.TokenSource.Value()
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return hc.Do(req)
	}
	resp, err := send()
	if err == nil && resp.StatusCode == http.StatusUnauthorized && c.TokenSource != nil && c.TokenSource.RefreshOnFailure(ctx) {
		resp.Body.Close()
		resp, err = send()
	}
	if err != nil {
		return "", nil, fmt.Errorf("case API unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var apiErr struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(body, &apiErr)
	switch {
	case apiErr.Code == "me_id_refused":
		return "", nil, fmt.Errorf("%w: %s", ErrIdentityRefused, apiErr.Error)
	case apiErr.Code == "me_id_unavailable":
		return "", nil, fmt.Errorf("%w: %s", ErrIdentityUnavailable, apiErr.Error)
	case resp.StatusCode == http.StatusNotFound:
		return "", nil, errors.New("the case API has no chain payout address for this case")
	case resp.StatusCode != http.StatusOK:
		return "", nil, fmt.Errorf("case API returned %d for the payout recipient", resp.StatusCode)
	}
	var cr chainRecipient
	if err := json.Unmarshal(body, &cr); err != nil || cr.Recipient == "" {
		return "", nil, errors.New("case API sent an unreadable payout recipient")
	}
	salt, err := base64.StdEncoding.DecodeString(cr.Salt)
	if err != nil || len(salt) == 0 {
		return "", nil, errors.New("case API sent an unreadable salt")
	}
	return cr.Recipient, salt, nil
}

// Pay reveals the recipient and salt behind the approval's commitment and pays through the
// treasury. It returns a transaction hash only for a transaction the chain reports included and
// successful (ours, or the original one when the case was already paid with the same recipient and
// amount); every other outcome is an error and returns no reference. A case the chain shows paid
// differently is chain.ErrPayoutMismatch and is never submitted again.
func (c MEConnector) Pay(ctx context.Context, req PayRequest) (string, error) {
	if c.Chain == nil || c.Contract == "" || c.APIURL == "" {
		return "", errors.New("ME connector is not configured")
	}
	ap := req.Approval
	if ap.CaseID == "" || ap.CaseID != req.CaseID || req.DelegationID == "" {
		return "", errors.New("ME connector needs the verified approval and the delegation id")
	}
	recipient, salt, err := c.recipient(ctx, ap.CaseID)
	if err != nil {
		return "", err
	}
	// The treasury will recompute this; checking first saves a failed transaction and its fee.
	sum := sha256.New()
	sum.Write(salt)
	sum.Write([]byte(recipient))
	sum.Write([]byte(ap.CaseID))
	if "sha256:"+hex.EncodeToString(sum.Sum(nil)) != ap.RecipientCommitment {
		return "", errors.New("the payout address on file does not match the approval's recipient commitment")
	}
	// PayCase asks the treasury whether the case is already paid before submitting, and again
	// after any submission error: a transaction that was only slow to confirm is adopted on the
	// retry instead of being sent twice (the treasury pays a case at most once, so a blind retry
	// would fail on chain and leave the payout row failed although the money moved).
	res, err := chain.PayCase(ctx, c.Chain, c.Contract, ap, recipient, salt, req.DelegationID)
	if err != nil {
		return "", err
	}
	if res.TxUnknown {
		// The case is paid on chain (the treasury's own record says so) but the transaction cannot be
		// found by event search. The reference points at the contract's record, which anyone can query.
		return "contract-record:" + c.Contract + "/" + ap.CaseID, nil
	}
	return res.TxRef, nil
}

// meConnectorFromEnv builds the ME connector. Every variable is required and none has a default,
// because every one of them depends on the chain. The error names the variable and never repeats
// a value: ME_AGENT_KEY_HEX is a private key.
func meConnectorFromEnv(getenv func(string) string, apiURL, internalToken string) (MEConnector, error) {
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("PAYOUT_RAIL=me requires %s (no default: it depends on the chain)", name)
		}
		return v, nil
	}
	var v struct{ rest, id, prefix, denom, fee, gas, contract string }
	for _, f := range []struct {
		name string
		dst  *string
	}{{"ME_REST_URL", &v.rest}, {"ME_CHAIN_ID", &v.id}, {"ME_BECH32_PREFIX", &v.prefix}, {"ME_FEE_DENOM", &v.denom},
		{"ME_FEE_AMOUNT", &v.fee}, {"ME_GAS_LIMIT", &v.gas}, {"ME_TREASURY_CONTRACT", &v.contract}} {
		s, err := need(f.name)
		if err != nil {
			return MEConnector{}, err
		}
		*f.dst = s
	}
	if internalToken == "" {
		return MEConnector{}, errors.New("PAYOUT_RAIL=me requires INTERNAL_TOKEN (the connector reads the payout recipient from the case API)")
	}
	gas, err := strconv.ParseUint(v.gas, 10, 64)
	if err != nil || gas == 0 {
		return MEConnector{}, errors.New("ME_GAS_LIMIT must be a positive integer")
	}
	ks, err := chain.KeyFromEnv(getenv, "ME_AGENT_KMS_KEY", "ME_AGENT_KEY_HEX")
	if err != nil {
		return MEConnector{}, err
	}
	cfg := chain.Config{RESTURL: v.rest, ChainID: v.id, Bech32Prefix: v.prefix, FeeDenom: v.denom, FeeAmount: v.fee, GasLimit: gas}
	ks.Apply(&cfg)
	cl, err := chain.NewClient(cfg)
	if err != nil {
		return MEConnector{}, fmt.Errorf("ME chain configuration: %w", err)
	}
	return MEConnector{Chain: cl, Contract: v.contract, APIURL: apiURL, Token: internalToken}, nil
}
