package main

// The order engine for ramp.go: each order is one row that moves one step at a time under a per-order lock, so a restart or a second replica
// resumes it and nothing is sent twice. Money moves only in these places, and each is guarded by what the chain or the partner says, not by
// what a request claims:
//
//	reserve -> donor wallet   a top-up's MEC, or a refund. Before a second attempt the chain is searched for the first.
//	donor wallet -> reserve   a cash-out's MEC. The destination is the reserve's address from the database, never from a request.
//	float                     only changed in the same transaction as the status that explains it, and never below zero.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/chain"
)

type rampOrder struct {
	id, donorID, kind, status, currency, rate, walletTx, reserveTx string
	local, cents                                                   int64
	units                                                          *big.Int
	spread, attempts                                               int
	phoneEnc                                                       []byte
	created, updated                                               time.Time
	expires                                                        *time.Time
}

func (a *App) loadRampOrder(ctx context.Context, id string) (*rampOrder, error) {
	o := &rampOrder{id: id}
	var units string
	var wtx, rtx *string
	err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT donor_id, kind, status, currency, rate, local_minor, usd_cents, units, spread_bps, phone_enc, wallet_tx, reserve_tx, attempts, created_at, updated_at, expires_at
			FROM ramp_orders WHERE id=$1`, id).Scan(&o.donorID, &o.kind, &o.status, &o.currency, &o.rate, &o.local, &o.cents, &units, &o.spread, &o.phoneEnc, &wtx, &rtx, &o.attempts, &o.created, &o.updated, &o.expires)
	})
	if err != nil {
		return nil, err
	}
	o.units, _ = new(big.Int).SetString(units, 10)
	if wtx != nil {
		o.walletTx = *wtx
	}
	if rtx != nil {
		o.reserveTx = *rtx
	}
	return o, nil
}

func (a *App) rampEvent(ctx context.Context, tx pgx.Tx, id, kind, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO ramp_events (charity_id, order_id, kind, detail) VALUES ($1,$2,$3,$4)`, a.charityID, id, kind, detail)
	return err
}

// rampMove changes an order's status only if it still has the status the caller read, with an event, in one transaction. extra may add to the
// update (an assignment list using $3 onward) and run more statements in the same transaction.
func (a *App) rampMove(ctx context.Context, id, from, to, detail string, extra func(tx pgx.Tx) error) (bool, error) {
	moved := false
	err := a.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ramp_orders SET status=$3, updated_at=now() WHERE id=$1 AND status=$2`, id, from, to)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		moved = true
		if extra != nil {
			if err := extra(tx); err != nil {
				return err
			}
		}
		if to == "completed" {
			var donor, kind string
			var cents int64
			if err := tx.QueryRow(ctx, `SELECT donor_id, kind, usd_cents FROM ramp_orders WHERE id=$1`, id).Scan(&donor, &kind, &cents); err != nil {
				return err
			}
			ev := "topup_done"
			if kind == "cashout" {
				ev = "cashout_done"
			}
			if err := a.notify(ctx, tx, kindDonor, donor, ev, map[string]any{"cents": cents}, id); err != nil {
				return err
			}
		}
		return a.rampEvent(ctx, tx, id, to, detail)
	})
	return moved, err
}

func (a *App) setRampCols(ctx context.Context, id, set string, args ...any) error {
	return a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ramp_orders SET `+set+`, updated_at=now() WHERE id=$1`, append([]any{id}, args...)...)
		return err
	})
}

var errFloatShort = errors.New("the float does not hold that much")

