package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms"
)

// A donor with no wallet to sign with is given a one-time deposit address (docs/me-testnet.md, "Gift wallets"). The API makes a fresh
// secp256k1 key for the gift and keeps it sealed with the vault, whose AES key is wrapped by KMS (vault.go). It watches the address; when
// the gift arrives it sends everything but the fee into the treasury contract with the gift's donation_ref, and records the gift from that
// chain transaction through the same check a pasted hash gets (recordChainDeposit). The key is used for that one deposit and nothing else.
//
// The server holds the donor's money between the payment and the deposit, which is what the donor entrusts it with. Nothing leaves the wallet
// except into this charity's treasury, and the deposit and the gift are on the chain and the public log. Off unless GIFT_WALLETS=1.
// The watcher is one goroutine: run one API replica while it is on.

const (
	giftWalletTTL      = 7 * 24 * time.Hour
	giftPollEvery      = 10 * time.Second
	maxOpenGiftWallets = 500
	giftMaxAttempts    = 5
)

var giftWalletLimit = newRateLimiter(10, time.Hour) // new addresses per client per hour

// giftWallets is the chain settings a gift wallet needs beyond the verifier's: what to sign with, and what the deposit costs.
type giftWallets struct {
	chainID, prefix, feeAmount string
	feeDenom                   string // the native coin that pays network fees; needed when the treasury's asset is not that coin (a stablecoin)
	sponsor                    feeSponsor
	gas                        uint64
	poll                       time.Duration
	wait                       time.Duration // how long a deposit is waited for in a block before the next pass takes over
}

// giftWalletsFromEnv returns nil unless GIFT_WALLETS=1. It refuses to turn on without the chain settings, or (outside development) without
// a KMS-wrapped vault key: the keys it seals must not sit under a key that lives in the environment.
func giftWalletsFromEnv(getenv func(string) string, cv *chainVerifier, dev bool) (*giftWallets, error) {
	if strings.TrimSpace(getenv("GIFT_WALLETS")) != "1" {
		return nil, nil
	}
	return walletSettings("GIFT_WALLETS", getenv, cv, dev)
}

// walletSettings reads the chain settings a feature that keeps wallet keys needs (flag names it in the errors). The donor accounts use the
// same rule as the gift wallets: no keys without the chain, and outside development none under a vault key that is not KMS-wrapped.
func walletSettings(flag string, getenv func(string) string, cv *chainVerifier, dev bool) (*giftWallets, error) {
	if cv == nil {
		return nil, errors.New(flag + "=1 needs ME_REST_URL and ME_TREASURY_CONTRACT")
	}
	if !dev {
		onKMS, err := kms.Selected(getenv)
		if err != nil {
			return nil, err
		}
		if !onKMS {
			return nil, errors.New(flag + "=1 keeps donors' keys sealed with the vault key, which must be wrapped by KMS (GLASSBOX_KEY_PROVIDER=aws-kms) outside development")
		}
	}
	g := &giftWallets{chainID: strings.TrimSpace(getenv("ME_CHAIN_ID")), prefix: lib.EnvOr("ME_BECH32_PREFIX", "me"), feeAmount: lib.EnvOr("ME_FEE_AMOUNT", "10000"), feeDenom: strings.TrimSpace(getenv("ME_FEE_DENOM")), poll: giftPollEvery, wait: 45 * time.Second}
	if g.chainID == "" {
		return nil, errors.New(flag + "=1 needs ME_CHAIN_ID")
	}
	gas, err := strconv.ParseUint(lib.EnvOr("ME_GAS_LIMIT", "400000"), 10, 64)
	if err != nil || gas == 0 || !uintDigitsRe.MatchString(g.feeAmount) {
		return nil, errors.New("ME_GAS_LIMIT and ME_FEE_AMOUNT must be positive integers")
	}
	g.gas = gas
	if g.sponsor, err = feeSponsorFromEnv(getenv, g.feeAmount); err != nil {
		return nil, err
	}
	return g, nil
}

// newWalletKey makes a secp256k1 key and its address. The caller seals the key and wipes it.
func newWalletKey(g *giftWallets, cv *chainVerifier) (key []byte, addr string, err error) {
	for i := 0; i < 4; i++ {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return nil, "", err
		}
		// NewClient checks it is a valid key and derives the address; the denom only prices a fee, which this does not send.
		if cl, err := g.clientFor(cv, "umec", k); err == nil {
			return k, cl.Address(), nil
		}
	}
	return nil, "", errors.New("could not make a wallet key")
}

