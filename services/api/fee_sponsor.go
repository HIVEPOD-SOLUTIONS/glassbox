package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib/chain"
)

// Covering a donor wallet's network fee. When the treasury holds a stablecoin (or any coin that is not the fee coin), a donor's wallet needs a little of
// the fee coin as well as the asset, and a donor who only has the asset cannot send it. The charity's ramp reserve wallet can cover that, two ways:
//
//	grant  the reserve grants the wallet a fee allowance (cosmos feegrant). No funds move; the chain charges the reserve for each fee, up to the limit.
//	drip   the reserve sends the wallet a small amount of the fee coin.
//
// Either way the donor asks for nothing: it happens when they are about to pay and are short of the fee coin. It is bounded three ways: the units per
// donor, a cooldown between two for one donor, and a daily total across all donors. Each is a row written before anything is sent, so a stop never
// sends twice.

const (
	sponsorCooldown = time.Hour
	sponsorDefaultN = 50 // a grant's limit, in fees
	dripDefaultN    = 20 // a drip's size, in fees
	dailyDefaultN   = 5000
)

type feeSponsor struct {
	mode       string // "", "grant" or "drip"
	units      *big.Int
	grantTerm  time.Duration
	dailyUnits *big.Int
}

func (s feeSponsor) on() bool { return s.mode != "" }

// feeSponsorFromEnv reads DONOR_FEE_SPONSOR (grant|drip, default off), DONOR_FEE_SPONSOR_UNITS (the grant's limit or the drip, in fee-coin base units),
// DONOR_FEE_GRANT_DAYS (how long a grant lasts, default 30, at most 365) and DONOR_FEE_SPONSOR_DAILY_UNITS (the total sponsored per day).
func feeSponsorFromEnv(getenv func(string) string, feeAmount string) (feeSponsor, error) {
	s := feeSponsor{mode: strings.ToLower(strings.TrimSpace(getenv("DONOR_FEE_SPONSOR")))}
	switch s.mode {
	case "", "off":
		return feeSponsor{}, nil
	case "grant", "drip":
	default:
		return feeSponsor{}, errors.New("DONOR_FEE_SPONSOR must be grant, drip or empty")
	}
	fee, _ := new(big.Int).SetString(feeAmount, 10)
	if fee.Sign() <= 0 {
		return feeSponsor{}, errors.New("DONOR_FEE_SPONSOR needs ME_FEE_AMOUNT above zero")
	}
	n := int64(sponsorDefaultN)
	if s.mode == "drip" {
		n = dripDefaultN
	}
	s.units = new(big.Int).Mul(fee, big.NewInt(n))
	s.dailyUnits = new(big.Int).Mul(fee, big.NewInt(dailyDefaultN))
	for _, f := range []struct {
		name string
		dst  **big.Int
	}{{"DONOR_FEE_SPONSOR_UNITS", &s.units}, {"DONOR_FEE_SPONSOR_DAILY_UNITS", &s.dailyUnits}} {
		if v := strings.TrimSpace(getenv(f.name)); v != "" {
			x, ok := new(big.Int).SetString(v, 10)
			if !ok || x.Sign() <= 0 || !uintDigitsRe.MatchString(v) {
				return feeSponsor{}, fmt.Errorf("%s must be a positive integer", f.name)
			}
			*f.dst = x
		}
	}
	if s.units.Cmp(fee) < 0 {
		return feeSponsor{}, errors.New("DONOR_FEE_SPONSOR_UNITS is smaller than one fee: it would cover nothing")
	}
	if s.dailyUnits.Cmp(s.units) < 0 {
		return feeSponsor{}, errors.New("DONOR_FEE_SPONSOR_DAILY_UNITS is smaller than one sponsorship")
	}
	days := 30
	if v := strings.TrimSpace(getenv("DONOR_FEE_GRANT_DAYS")); v != "" {
		d, err := strconv.Atoi(v)
		if err != nil || d < 1 || d > 365 {
			return feeSponsor{}, errors.New("DONOR_FEE_GRANT_DAYS must be 1 to 365")
		}
		days = d
	}
	s.grantTerm = time.Duration(days) * 24 * time.Hour
	return s, nil
}

// sponsorOn says whether a donor wallet's fee can be covered for this treasury: a sponsor is set, and the fee is a coin of its own.
func (a *App) sponsorOn(cfg *treasuryConfig) bool {
	return a.donors != nil && a.donors.chain != nil && a.donors.chain.sponsor.on() && a.donors.chain.separateFee(cfg)
}

// feeGrantFrom is the address whose grant pays a donor wallet's fees: the ramp reserve. "" when there is none or grants are not the mode.
func (a *App) feeGrantFrom(ctx context.Context) string {
	if a.donors == nil || a.donors.chain.sponsor.mode != "grant" || !a.rampOn() {
		return ""
	}
	addr, _, err := a.reserveAddress(ctx)
	if err != nil {
		return ""
	}
	return addr
}

// feeGrantCovers reports whether the reserve's grant to addr can pay at least one more fee.
func (a *App) feeGrantCovers(ctx context.Context, cfg *treasuryConfig, addr string, fee *big.Int) bool {
	granter := a.feeGrantFrom(ctx)
	if granter == "" || !a.donors.chain.separateFee(cfg) {
		return false
	}
	feeCoin, err := a.donors.chain.feeCoin(cfg)
	if err != nil {
		return false
	}
	code, body, err := a.chainVerify.get(ctx, chain.FeeAllowancePath(granter, addr))
	if err != nil {
		return false
	}
	al, err := chain.ParseFeeAllowance(code, body, granter, addr)
	if err != nil || al == nil {
		return false
	}
	if !al.Expires.IsZero() && time.Until(al.Expires) < 10*time.Minute {
		return false
	}
	if al.SpendLimit.Denom == "" { // no limit recorded: unlimited on chain
		return true
	}
	rem, ok := new(big.Int).SetString(al.SpendLimit.Amount, 10)
	return ok && al.SpendLimit.Denom == feeCoin && rem.Cmp(fee) >= 0
}

