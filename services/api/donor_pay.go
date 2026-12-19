package main

// Paying a programme from the donor's own wallet. Two calls: begin names the programme and the amount and asks the donor to approve (a passkey
// assertion with user verification, or, only for an account with no passkey and a programme that accepts it, an email code); finish checks
// the approval and the API signs the deposit with the wallet's key and records the gift from the chain, exactly as a pasted transaction hash is
// recorded. What the approval covers is fixed when it begins: the finishing call cannot change the programme or the amount.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/chain"
)

type payPlan struct {
	Program string `json:"program"`
	Cents   int64  `json:"cents"`
	Method  string `json:"method"` // passkey or email
}

func parseUSDCents(amount float64) (int64, error) {
	c := cents(amount)
	if math.IsNaN(amount) || amount < 0.01 || amount > lib.MaxUSD || math.Abs(amount*100-float64(c)) > 1e-6 {
		return 0, fail(http.StatusBadRequest, "amount must be a number of US dollars with at most two decimals, from 0.01")
	}
	return c, nil
}

// donorPayBegin is POST /v1/donor/pay/begin {"program","amount"}.
func (a *App) donorPayBegin(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if !donorPayLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many payments started: wait a while")
	}
	var in struct {
		Program string  `json:"program"`
		Amount  float64 `json:"amount"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	c, err := parseUSDCents(in.Amount)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	addr, err := a.donorAddress(ctx, d.id)
	if err != nil {
		return err
	}
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	per, _ := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	fee, _ := new(big.Int).SetString(a.donors.chain.feeAmount, 10)
	gift := new(big.Int).Mul(big.NewInt(c), per)
	a.coverFee(ctx, cfg, d.id, addr)
	funds, err := a.fundsFor(ctx, cfg, addr, gift)
	if err != nil {
		var he httpErr
		if errors.As(err, &he) {
			return err
		}
		return fail(http.StatusBadGateway, "the chain did not answer")
	}

	var passkeys int
	var hasEmail bool
	var emailAllowed bool
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		if _, _, err := a.activeRule(ctx, tx, in.Program); err != nil {
			return err
		}
		var err error
		if emailAllowed, err = a.programAllowsEmailOTP(ctx, tx, in.Program); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM donor_credentials WHERE donor_id=$1 AND revoked_at IS NULL AND NOT clone_flagged), email_verified_at IS NOT NULL
			FROM donors WHERE id=$1`, d.id).Scan(&passkeys, &hasEmail)
	}); err != nil {
		return err
	}
	if !funds.enough() {
		short, feeShort := funds.shortfall()
		lib.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":         funds.explain(cfg, "this gift") + ": add funds to your wallet address first",
			"balance_units": funds.Asset.String(), "needed_units": funds.AssetNeed.String(), "shortfall_units": short.String(), "address": addr, "denom": cfg.Denom,
			"fee_denom": funds.FeeDenom, "fee_balance_units": funds.Fee.String(), "fee_needed_units": funds.FeeNeed.String(), "fee_shortfall_units": feeShort.String(),
		})
		return nil
	}
	plan := payPlan{Program: in.Program, Cents: c}
	resp := map[string]any{"amount_usd": fmt.Sprintf("%.2f", float64(c)/100), "program": in.Program, "gift_units": gift.String(), "fee_units": fee.String(), "denom": cfg.Denom}
	if passkeys > 0 {
		var u wUser
		if err := a.tx(ctx, func(tx pgx.Tx) error {
			var err error
			u, err = a.loadDonorUser(ctx, tx, d.id)
			return err
		}); err != nil {
			return err
		}
		opts, sd, err := a.pk.wa.BeginLogin(u, webauthn.WithUserVerification(a.donorUV()))
		if err != nil {
			return err
		}
		plan.Method = "passkey"
		if resp["challenge_id"], err = a.donorChallenge(ctx, "pay", sd, d.id, plan); err != nil {
			return err
		}
		resp["method"], resp["options"] = "passkey", opts
	} else {
		// No passkey on the account: a code to its verified email, and only for a programme that accepts one.
		if !emailAllowed {
			return fail(http.StatusForbidden, "this programme needs a passkey to approve a payment: add one to your account first")
		}
		if !hasEmail {
			return fail(http.StatusConflict, "add a passkey or a verified email to your account to approve a payment")
		}
		var enc []byte
		if err := a.tx(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT email_enc FROM donors WHERE id=$1`, d.id).Scan(&enc)
		}); err != nil {
			return err
		}
		b, err := a.vault.Open(enc, "donor-email:"+d.id)
		if err != nil {
			return err
		}
		plan.Method = "email"
		if err := a.issueOTP(ctx, "pay", string(b), d.id, plan, "Approve your Glassbox gift",
			fmt.Sprintf("Approve a gift of $%.2f to %s from your wallet.", float64(c)/100, in.Program)); err != nil {
			return err
		}
		if resp["challenge_id"], err = a.donorChallenge(ctx, "pay", nil, d.id, plan); err != nil {
			return err
		}
		resp["method"] = "email"
	}
	lib.WriteJSON(w, http.StatusOK, resp)
	return nil
}

// donorPayFinish is POST /v1/donor/pay/finish {"challenge_id","credential"} (passkey) or {"challenge_id","code"} (email).
func (a *App) donorPayFinish(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var in struct {
		ChallengeID string          `json:"challenge_id"`
		Credential  json.RawMessage `json:"credential"`
		Code        string          `json:"code"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	ch, err := a.takeDonorChallenge(ctx, "pay", in.ChallengeID)
	if err != nil {
		return err
	}
	if ch.donorID != d.id {
		return errDonorChallenge // an approval begun by one account is of no use to another
	}
	var plan payPlan
	if err := json.Unmarshal(ch.payload, &plan); err != nil || plan.Cents <= 0 {
		return errDonorChallenge
	}
	switch plan.Method {
	case "passkey":
		if err := a.checkDonorAssertion(ctx, d.id, ch.sd, in.Credential); err != nil {
			return err
		}
	case "email":
		row, err := a.consumeOTP(ctx, "pay", "donor_id", d.id, in.Code)
		if err != nil {
			return err
		}
		var sent payPlan
		_ = json.Unmarshal(row.payload, &sent)
		if sent.Program != plan.Program || sent.Cents != plan.Cents {
			return errOTP
		}
	default:
		return errDonorChallenge
	}
	return a.payFromWallet(ctx, w, d.id, plan)
}

func (a *App) setDonorPayment(ctx context.Context, id, set string, args ...any) error {
	return a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE donor_payments SET `+set+`, updated_at=now() WHERE id=$1`, append([]any{id}, args...)...)
		return err
	})
}

// payFromWallet makes the deposit for an approved plan. The payment is written before anything is sent, one at a time per donor.
func (a *App) payFromWallet(ctx context.Context, w http.ResponseWriter, donorID string, plan payPlan) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	per, _ := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	gift := new(big.Int).Mul(big.NewInt(plan.Cents), per)

	payID, ref := newToken("dpay_"), "dw_"+giftRef()
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 3))`, "donor-pay:"+donorID); err != nil {
			return err
		}
		if _, _, err := a.activeRule(ctx, tx, plan.Program); err != nil {
			return err
		}
		var busy int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM donor_payments WHERE donor_id=$1 AND status IN ('sending','needs_review') AND created_at > now() - interval '3 minutes'`, donorID).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return fail(http.StatusConflict, "another payment from this wallet is still being made: wait for it to finish")
		}
		_, err := tx.Exec(ctx, `INSERT INTO donor_payments (id, charity_id, donor_id, program, amount_cents, donation_ref, status) VALUES ($1,$2,$3,$4,$5,$6,'sending')`,
			payID, a.charityID, donorID, plan.Program, plan.Cents, ref)
		return err
	})
	if err != nil {
		return err
	}
	if waddr, aerr := a.donorAddress(ctx, donorID); aerr == nil {
		a.coverFee(ctx, cfg, donorID, waddr)
	}
	cl, err := a.donorWalletClient(ctx, donorID, cfg)
	if err != nil {
		_ = a.setDonorPayment(ctx, payID, `status='needs_review', error=$2`, err.Error())
		return fail(http.StatusInternalServerError, "your wallet could not be opened: nothing was sent, and the charity has been told")
	}
	funds, err := a.fundsFor(ctx, cfg, cl.Address(), gift)
	if err != nil {
		_ = a.setDonorPayment(ctx, payID, `status='failed', error='the balance could not be read'`)
		return fail(http.StatusBadGateway, "the chain did not answer: nothing was sent")
	}
	if !funds.enough() {
		_ = a.setDonorPayment(ctx, payID, `status='failed', error='the balance is too low'`)
		return fail(http.StatusConflict, "your wallet no longer holds enough for this gift: nothing was sent")
	}
	res, err := depositIntoTreasury(ctx, cl, a.chainVerify.contract, cfg, ref, plan.Program, gift)
	var failed *chain.TxFailedError
	var notIncluded *chain.NotIncludedError
	var notSent *chain.NotSentError
	hash := ""
	switch {
	case err == nil:
		hash = strings.ToUpper(res.Hash)
	case errors.As(err, &notIncluded):
		hash = strings.ToUpper(notIncluded.Hash) // accepted by the node, not yet in a block: the next read finishes it
	case errors.As(err, &failed) && failed.Ambiguous():
		_ = a.setDonorPayment(ctx, payID, `status='needs_review', error=$2`, "a deposit may be pending: "+failed.Error())
		return fail(http.StatusConflict, "this payment may or may not have gone through: check your gifts in a few minutes before trying again")
	case errors.As(err, &failed), errors.As(err, &notSent):
		_ = a.setDonorPayment(ctx, payID, `status='failed', error=$2`, err.Error())
		return fail(http.StatusBadGateway, "the payment did not go through; try again in a moment")
	default:
		_ = a.setDonorPayment(ctx, payID, `status='needs_review', error=$2`, err.Error())
		return fail(http.StatusBadGateway, "the payment could not be confirmed: check your gifts in a few minutes before trying again")
	}
	if err := a.setDonorPayment(ctx, payID, `status='sent', deposit_tx=$2`, hash); err != nil {
		return err
	}
	out, err := a.finishDonorPayment(ctx, payID, donorID, hash)
	if err != nil {
		// The deposit is on its way. The gift is recorded the next time the account is read.
		lib.WriteJSON(w, http.StatusAccepted, map[string]any{"status": "sent", "tx_hash": hash, "program": plan.Program, "amount_usd": fmt.Sprintf("%.2f", float64(plan.Cents)/100),
			"message": "Your payment was sent and the treasury is confirming it. It will appear under your gifts shortly."})
		return nil
	}
	lib.WriteJSON(w, http.StatusCreated, out)
	return nil
}

// finishDonorPayment records the gift from the chain and ties it to the account. The tracking link is kept sealed for the donor; when the
// gift was already recorded by someone who pasted the (public) hash first, the donor gets a link of their own.
func (a *App) finishDonorPayment(ctx context.Context, payID, donorID, hash string) (map[string]any, error) {
	out, _, err := a.recordChainDeposit(ctx, hash)
	if err != nil {
		var he httpErr
		if errors.As(err, &he) && he.code >= 400 && he.code < 500 && he.code != http.StatusNotFound {
			_ = a.setDonorPayment(ctx, payID, `status='needs_review', error=$2`, "the chain transaction could not be recorded: "+err.Error())
		}
		return nil, err
	}
	donationID, _ := out["donation_id"].(string)
	token, _ := out["tracking_token"].(string)
	if token == "" {
		if token, err = a.addDonationLink(ctx, donationID); err != nil {
			return nil, err
		}
	}
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE donations SET donor_id=$2, tracking_token_enc=$3 WHERE id=$1 AND (donor_id IS NULL OR donor_id=$2)`, donationID, donorID, a.vault.Seal([]byte(token), "donation-link:"+donationID)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE donor_payments SET status='recorded', donation_id=$2, error=NULL, updated_at=now() WHERE id=$1`, payID, donationID); err != nil {
			return err
		}
		var amount float64
		if _, err := fmt.Sscanf(fmt.Sprint(out["amount_usd"]), "%f", &amount); err != nil {
			return err
		}
		return a.enqueueDonorNotice(ctx, tx, "receipt", donorID, donationID, "", cents(amount))
	})
	if err != nil {
		return nil, err
	}
	res := map[string]any{"status": "recorded", "donation_id": donationID, "tracking_token": token, "tx_hash": hash, "program": out["program"], "amount_usd": out["amount_usd"]}
	return res, nil
}

// addDonationLink makes another link that opens a gift's page. The first link's hash is the one the public log commits to; this one is for
// the person it is given to.
func (a *App) addDonationLink(ctx context.Context, donationID string) (string, error) {
	token := newToken("trk_")
	err := a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO donation_links (token_hash, charity_id, donation_id) VALUES ($1,$2,$3)`, hashToken(token), a.charityID, donationID)
		return err
	})
	return token, err
}