func (g *giftWallets) clientFor(cv *chainVerifier, denom string, key []byte) (*chain.Client, error) {
	return chain.NewClient(chain.Config{
		RESTURL: cv.rest, ChainID: g.chainID, Bech32Prefix: g.prefix, FeeDenom: denom, FeeAmount: g.feeAmount, GasLimit: g.gas,
		PrivateKey: key, HTTPClient: cv.hc, PollInterval: time.Second, PollTimeout: g.wait,
	})
}

func (a *App) giftEvent(ctx context.Context, tx pgx.Tx, id, kind, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gift_wallet_events (charity_id, wallet_id, kind, detail) VALUES ($1,$2,$3,$4)`, a.charityID, id, kind, detail)
	return err
}

// ---- creating one ----

// createGiftWallet is POST /v1/donations/wallet {"program", "amount"}: a new address, and what to send to it. Public; the donor is anonymous.
func (a *App) createGiftWallet(w http.ResponseWriter, r *http.Request) error {
	if a.giftWallets == nil || a.chainVerify == nil {
		return fail(http.StatusServiceUnavailable, "one-time deposit addresses are not enabled on this server")
	}
	if !giftWalletLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many new addresses: wait a while and try again")
	}
	var in struct {
		Program string  `json:"program"`
		Amount  float64 `json:"amount"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	c := cents(in.Amount)
	if math.IsNaN(in.Amount) || in.Amount < 0.01 || in.Amount > lib.MaxUSD || math.Abs(in.Amount*100-float64(c)) > 1e-6 {
		return fail(http.StatusBadRequest, "amount must be a number of US dollars with at most two decimals, from 0.01")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	if a.giftWallets.separateFee(cfg) {
		// A one-time address would have to be sent both the token and the native coin for the fee: use a donor account, or deposit with the token's Send.
		return fail(http.StatusConflict, "one-time deposit addresses are not offered while the treasury holds %s: use your account wallet, or deposit with the token's Send", cfg.Denom)
	}
	per, ok := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	if !ok || per.Sign() <= 0 {
		return fail(http.StatusBadGateway, "the treasury config could not be read")
	}
	gift := new(big.Int).Mul(big.NewInt(c), per)
	fee, _ := new(big.Int).SetString(a.giftWallets.feeAmount, 10)
	required := new(big.Int).Add(gift, fee)

	// A key for this gift alone. NewClient checks it is a valid secp256k1 key and derives the address.
	var key []byte
	var addr string
	for i := 0; i < 4 && addr == ""; i++ {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return err
		}
		if cl, err := a.giftWallets.clientFor(a.chainVerify, cfg.Denom, k); err == nil {
			key, addr = k, cl.Address()
		}
	}
	if addr == "" {
		return errors.New("could not make a wallet key")
	}
	defer func() {
		for i := range key {
			key[i] = 0
		}
	}()
	id := newToken("gw_")
	ref := "gift_" + giftRef()
	sealed := a.vault.Seal(key, id)
	expires := time.Now().Add(giftWalletTTL)

	err = a.tx(ctx, func(tx pgx.Tx) error {
		if _, _, err := a.activeRule(ctx, tx, in.Program); err != nil {
			return err
		}
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gift_wallets WHERE status IN ('awaiting_funds','depositing')`).Scan(&open); err != nil {
			return err
		}
		if open >= maxOpenGiftWallets {
			return fail(http.StatusServiceUnavailable, "too many gifts are waiting for funds right now: try again later")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gift_wallets (id, charity_id, address, sealed_key, program, donation_ref, amount_cents, required_units, denom, status, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'awaiting_funds',$10)`,
			id, a.charityID, addr, sealed, in.Program, ref, c, required.String(), cfg.Denom, expires); err != nil {
			return err
		}
		return a.giftEvent(ctx, tx, id, "created", fmt.Sprintf("Address made for a $%.2f gift to %s", float64(c)/100, in.Program))
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{
		"id": id, "address": addr, "denom": cfg.Denom, "gift_units": gift.String(), "fee_units": fee.String(), "send_units": required.String(),
		"amount_usd": fmt.Sprintf("%.2f", float64(c)/100), "program": in.Program, "expires_at": expires.UTC().Format(time.RFC3339), "status": "awaiting_funds",
	})
	return nil
}