// sponsorFee covers the fee for a donor wallet that is short of the fee coin, if a sponsor is set. It is best effort: a refusal or a failure is
// logged and the caller carries on to say, in its own words, what the wallet lacks.
func (a *App) sponsorFee(ctx context.Context, cfg *treasuryConfig, donorID, addr string) {
	if !a.sponsorOn(cfg) {
		return
	}
	sp := a.donors.chain.sponsor
	fee, _ := new(big.Int).SetString(a.donors.chain.feeAmount, 10)
	feeCoin, err := a.donors.chain.feeCoin(cfg)
	if err != nil {
		return
	}
	// Does the wallet need it? A grant that can pay another fee, or enough of the fee coin for a few, means no.
	if sp.mode == "grant" {
		if a.feeGrantCovers(ctx, cfg, addr, fee) {
			return
		}
	}
	bal, err := a.chainVerify.bankBalance(ctx, addr, feeCoin)
	if err != nil {
		return
	}
	if bal.Cmp(new(big.Int).Mul(fee, big.NewInt(2))) >= 0 {
		return
	}
	resv, paused, err := a.reserveAddress(ctx)
	if err != nil || paused {
		return
	}
	id := newToken("fsp_")
	var skip string
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 5))`, "fee-sponsor:"+donorID); err != nil {
			return err
		}
		var blocked int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM donor_fee_sponsorships WHERE donor_id=$1 AND (status IN ('sending','needs_review') OR created_at > now() - make_interval(secs => $2))`,
			donorID, sponsorCooldown.Seconds()).Scan(&blocked); err != nil {
			return err
		}
		if blocked > 0 {
			skip = "one was made for this donor recently, or is waiting for a person to look at it"
			return nil
		}
		var today string
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(units),0)::text FROM donor_fee_sponsorships WHERE charity_id=$1 AND status IN ('sending','done','needs_review') AND created_at > date_trunc('day', now())`, a.charityID).Scan(&today); err != nil {
			return err
		}
		used, _ := new(big.Int).SetString(today, 10)
		if used.Add(used, sp.units).Cmp(sp.dailyUnits) > 0 {
			skip = "the day's limit is reached"
			return nil
		}
		_, err := tx.Exec(ctx, `INSERT INTO donor_fee_sponsorships (id, charity_id, donor_id, kind, units, status) VALUES ($1,$2,$3,$4,$5::numeric,'sending')`, id, a.charityID, donorID, sp.mode, sp.units.String())
		return err
	})
	if err != nil {
		log.Printf("fee sponsor: %s: %v", donorID, err)
		return
	}
	if skip != "" {
		log.Printf("fee sponsor: %s: not covered: %s", donorID, skip)
		return
	}
	cl, err := a.reserveClient(ctx, cfg)
	if err != nil || cl.Address() != resv {
		a.endSponsorship(ctx, id, "failed", "", "the reserve wallet could not be opened")
		return
	}
	if sp.mode == "drip" {
		hash, out, serr := sendCoins(ctx, cl, addr, feeCoin, sp.units)
		switch out {
		case sentOK:
			a.endSponsorship(ctx, id, "done", hash, "")
		case sentRetry:
			a.endSponsorship(ctx, id, "failed", "", errString(serr))
		default: // pending or ambiguous: a person looks; no second drip is sent meanwhile
			a.endSponsorship(ctx, id, "needs_review", hash, errString(serr))
		}
		return
	}
	// grant: the Hub refuses a second grant to the same grantee until the first is revoked, so a spent or expiring one is revoked first.
	if al, err := cl.FeeAllowance(ctx, resv, addr); err != nil {
		a.endSponsorship(ctx, id, "failed", "", "the existing grant could not be read: "+err.Error())
		return
	} else if al != nil {
		if _, err := cl.RevokeFee(ctx, addr); err != nil {
			a.endSponsorship(ctx, id, "failed", "", "the old grant could not be revoked: "+err.Error())
			return
		}
	}
	res, err := cl.GrantFee(ctx, addr, chain.Coin{Denom: feeCoin, Amount: sp.units.String()}, time.Now().Add(sp.grantTerm))
	var failed *chain.TxFailedError
	switch {
	case err == nil:
		a.endSponsorship(ctx, id, "done", res.Hash, "")
	case errors.As(err, &failed) && !failed.Ambiguous():
		a.endSponsorship(ctx, id, "failed", "", err.Error())
	default:
		hash := ""
		if res != nil {
			hash = res.Hash
		}
		a.endSponsorship(ctx, id, "needs_review", hash, err.Error())
	}
}

func (a *App) endSponsorship(ctx context.Context, id, status, tx, errText string) {
	if status == "failed" || status == "needs_review" {
		log.Printf("fee sponsor: %s: %s: %s", id, status, errText)
	}
	if err := a.tx(ctx, func(t pgx.Tx) error {
		_, err := t.Exec(ctx, `UPDATE donor_fee_sponsorships SET status=$2, tx=$3, error=$4 WHERE id=$1`, id, status, strings.ToUpper(tx), truncate(errText, 300))
		return err
	}); err != nil {
		log.Printf("fee sponsor: %s: could not record %s: %v", id, status, err)
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
