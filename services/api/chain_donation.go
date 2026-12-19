package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// Donations in MEC. A donor sends coins to the treasury contract with its Deposit message (any wallet or `chainctl treasury
// deposit`), then gives the transaction hash. The API does not take the donor's word for the amount: it reads that
// transaction from the chain, and records a gift only if the transaction succeeded, carries exactly one glassbox_deposit
// event emitted by this treasury contract, and is in the treasury's own denom for a whole number of cents. The chain
// transaction is then the payment reference (once per hash), and the receipt links to it.

var (
	txHashRe      = regexp.MustCompile(`^[0-9A-Fa-f]{64}$`)
	depositRefRe  = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
	uintDigitsRe  = regexp.MustCompile(`^[0-9]{1,40}$`)
	chainDonLimit = newRateLimiter(30, time.Minute) // lookups per client per minute: each one asks the node twice
)

// treasuryConfig is the part of the contract's `config` answer a donation needs.
type treasuryConfig struct {
	Denom        string `json:"denom"` // the native coin, or the token's symbol
	Cw20         string `json:"cw20"`  // the token contract when the treasury holds a stablecoin; empty for a native treasury
	UnitsPerCent string `json:"units_per_cent"`
}

func (v *chainVerifier) get(ctx context.Context, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.rest+path, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := v.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}

// config reads the treasury's denom and how many of its smallest units make one US cent.
func (v *chainVerifier) config(ctx context.Context) (*treasuryConfig, error) {
	q, _ := json.Marshal(map[string]any{"config": struct{}{}})
	code, body, err := v.get(ctx, "/cosmwasm/wasm/v1/contract/"+url.PathEscape(v.contract)+"/smart/"+base64.URLEncoding.EncodeToString(q))
	if err != nil || code != http.StatusOK {
		return nil, errors.New("the chain did not answer the treasury config query")
	}
	var out struct {
		Data treasuryConfig `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Data.Denom == "" || !uintDigitsRe.MatchString(out.Data.UnitsPerCent) {
		return nil, errors.New("the treasury config answer could not be read")
	}
	return &out.Data, nil
}

type chainDeposit struct {
	Ref, Program string
	Units        *big.Int
	Denom        string
	Cw20         string // the token the deposit was made in; empty for a native deposit
	Height       int64
}

var errTxNotFound = errors.New("transaction not found")

// deposit reads one transaction and returns the treasury deposit it made.
func (v *chainVerifier) deposit(ctx context.Context, hash string) (*chainDeposit, error) {
	code, body, err := v.get(ctx, "/cosmos/tx/v1beta1/txs/"+hash)
	if err != nil {
		return nil, errors.New("the chain did not answer")
	}
	if code == http.StatusNotFound || (code != http.StatusOK && strings.Contains(strings.ToLower(string(body)), "not found")) {
		return nil, errTxNotFound
	}
	if code != http.StatusOK {
		return nil, errors.New("the chain did not answer")
	}
	var tr struct {
		TxResponse struct {
			Height string        `json:"height"`
			Code   uint32        `json:"code"`
			Events []chain.Event `json:"events"`
		} `json:"tx_response"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, errors.New("the chain's answer could not be read")
	}
	if tr.TxResponse.Code != 0 {
		return nil, fail(http.StatusUnprocessableEntity, "that transaction failed on the chain, so it moved no money")
	}
	var found []chainDeposit
	for _, ev := range tr.TxResponse.Events {
		if ev.Type != "wasm-glassbox_deposit" {
			continue
		}
		attr := map[string]string{}
		for _, a := range ev.Attributes {
			if _, seen := attr[a.Key]; !seen {
				attr[a.Key] = a.Value
			}
		}
		// Any contract can emit an event with this name: only the treasury's own counts.
		if attr["_contract_address"] != v.contract {
			continue
		}
		units, ok := new(big.Int).SetString(attr["amount"], 10)
		if !ok || !uintDigitsRe.MatchString(attr["amount"]) || units.Sign() <= 0 {
			return nil, fail(http.StatusUnprocessableEntity, "the deposit's amount could not be read")
		}
		found = append(found, chainDeposit{Ref: attr["donation_ref"], Program: attr["program"], Units: units, Denom: attr["denom"], Cw20: attr["cw20"]})
	}
	switch len(found) {
	case 0:
		return nil, fail(http.StatusUnprocessableEntity, "that transaction made no deposit into this charity's treasury")
	case 1:
		found[0].Height, _ = parseInt64(tr.TxResponse.Height)
		return &found[0], nil
	}
	return nil, fail(http.StatusUnprocessableEntity, "that transaction made more than one deposit; send each gift as its own transaction")
}

func parseInt64(s string) (int64, error) {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok || !n.IsInt64() {
		return 0, errors.New("not a number")
	}
	return n.Int64(), nil
}