func giftRef() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- reading one ----

var giftStatusLimit = newRateLimiter(240, time.Minute)

// giftWalletStatus is GET /v1/donations/wallet/{id}: where the gift is, for the page that is waiting on it. The id is the donor's secret.
func (a *App) giftWalletStatus(w http.ResponseWriter, r *http.Request) error {
	if a.giftWallets == nil {
		return fail(http.StatusServiceUnavailable, "one-time deposit addresses are not enabled on this server")
	}
	if !giftStatusLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many checks: wait a moment")
	}
	id := r.PathValue("id")
	out := map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var address, program, denom, status, required, balance string
		var cents int64
		var depositTx, token, errText *string
		var expires time.Time
		if err := tx.QueryRow(r.Context(), `SELECT address, program, denom, status, required_units, balance_units, amount_cents, deposit_tx, tracking_token, error, expires_at
			FROM gift_wallets WHERE id=$1`, id).Scan(&address, &program, &denom, &status, &required, &balance, &cents, &depositTx, &token, &errText, &expires); err != nil {
			return err
		}
		out = map[string]any{
			"id": id, "address": address, "program": program, "denom": denom, "status": status, "send_units": required, "balance_units": balance,
			"amount_usd": fmt.Sprintf("%.2f", float64(cents)/100), "expires_at": expires.UTC().Format(time.RFC3339),
		}
		if depositTx != nil {
			out["tx_hash"] = *depositTx
		}
		if token != nil && status == "recorded" {
			out["tracking_token"] = *token
		}
		rows, err := tx.Query(r.Context(), `SELECT kind, detail, created_at FROM gift_wallet_events WHERE wallet_id=$1 ORDER BY id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		events := []map[string]any{}
		for rows.Next() {
			var kind, detail string
			var at time.Time
			if err := rows.Scan(&kind, &detail, &at); err != nil {
				return err
			}
			events = append(events, map[string]any{"kind": kind, "detail": detail, "at": at.UTC().Format(time.RFC3339)})
		}
		out["events"] = events
		return rows.Err()
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no such gift")
	}
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---- the watcher ----

// runGiftWallets checks the open gift wallets until ctx ends.
func (a *App) runGiftWallets(ctx context.Context) {
	t := time.NewTicker(a.giftWallets.poll)
	defer t.Stop()
	for {
		a.pollGiftWallets(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type giftRow struct {
	id, address, program, ref, denom, status, balance, required string
	depositTx                                                   string
	attempts                                                    int
	expires                                                     time.Time
}

// pollGiftWallets takes one pass over the wallets still open. Each is handled on its own: one that fails does not hold up the others.
func (a *App) pollGiftWallets(ctx context.Context) {
	var rows []giftRow
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		rs, err := tx.Query(ctx, `SELECT id, address, program, donation_ref, denom, status, balance_units, required_units, COALESCE(deposit_tx,''), attempts, expires_at
			FROM gift_wallets WHERE status IN ('awaiting_funds','depositing') ORDER BY created_at LIMIT 100`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var g giftRow
			if err := rs.Scan(&g.id, &g.address, &g.program, &g.ref, &g.denom, &g.status, &g.balance, &g.required, &g.depositTx, &g.attempts, &g.expires); err != nil {
				return err
			}
			rows = append(rows, g)
		}
		return rs.Err()
	}); err != nil {
		log.Printf("gift wallets: could not list: %v", err)
		return
	}
	for _, g := range rows {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := a.stepGiftWallet(cctx, g); err != nil {
			log.Printf("gift wallets: %s: %v", g.id, err)
		}
		cancel()
	}
}

func (a *App) setGift(ctx context.Context, id string, set string, args ...any) error {
	return a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE gift_wallets SET `+set+`, updated_at=now() WHERE id=$1`, append([]any{id}, args...)...)
		return err
	})
}