// rampFloatAdd changes the float of a currency and records why. A decrease below zero is refused (the table forbids it too).
func (a *App) rampFloatAdd(ctx context.Context, tx pgx.Tx, cur string, delta int64, reason, orderID, staffID string) error {
	var bal int64
	err := tx.QueryRow(ctx, `INSERT INTO ramp_float (charity_id, currency, balance_minor) VALUES ($1,$2,0) ON CONFLICT (charity_id, currency) DO UPDATE SET currency=EXCLUDED.currency
		RETURNING balance_minor`, a.charityID, cur).Scan(&bal)
	if err != nil {
		return err
	}
	if bal+delta < 0 {
		return errFloatShort
	}
	if _, err := tx.Exec(ctx, `UPDATE ramp_float SET balance_minor=balance_minor+$3, updated_at=now() WHERE charity_id=$1 AND currency=$2`, a.charityID, cur, delta); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO ramp_float_log (charity_id, currency, delta_minor, reason, order_id, staff_id) VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''))`, a.charityID, cur, delta, reason, orderID, staffID)
	return err
}

func (a *App) floatBalance(ctx context.Context, cur string) (int64, error) {
	var bal int64
	err := a.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT balance_minor FROM ramp_float WHERE charity_id=$1 AND currency=$2`, a.charityID, cur).Scan(&bal)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return bal, err
}

// ---- the reserve wallet ----

func (a *App) reserveAddress(ctx context.Context) (addr string, paused bool, err error) {
	err = a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT address, paused FROM ramp_reserve WHERE charity_id=$1`, a.charityID).Scan(&addr, &paused)
	})
	return
}

func (a *App) reserveClient(ctx context.Context, cfg *treasuryConfig) (*chain.Client, error) {
	feeCoin, err := a.donors.chain.feeCoin(cfg)
	if err != nil {
		return nil, err
	}
	var sealed []byte
	var addr string
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT sealed_key, address FROM ramp_reserve WHERE charity_id=$1`, a.charityID).Scan(&sealed, &addr)
	}); err != nil {
		return nil, errors.New("the reserve wallet has not been made")
	}
	key, err := a.vault.Open(sealed, "ramp-reserve:"+a.charityID)
	if err != nil {
		return nil, errors.New("the reserve wallet's key could not be opened")
	}
	defer wipe(key)
	cl, err := a.donors.chain.clientFor(a.chainVerify, feeCoin, key)
	if err != nil || cl.Address() != addr {
		return nil, errors.New("the reserve wallet's key does not match its address")
	}
	return cl, nil
}

type sendOutcome int

const (
	sentOK        sendOutcome = iota // included and succeeded
	sentPending                      // accepted by the node, not yet in a block: the hash is kept and the next pass checks it
	sentRetry                        // definitely did not happen: safe to try again
	sentAmbiguous                    // may or may not have happened: a person looks
)

// sendCoins sends units of denom from cl's account to `to` and says what happened. `to` is always an address this module chose.
func sendCoins(ctx context.Context, cl *chain.Client, to, denom string, units *big.Int) (string, sendOutcome, error) {
	res, err := cl.Send(ctx, to, []chain.Coin{{Denom: denom, Amount: units.String()}})
	return classifySend(res, err)
}

// classifySend says what became of a send, from what the client returned.
func classifySend(res *chain.TxResult, err error) (string, sendOutcome, error) {
	var failed *chain.TxFailedError
	var notIncluded *chain.NotIncludedError
	var notSent *chain.NotSentError
	switch {
	case err == nil:
		return strings.ToUpper(res.Hash), sentOK, nil
	case errors.As(err, &notIncluded):
		return strings.ToUpper(notIncluded.Hash), sentPending, nil
	case errors.As(err, &failed) && failed.Ambiguous():
		return "", sentAmbiguous, err
	case errors.As(err, &failed), errors.As(err, &notSent):
		return "", sentRetry, err
	}
	return "", sentAmbiguous, err
}