// reconcileDonorPayments finishes payments a stopped or slow request left half done: a deposit that is on the chain but not recorded, and one
// that never left (nothing in the wallet's history within a few minutes of starting).
func (a *App) reconcileDonorPayments(ctx context.Context, donorID string) {
	type pend struct{ id, status, tx string }
	var rows []pend
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		rs, err := tx.Query(ctx, `SELECT id, status, COALESCE(deposit_tx,'') FROM donor_payments WHERE donor_id=$1
			AND (status='sent' OR (status='sending' AND created_at < now() - interval '3 minutes')) ORDER BY created_at LIMIT 10`, donorID)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var p pend
			if err := rs.Scan(&p.id, &p.status, &p.tx); err != nil {
				return err
			}
			rows = append(rows, p)
		}
		return rs.Err()
	}); err != nil {
		return
	}
	for _, p := range rows {
		if p.status == "sending" && p.tx == "" {
			cfg, err := a.chainVerify.config(ctx)
			if err != nil {
				continue
			}
			cl, err := a.donorWalletClient(ctx, donorID, cfg)
			if err != nil {
				continue
			}
			found, _, err := cl.FindTxsByEvent(ctx, "message", "sender", cl.Address(), 1, 5)
			if err != nil {
				continue
			}
			if len(found) == 0 {
				_ = a.setDonorPayment(ctx, p.id, `status='failed', error='nothing was sent'`)
				continue
			}
			// The wallet makes one deposit per approved payment: the one this payment made is the newest not already another payment's.
			for _, f := range found {
				var used int
				_ = a.tx(ctx, func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `SELECT count(*) FROM donor_payments WHERE deposit_tx=$1`, strings.ToUpper(f.Hash)).Scan(&used)
				})
				if used == 0 {
					p.tx = strings.ToUpper(f.Hash)
					break
				}
			}
			if p.tx == "" {
				_ = a.setDonorPayment(ctx, p.id, `status='failed', error='nothing was sent'`)
				continue
			}
			if err := a.setDonorPayment(ctx, p.id, `status='sent', deposit_tx=$2`, p.tx); err != nil {
				continue
			}
		}
		if p.tx != "" {
			if _, err := a.finishDonorPayment(ctx, p.id, donorID, p.tx); err != nil {
				log.Printf("donor payments: %s: %v", p.id, err)
			}
		}
	}
}

// checkDonorAssertion verifies that cred is a passkey assertion for the challenge in sd, made by one of this donor's passkeys with the person
// verified, and records its signature counter. It is the approval every money movement from a donor's wallet waits for.
func (a *App) checkDonorAssertion(ctx context.Context, donorID string, sd webauthn.SessionData, credential json.RawMessage) error {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	var u wUser
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		var err error
		u, err = a.loadDonorUser(ctx, tx, donorID)
		return err
	}); err != nil {
		return err
	}
	cred, err := a.pk.wa.ValidateLogin(u, sd, parsed)
	if err != nil {
		log.Printf("donor approval refused: %s", whyRefused(err))
		return errDonorPasskey
	}
	var credRow string
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM donor_credentials WHERE credential_id=$1 AND donor_id=$2 AND revoked_at IS NULL`, cred.ID, donorID).Scan(&credRow)
	}); err != nil {
		return errDonorPasskey
	}
	return a.afterAssertion(ctx, credRow, donorID, cred)
}