// review parks a wallet for an operator. Nothing is retried on its own after this.
func (a *App) reviewGift(ctx context.Context, id, why string) error {
	return a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE gift_wallets SET status='needs_review', error=$2, updated_at=now() WHERE id=$1`, id, why); err != nil {
			return err
		}
		return a.giftEvent(ctx, tx, id, "needs_review", "This gift needs a person to look at it. The money is safe in its address.")
	})
}

func (a *App) stepGiftWallet(ctx context.Context, g giftRow) error {
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return fmt.Errorf("treasury config: %w", err)
	}
	required, _ := new(big.Int).SetString(g.required, 10)

	if g.status == "awaiting_funds" {
		bal, err := a.giftBalance(ctx, g, cfg.Denom)
		if err != nil {
			return fmt.Errorf("balance: %w", err)
		}
		if bal.String() != g.balance {
			if err := a.tx(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE gift_wallets SET balance_units=$2, updated_at=now() WHERE id=$1`, g.id, bal.String()); err != nil {
					return err
				}
				if bal.Sign() > 0 && bal.Cmp(required) < 0 {
					return a.giftEvent(ctx, tx, g.id, "partial_funds", fmt.Sprintf("%s %s arrived; %s are needed in all", bal, cfg.Denom, required))
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if bal.Cmp(required) < 0 {
			if time.Now().After(g.expires) {
				return a.tx(ctx, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `UPDATE gift_wallets SET status='expired', updated_at=now() WHERE id=$1 AND status='awaiting_funds'`, g.id); err != nil {
						return err
					}
					return a.giftEvent(ctx, tx, g.id, "expired", "Nothing arrived in time. If you pay this address later, ask the charity to recover it.")
				})
			}
			return nil
		}
		if err := a.tx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE gift_wallets SET status='depositing', balance_units=$2, funded_at=now(), updated_at=now() WHERE id=$1 AND status='awaiting_funds'`, g.id, bal.String()); err != nil {
				return err
			}
			return a.giftEvent(ctx, tx, g.id, "funds_received", fmt.Sprintf("%s %s arrived", bal, cfg.Denom))
		}); err != nil {
			return err
		}
		g.status, g.balance = "depositing", bal.String()
	}

	// depositing: the transaction may already exist, from an earlier pass that stopped halfway.
	if g.depositTx == "" {
		hash, err := a.sendGiftDeposit(ctx, g, cfg)
		if err != nil {
			return err
		}
		if hash == "" {
			return nil // retry on the next pass
		}
		g.depositTx = hash
	}
	return a.recordGift(ctx, g)
}

func (a *App) giftBalance(ctx context.Context, g giftRow, denom string) (*big.Int, error) {
	return a.chainVerify.bankBalance(ctx, g.address, denom)
}

// sendGiftDeposit sends everything but the fee, in whole cents, into the treasury, unless this wallet has already sent a transaction (the
// only one it ever sends is the deposit). It returns the hash when there is one, and "" when the send did not happen and should be retried.
func (a *App) sendGiftDeposit(ctx context.Context, g giftRow, cfg *treasuryConfig) (string, error) {
	var sealed []byte
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT sealed_key FROM gift_wallets WHERE id=$1`, g.id).Scan(&sealed)
	}); err != nil {
		return "", err
	}
	key, err := a.vault.Open(sealed, g.id)
	if err != nil {
		return "", a.reviewGift(ctx, g.id, "the wallet's key could not be opened")
	}
	defer func() {
		for i := range key {
			key[i] = 0
		}
	}()
	cl, err := a.giftWallets.clientFor(a.chainVerify, cfg.Denom, key)
	if err != nil {
		return "", a.reviewGift(ctx, g.id, "the wallet's key is not usable")
	}
	if cl.Address() != g.address {
		return "", a.reviewGift(ctx, g.id, "the wallet's key does not match its address")
	}

	// Did an earlier pass already send it? This wallet sends one transaction in its life, so any it has sent is the deposit.
	// A node that cannot search is not a reason to hold the gift: once the deposit has gone out the wallet is empty, so it could not send again.
	if found, _, err := cl.FindTxsByEvent(ctx, "message", "sender", g.address, 1, 5); err != nil {
		log.Printf("gift wallets: %s: could not look for an earlier deposit: %v", g.id, err)
	} else if len(found) > 0 {
		return a.adoptGiftTx(ctx, g.id, found[0].Hash)
	}

	bal, err := cl.Balance(ctx, g.address, cfg.Denom)
	if err != nil {
		return "", fmt.Errorf("balance: %w", err)
	}
	fee, _ := new(big.Int).SetString(a.giftWallets.feeAmount, 10)
	per, _ := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	spend := new(big.Int).Sub(bal, fee)
	if spend.Sign() <= 0 {
		if g.attempts > 0 {
			// Money left this wallet in a transaction whose hash was lost (the process stopped mid-send) and the node cannot search for it.
			return "", a.reviewGift(ctx, g.id, "the wallet has been emptied by a transaction this server did not record: find it on the chain")
		}
		return "", nil
	}
	spend.Sub(spend, new(big.Int).Mod(spend, per)) // whole cents only: a gift is recorded in cents
	required, _ := new(big.Int).SetString(g.required, 10)
	if spend.Sign() <= 0 || spend.Cmp(new(big.Int).Sub(required, fee)) < 0 {
		return "", nil // the balance fell below the gift (it should not): wait
	}

	msg, _ := json.Marshal(map[string]any{"deposit": map[string]string{"donation_ref": g.ref, "program": g.program}})
	if err := a.setGift(ctx, g.id, `attempts=attempts+1`); err != nil {
		return "", err
	}
	res, err := cl.ExecuteTx(ctx, a.chainVerify.contract, msg, []chain.Coin{{Denom: cfg.Denom, Amount: spend.String()}})
	var failed *chain.TxFailedError
	var notIncluded *chain.NotIncludedError
	var notSent *chain.NotSentError
	switch {
	case err == nil:
		return a.adoptGiftTx(ctx, g.id, res.Hash)
	case errors.As(err, &notIncluded):
		// Accepted by the node and perhaps still to be included: keep the hash and let the recording step wait for it.
		return a.adoptGiftTx(ctx, g.id, notIncluded.Hash)
	case errors.As(err, &failed) && failed.Ambiguous():
		return "", a.reviewGift(ctx, g.id, "a deposit may already be pending: "+failed.Error())
	case errors.As(err, &failed), errors.As(err, &notSent):
		if g.attempts+1 >= giftMaxAttempts {
			return "", a.reviewGift(ctx, g.id, fmt.Sprintf("the deposit failed %d times: %v", g.attempts+1, err))
		}
		_ = a.tx(ctx, func(tx pgx.Tx) error {
			return a.giftEvent(ctx, tx, g.id, "deposit_retry", "The deposit did not go through; trying again shortly.")
		})
		return "", nil
	}
	return "", err
}