// findTransfer looks for a transfer of the treasury's asset already on the chain from `from` to `to` of exactly units, not claimed by another
// order. It exists so a second attempt after a stop never pays twice. A native treasury's transfer is a bank `transfer` event; a token's is the
// token contract's own `wasm` event (action transfer, from, to, amount).
func (a *App) findTransfer(ctx context.Context, cl *chain.Client, cfg *treasuryConfig, from, to string, units *big.Int) (string, error) {
	evType, key := "transfer", "recipient"
	if cfg.isToken() {
		evType, key = "wasm", "to"
	}
	found, _, err := cl.FindTxsByEvent(ctx, evType, key, to, 1, 30)
	if err != nil {
		return "", err
	}
	for _, tx := range found {
		var hit bool
		if cfg.isToken() {
			hit = tokenTransferIn(tx.Events, cfg.Cw20, from, to, units)
		} else {
			hit = nativeTransferIn(tx.Events, from, to, units.String()+cfg.Denom)
		}
		if !hit {
			continue
		}
		var n int
		h := strings.ToUpper(tx.Hash)
		if err := a.tx(ctx, func(t pgx.Tx) error {
			return t.QueryRow(ctx, `SELECT count(*) FROM ramp_orders WHERE wallet_tx=$1 OR reserve_tx=$1`, h).Scan(&n)
		}); err != nil {
			return "", err
		}
		if n == 0 {
			return h, nil
		}
	}
	return "", nil
}

func nativeTransferIn(events []chain.Event, from, to, amount string) bool {
	for _, ev := range events {
		if ev.Type != "transfer" {
			continue
		}
		at := map[string]string{}
		for _, x := range ev.Attributes {
			if _, seen := at[x.Key]; !seen {
				at[x.Key] = x.Value
			}
		}
		if at["sender"] == from && at["recipient"] == to && at["amount"] == amount {
			return true
		}
	}
	return false
}

// txIncluded asks the chain how a transaction ended: (true, true) succeeded, (true, false) failed, (false, _) not in a block yet.
func (a *App) txIncluded(ctx context.Context, hash string) (done, ok bool, err error) {
	code, body, err := a.chainVerify.get(ctx, "/cosmos/tx/v1beta1/txs/"+hash)
	if err != nil {
		return false, false, err
	}
	if code == http.StatusNotFound {
		return false, false, nil
	}
	if code != http.StatusOK {
		return false, false, errors.New("the chain did not answer")
	}
	var r struct {
		TxResponse struct {
			Code uint32 `json:"code"`
		} `json:"tx_response"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return false, false, errors.New("the chain's answer could not be read")
	}
	return true, r.TxResponse.Code == 0, nil
}

// ---- stepping an order ----

// withRampLock runs fn only if no other replica is working on the order. The lock is held by a transaction that does nothing else.
func (a *App) withRampLock(ctx context.Context, id string, fn func() error) error {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var got bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 4))`, "ramp:"+id).Scan(&got); err != nil {
		return err
	}
	if !got {
		return nil
	}
	return fn()
}

// stepRampOrder moves an order as far as it can go right now.
func (a *App) stepRampOrder(ctx context.Context, id string) error {
	return a.withRampLock(ctx, id, func() error {
		for i := 0; i < 6; i++ {
			o, err := a.loadRampOrder(ctx, id)
			if err != nil {
				return err
			}
			moved, err := a.advanceRamp(ctx, o)
			if err != nil || !moved {
				return err
			}
		}
		return nil
	})
}

func (a *App) rampPhone(o *rampOrder) string {
	if len(o.phoneEnc) == 0 {
		return ""
	}
	b, err := a.vault.Open(o.phoneEnc, "ramp-phone:"+o.id)
	if err != nil {
		return ""
	}
	return string(b)
}