// chainDonationInfo is GET /v1/donations/chain: what a donor needs to send a deposit, or that this server takes none.
func (a *App) chainDonationInfo(w http.ResponseWriter, r *http.Request) error {
	if a.chainVerify == nil {
		lib.WriteJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return nil
	}
	cfg, err := a.chainVerify.config(r.Context())
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	// What a browser needs to send the deposit itself from a key the donor holds (web/src/lib/me-wallet.ts): the node's
	// public REST address, the address prefix, and a fee the testnet accepts (its minimum is 10,000 umec for a transaction).
	lib.WriteJSON(w, http.StatusOK, map[string]any{
		"enabled": true, "contract": a.chainVerify.contract, "denom": cfg.Denom, "units_per_cent": cfg.UnitsPerCent,
		"token_contract": cfg.Cw20, "fee_denom": lib.EnvOr("ME_FEE_DENOM", ""), // set when the treasury holds a stablecoin: deposits are the token's Send, and fees are the native coin
		"chain_id": lib.EnvOr("ME_CHAIN_ID", ""), "rest_url": a.chainVerify.rest, "bech32_prefix": lib.EnvOr("ME_BECH32_PREFIX", "me"),
		"fee_amount": lib.EnvOr("ME_FEE_AMOUNT", "10000"), "gas_limit": lib.EnvOr("ME_GAS_LIMIT", "400000"),
		"gift_wallets": a.giftWallets != nil && !a.giftWallets.separateFee(cfg), // a donor with no wallet can be given a one-time deposit address (gift_wallet.go)
	})
	return nil
}

// createChainDonation is POST /v1/donations/chain {"tx_hash": "..."}. Public: the chain, not the caller, is the proof.
func (a *App) createChainDonation(w http.ResponseWriter, r *http.Request) error {
	if a.chainVerify == nil {
		return fail(http.StatusServiceUnavailable, "donations in MEC are not enabled on this server (ME_REST_URL and ME_TREASURY_CONTRACT)")
	}
	if !chainDonLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many lookups: wait a minute and try again")
	}
	var in struct {
		TxHash string `json:"tx_hash"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	hash := strings.ToUpper(strings.TrimSpace(in.TxHash))
	if !txHashRe.MatchString(hash) {
		return fail(http.StatusBadRequest, "tx_hash must be the 64-character transaction hash")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, dup, err := a.recordChainDeposit(ctx, hash)
	if err != nil {
		return err
	}
	if dup {
		lib.WriteJSON(w, http.StatusOK, out)
		return nil
	}
	lib.WriteJSON(w, http.StatusCreated, out)
	return nil
}

// recordChainDeposit reads a transaction from the chain and records the gift it made, only if it really deposited into this
// charity's treasury. The answer carries the tracking token unless the gift was already recorded (dup). The donor's pasted hash
// and the gift wallets' watcher (gift_wallet.go) both come through here, so the chain is the proof either way.
func (a *App) recordChainDeposit(ctx context.Context, hash string) (map[string]any, bool, error) {
	dep, err := a.chainVerify.deposit(ctx, hash)
	switch {
	case errors.Is(err, errTxNotFound):
		return nil, false, fail(http.StatusNotFound, "that transaction is not on the chain (yet): check the hash, and try again in a few seconds")
	case err != nil:
		var he httpErr
		if errors.As(err, &he) {
			return nil, false, err
		}
		return nil, false, fail(http.StatusBadGateway, "%v", err)
	}
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return nil, false, fail(http.StatusBadGateway, "the chain did not answer")
	}
	if dep.Denom != cfg.Denom || dep.Cw20 != cfg.Cw20 {
		return nil, false, fail(http.StatusUnprocessableEntity, "that deposit is not in the treasury's coin")
	}
	per, _ := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	if per.Sign() <= 0 {
		return nil, false, fail(http.StatusBadGateway, "the treasury config could not be read")
	}
	centsBig, rem := new(big.Int).QuoRem(dep.Units, per, new(big.Int))
	if rem.Sign() != 0 {
		return nil, false, fail(http.StatusUnprocessableEntity, "that deposit is not a whole number of US cents (%s %s per cent), so it cannot be recorded as a gift: ask the charity to record it", cfg.UnitsPerCent, cfg.Denom)
	}
	if !centsBig.IsInt64() || float64(centsBig.Int64())/100 > lib.MaxUSD || centsBig.Sign() <= 0 {
		return nil, false, fail(http.StatusUnprocessableEntity, "that deposit's amount is out of range")
	}
	ref := ""
	if depositRefRe.MatchString(dep.Ref) {
		ref = dep.Ref
	}
	amount := float64(centsBig.Int64()) / 100
	id, token, idx, dup, err := a.recordDonation(ctx, donationIn{
		Program: dep.Program, Amount: amount, Currency: poolCurrency, DonorRef: ref, ChainTx: hash, PaymentRef: "me:" + hash,
	})
	if err != nil {
		return nil, false, err
	}
	out := map[string]any{"donation_id": id, "log_index": idx, "amount_usd": fmt.Sprintf("%.2f", amount), "program": dep.Program, "tx_hash": hash}
	if dup {
		out["duplicate"] = true
		return out, true, nil
	}
	out["tracking_token"] = token
	return out, false, nil
}