func (a *App) adoptGiftTx(ctx context.Context, id, hash string) (string, error) {
	hash = strings.ToUpper(hash)
	err := a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE gift_wallets SET deposit_tx=$2, updated_at=now() WHERE id=$1 AND deposit_tx IS NULL`, id, hash); err != nil {
			return err
		}
		return a.giftEvent(ctx, tx, id, "deposit_sent", "The deposit into the treasury was sent: "+hash)
	})
	return hash, err
}

// recordGift records the gift from the chain transaction, exactly as a pasted hash would be. Until the chain has the transaction, it waits.
func (a *App) recordGift(ctx context.Context, g giftRow) error {
	out, _, err := a.recordChainDeposit(ctx, g.depositTx)
	var he httpErr
	switch {
	case err == nil:
	case errors.As(err, &he) && he.code == http.StatusNotFound:
		return nil // not included yet
	case errors.As(err, &he) && he.code >= 500:
		return err // the chain or the log did not answer: try again
	default:
		return a.reviewGift(ctx, g.id, "the chain transaction could not be recorded as a gift: "+err.Error())
	}
	token, _ := out["tracking_token"].(string)
	donation, _ := out["donation_id"].(string)
	// What the treasury actually received, which is more than was asked for when the donor sent extra.
	recorded, _ := strconv.ParseFloat(fmt.Sprint(out["amount_usd"]), 64)
	return a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE gift_wallets SET status='recorded', donation_id=$2, tracking_token=NULLIF($3,''), amount_cents=CASE WHEN $4 > 0 THEN $4 ELSE amount_cents END,
			recorded_at=now(), error=NULL, updated_at=now() WHERE id=$1`, g.id, donation, token, cents(recorded)); err != nil {
			return err
		}
		return a.giftEvent(ctx, tx, g.id, "recorded", "The treasury holds the gift and it is on the public log.")
	})
}