func (a *App) reviewRamp(ctx context.Context, o *rampOrder, why string) (bool, error) {
	_, err := a.rampMove(ctx, o.id, o.status, "needs_review", "A person needs to look at this order: "+why, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ramp_orders SET error=$2 WHERE id=$1`, o.id, why)
		return err
	})
	return false, err
}

// advanceRamp does one step and reports whether it made progress (so the caller may do the next).
func (a *App) advanceRamp(ctx context.Context, o *rampOrder) (bool, error) {
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return false, fmt.Errorf("treasury config: %w", err)
	}
	switch o.kind + ":" + o.status {
	case "topup:awaiting_payment":
		st, err := a.ramp.partner.CollectStatus(ctx, o.id)
		if err != nil {
			return false, err
		}
		switch st {
		case partnerPaid:
			return a.rampMove(ctx, o.id, "awaiting_payment", "collected", "The payment was collected.", func(tx pgx.Tx) error {
				return a.rampFloatAdd(ctx, tx, o.currency, o.local, "collected", o.id, "")
			})
		case partnerFailed:
			return a.rampMove(ctx, o.id, "awaiting_payment", "failed", "The payment was not approved on the phone. Nothing was taken.", nil)
		}
		if o.expires != nil && time.Now().After(*o.expires) {
			return a.rampMove(ctx, o.id, "awaiting_payment", "expired", "The payment was not approved in time. Nothing was taken.", nil)
		}
		return false, nil
	case "topup:collected":
		return a.reserveSend(ctx, o, cfg, "completed", "The MEC is in your wallet.")
	case "cashout:sending":
		return a.cashoutLanded(ctx, o, cfg)
	case "cashout:received":
		// Commit the float to this cash-out in the same step as the status, so two cash-outs can never spend the same money.
		moved, err := a.rampMove(ctx, o.id, "received", "paying", "The MEC reached the reserve; paying the mobile money.", func(tx pgx.Tx) error {
			return a.rampFloatAdd(ctx, tx, o.currency, -o.local, "cash-out committed", o.id, "")
		})
		if errors.Is(err, errFloatShort) {
			return a.rampMove(ctx, o.id, "received", "refunding", "The charity's float could not cover this cash-out, so your MEC is being returned.", nil)
		}
		return moved, err
	case "cashout:paying":
		if err := a.ramp.partner.Disburse(ctx, o.id, a.rampPhone(o), o.currency, o.local); err != nil {
			return false, err // asked again on the next pass: the partner treats a repeat of the same reference as the same payment
		}
		st, err := a.ramp.partner.DisburseStatus(ctx, o.id)
		if err != nil {
			return false, err
		}
		switch st {
		case partnerPaid:
			return a.rampMove(ctx, o.id, "paying", "completed", "The mobile money was sent.", nil)
		case partnerFailed:
			return a.rampMove(ctx, o.id, "paying", "refunding", "The mobile money could not be sent, so your MEC is being returned.", func(tx pgx.Tx) error {
				return a.rampFloatAdd(ctx, tx, o.currency, o.local, "cash-out failed: float restored", o.id, "")
			})
		}
		return false, nil
	case "cashout:refunding":
		return a.reserveSend(ctx, o, cfg, "refunded", "Your MEC was returned to your wallet.")
	}
	return false, nil
}

// reserveSend sends the order's MEC from the reserve to the donor's wallet and moves to `done` when it is in a block. It never sends twice: the
// attempt is counted before the send, a second attempt first searches the chain for the first, and a chain that cannot be searched sends a person.
func (a *App) reserveSend(ctx context.Context, o *rampOrder, cfg *treasuryConfig, done, detail string) (bool, error) {
	donorAddr, err := a.donorAddress(ctx, o.donorID)
	if err != nil {
		return a.reviewRamp(ctx, o, "the donor's wallet could not be read")
	}
	if o.reserveTx != "" {
		included, ok, err := a.txIncluded(ctx, o.reserveTx)
		if err != nil {
			return false, err
		}
		switch {
		case !included:
			return false, nil
		case ok:
			return a.rampMove(ctx, o.id, o.status, done, detail, nil)
		}
		// It failed in a block: nothing moved, so it may be sent again.
		if err := a.setRampCols(ctx, o.id, `reserve_tx=NULL`); err != nil {
			return false, err
		}
		return false, nil
	}
	if o.attempts >= rampMaxAttempts {
		return a.reviewRamp(ctx, o, fmt.Sprintf("the send failed %d times", o.attempts))
	}
	cl, err := a.reserveClient(ctx, cfg)
	if err != nil {
		return a.reviewRamp(ctx, o, err.Error())
	}
	if o.attempts > 0 {
		h, err := a.findTransfer(ctx, cl, cfg, cl.Address(), donorAddr, o.units)
		if err != nil {
			return a.reviewRamp(ctx, o, "an earlier send may have landed and the chain cannot be searched to tell")
		}
		if h != "" {
			return true, a.setRampCols(ctx, o.id, `reserve_tx=$2`, h) // found: the next step confirms it, and nothing is sent again
		}
	}
	funds, err := a.fundsFor(ctx, cfg, cl.Address(), o.units)
	if err != nil {
		return false, err
	}
	if !funds.enough() {
		return false, a.tx(ctx, func(tx pgx.Tx) error { // wait for the reserve to be topped up; say so once
			return a.rampEventOnce(ctx, tx, o.id, "reserve_low", "The charity's reserve is low; this will go through once it is topped up.")
		})
	}
	if err := a.setRampCols(ctx, o.id, `attempts=attempts+1`); err != nil {
		return false, err
	}
	hash, out, err := sendAsset(ctx, cl, cfg, donorAddr, o.units)
	switch out {
	case sentOK:
		if err := a.setRampCols(ctx, o.id, `reserve_tx=$2`, hash); err != nil {
			return false, err
		}
		return a.rampMove(ctx, o.id, o.status, done, detail, nil)
	case sentPending:
		return false, a.setRampCols(ctx, o.id, `reserve_tx=$2`, hash)
	case sentAmbiguous:
		return a.reviewRamp(ctx, o, "a send may be pending: "+errString(err))
	}
	log.Printf("ramp: %s: send did not go through: %v", o.id, err)
	return false, nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (a *App) rampEventOnce(ctx context.Context, tx pgx.Tx, id, kind, detail string) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM ramp_events WHERE order_id=$1 AND kind=$2`, id, kind).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	return a.rampEvent(ctx, tx, id, kind, detail)
}

