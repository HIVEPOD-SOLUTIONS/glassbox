package syncer

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"glassbox/lib/chain"
)

// reconcileFunding tops up the allowlisted fee accounts (the gateway's and FUND_ADDRESSES). The
// targets come only from configuration, never from the log or the API; every rule is enforced by
// chain.Funder, which `chainctl fund` shares.
func (s *Syncer) reconcileFunding(ctx context.Context) error {
	if s.funder == nil {
		return nil
	}
	send, paused := s.canSend()
	planned := new(big.Int) // what dry-run or paused plans would already have spent
	var errs []error
	for _, to := range s.funder.Policy.Allowed {
		plan, err := s.funder.PlanTopUp(ctx, to, planned)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		switch {
		case plan.Err != nil:
			s.run.c.FundingRefused++
			kind := "funding_refused"
			if errors.Is(plan.Err, chain.ErrBudgetExceeded) {
				kind = "funding_budget"
			} else if errors.Is(plan.Err, chain.ErrReserveBreached) {
				kind = "funder_reserve"
			}
			s.raise(kind, to, fmt.Sprintf("%s needs fee money (balance %s) but it is not sent: %v", to, plan.Balance, plan.Err))
		case !plan.Send:
			// above the minimum
		case !send:
			s.run.c.WouldFund++
			planned.Add(planned, plan.Amount)
			s.run.pending = append(s.run.pending, fmt.Sprintf("fund %s with %s%s%s", to, plan.Amount, s.funder.Policy.Denom, s.why(paused)))
			s.Logf("%s: would send %s%s to %s (balance %s, minimum %s)", s.mode(paused), plan.Amount, s.funder.Policy.Denom, to, plan.Balance, s.funder.Policy.Min)
		default:
			res, err := s.funder.Fund(ctx, to, plan.Amount)
			if res != nil {
				s.account(res)
			}
			switch {
			case err == nil:
				s.run.c.Funded++
			case errors.Is(err, chain.ErrBudgetExceeded), errors.Is(err, chain.ErrReserveBreached):
				s.run.c.FundingRefused++
				s.raise("funding_budget", to, fmt.Sprintf("%s: %v", to, err))
			default:
				errs = append(errs, fmt.Errorf("fund %s: %w", to, err))
			}
		}
	}
	if b, err := s.funder.Client.Balance(ctx, s.funder.Client.Address(), s.funder.Policy.Denom); err == nil {
		s.funderBal = b.String()
	}
	return errors.Join(errs...)
}
