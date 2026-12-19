package main

// A donor account's profile and its wallet. The wallet is a secp256k1 key the service made at sign-up and keeps sealed by the vault (a
// KMS-wrapped AES key). Its address and balance are shown in the profile so the donor can fund it from anywhere; it spends only by a deposit
// into this charity's treasury contract that the donor approved (donor_pay.go). See docs/donor-accounts.md.

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/chain"
)

func (a *App) donorAddress(ctx context.Context, donorID string) (string, error) {
	var addr string
	err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT address FROM donor_wallets WHERE donor_id=$1`, donorID).Scan(&addr)
	})
	return addr, err
}

// chainBalance reads an address's balance of what the treasury holds, its coin or its token. Balances are public, so no key is opened to look.
func (a *App) chainBalance(ctx context.Context, addr string) (*big.Int, *treasuryConfig, error) {
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return nil, nil, err
	}
	n, err := a.chainVerify.assetBalance(ctx, cfg, addr)
	if err != nil {
		return nil, nil, err
	}
	return n, cfg, nil
}

func (a *App) donorBalance(ctx context.Context, donorID string) (*big.Int, error) {
	addr, err := a.donorAddress(ctx, donorID)
	if err != nil {
		return nil, err
	}
	bal, _, err := a.chainBalance(ctx, addr)
	return bal, err
}

// unitsToUSD is the whole US cents a number of the treasury's smallest units makes, as "12.34".
func unitsToUSD(units, perCent *big.Int) string {
	if perCent.Sign() <= 0 {
		return "0.00"
	}
	c := new(big.Int).Quo(units, perCent)
	h, m := new(big.Int).QuoRem(c, big.NewInt(100), new(big.Int))
	return fmt.Sprintf("%s.%02d", h, m.Int64())
}

// donorWalletOpen unseals the donor's key into a chain client. The caller wipes nothing: the client holds its own copy, and the plaintext
// key made here is wiped before this returns.
func (a *App) donorWalletClient(ctx context.Context, donorID string, cfg *treasuryConfig) (*chain.Client, error) {
	feeCoin, err := a.donors.chain.feeCoin(cfg)
	if err != nil {
		return nil, err
	}
	var sealed []byte
	var addr string
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT sealed_key, address FROM donor_wallets WHERE donor_id=$1`, donorID).Scan(&sealed, &addr)
	}); err != nil {
		return nil, err
	}
	key, err := a.vault.Open(sealed, "donor-wallet:"+donorID)
	if err != nil {
		return nil, errors.New("the wallet's key could not be opened")
	}
	defer wipe(key)
	cl, err := a.donors.chain.clientFor(a.chainVerify, feeCoin, key)
	if err != nil {
		return nil, errors.New("the wallet's key is not usable")
	}
	if cl.Address() != addr {
		return nil, errors.New("the wallet's key does not match its address")
	}
	// When the charity's fee grant is what pays this wallet's fee (the wallet holds too little of the fee coin itself), the transaction names it.
	if a.sponsorOn(cfg) && a.donors.chain.sponsor.mode == "grant" {
		fee, _ := new(big.Int).SetString(a.donors.chain.feeAmount, 10)
		if bal, berr := a.chainVerify.bankBalance(ctx, addr, feeCoin); berr == nil && bal.Cmp(fee) < 0 && a.feeGrantCovers(ctx, cfg, addr, fee) {
			if granted, gerr := cl.WithFeeGranter(a.feeGrantFrom(ctx)); gerr == nil {
				return granted, nil
			}
		}
	}
	return cl, nil
}

// donorMe is GET /v1/donor/me: who is signed in, how they can sign in, and their wallet's address and balance.
func (a *App) donorMe(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var enc []byte
	var verified, recSet *time.Time
	var passkeys int
	var address string
	var nReceipt, nUsed bool
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT d.email_enc, d.email_verified_at, d.recovery_set_at, w.address, d.notify_receipt, d.notify_used,
			(SELECT count(*) FROM donor_credentials c WHERE c.donor_id=d.id AND c.revoked_at IS NULL AND NOT c.clone_flagged)
			FROM donors d JOIN donor_wallets w ON w.donor_id=d.id WHERE d.id=$1`, d.id).Scan(&enc, &verified, &recSet, &address, &nReceipt, &nUsed, &passkeys)
	})
	if err != nil {
		return err
	}
	out := map[string]any{
		"id": d.id, "display_name": d.name, "signed_in_with": d.via, "passkeys": passkeys, "has_recovery_code": recSet != nil,
		"email": nil, "email_verified": verified != nil,
	}
	if len(enc) > 0 {
		if b, err := a.vault.Open(enc, "donor-email:"+d.id); err == nil {
			out["email"] = maskEmail(string(b))
		}
	}
	wallet := map[string]any{"address": address}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if bal, cfg, err := a.chainBalance(ctx, address); err == nil {
		per, _ := new(big.Int).SetString(cfg.UnitsPerCent, 10)
		wallet["denom"], wallet["balance_units"], wallet["balance_usd"] = cfg.Denom, bal.String(), unitsToUSD(bal, per)
		wallet["units_per_cent"], wallet["fee_units"] = cfg.UnitsPerCent, a.donors.chain.feeAmount
		if a.donors.chain.separateFee(cfg) {
			// A stablecoin cannot pay the network fee: show the coin that does, so a donor can see why a payment is refused.
			if cfg.isToken() {
				wallet["token"] = cfg.Cw20
			}
			if fb, fd, err := a.feeBalanceOf(ctx, cfg, address); err == nil {
				wallet["fee_denom"], wallet["fee_balance_units"] = fd, fb.String()
			}
			if a.sponsorOn(cfg) {
				fee, _ := new(big.Int).SetString(a.donors.chain.feeAmount, 10)
				wallet["fee_sponsored"] = a.donors.chain.sponsor.mode // the charity covers the fee when this wallet is short of it
				wallet["fee_granted"] = a.feeGrantCovers(ctx, cfg, address, fee)
			}
		}
	} else {
		wallet["balance_error"] = "the chain did not answer: the balance will show when it does"
	}
	out["wallet"] = wallet
	progs, err := a.emailOTPPrograms(r.Context())
	if err != nil {
		return err
	}
	out["email_codes"] = map[string]any{"available": a.mailerOn(), "programs": progs}
	out["notices"] = map[string]any{"available": a.noticesOn() && verified != nil, "receipt": nReceipt, "used": nUsed}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// donorConfig is GET /v1/donor/config: what the sign-in page offers. Public.
func (a *App) donorConfig(w http.ResponseWriter, r *http.Request) error {
	if a.donors == nil {
		lib.WriteJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return nil
	}
	progs, err := a.emailOTPPrograms(r.Context())
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"enabled": true, "email_codes": a.mailerOn(), "email_signup": a.mailerOn() && len(progs) > 0, "email_programs": progs})
	return nil
}