// cashoutLanded confirms the donor's MEC reached the reserve, then the order moves on to be paid.
func (a *App) cashoutLanded(ctx context.Context, o *rampOrder, cfg *treasuryConfig) (bool, error) {
	if o.walletTx == "" {
		if time.Since(o.created) < 3*time.Minute {
			return false, nil
		}
		// The order was made and the process stopped before the hash was kept: look for the transfer on the chain.
		resv, _, err := a.reserveAddress(ctx)
		if err != nil {
			return false, err
		}
		donorAddr, err := a.donorAddress(ctx, o.donorID)
		if err != nil {
			return false, err
		}
		cl, err := a.donorWalletClient(ctx, o.donorID, cfg)
		if err != nil {
			return a.reviewRamp(ctx, o, "the wallet could not be opened")
		}
		h, err := a.findTransfer(ctx, cl, cfg, donorAddr, resv, o.units)
		if err != nil {
			return a.reviewRamp(ctx, o, "the wallet's transfer cannot be found: the chain cannot be searched")
		}
		if h == "" {
			if time.Since(o.created) > 10*time.Minute {
				return a.rampMove(ctx, o.id, "sending", "failed", "Nothing left your wallet.", nil)
			}
			return false, nil
		}
		return true, a.setRampCols(ctx, o.id, `wallet_tx=$2`, h)
	}
	included, ok, err := a.txIncluded(ctx, o.walletTx)
	if err != nil {
		return false, err
	}
	switch {
	case !included:
		if time.Since(o.updated) > 15*time.Minute {
			return a.reviewRamp(ctx, o, "the wallet's transfer has not appeared on the chain")
		}
		return false, nil
	case ok:
		return a.rampMove(ctx, o.id, "sending", "received", "Your MEC reached the charity's reserve.", nil)
	}
	return a.rampMove(ctx, o.id, "sending", "failed", "The transfer failed on the chain. Nothing left your wallet.", nil)
}

// runRamp steps every open order until ctx ends.
func (a *App) runRamp(ctx context.Context) {
	t := time.NewTicker(rampPoll)
	defer t.Stop()
	for {
		a.stepOpenRampOrders(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) stepOpenRampOrders(ctx context.Context) {
	var ids []string
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM ramp_orders WHERE status IN ('awaiting_payment','collected','sending','received','paying','refunding') ORDER BY created_at LIMIT 50`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		log.Printf("ramp: could not list: %v", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := a.stepRampOrder(cctx, id); err != nil {
			log.Printf("ramp: %s: %v", id, err)
		}
		cancel()
	}
}

// keep lib imported for the handlers in ramp_http.go
var _ = lib.EnvOr
