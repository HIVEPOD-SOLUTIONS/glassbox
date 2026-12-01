package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Fee-account funding. A funder account pays small amounts of the fee denom to a fixed allowlist
// of accounts (the gateway's, the anchor operator's) so they can keep paying transaction fees.
// The rules live here, in one place, so the reconciler (services/chainsync) and `chainctl fund`
// cannot disagree:
//
//   - only addresses on the allowlist are ever paid, nothing read from a log or an API;
//   - everything sent in any rolling 24 hours stays within a budget, kept in a file so a restart
//     (or a second process) cannot reset it;
//   - the funder never goes below a reserve (the fee of the send itself included).

// Errors a send is refused with. They are checked before anything is signed.
var (
	ErrNotAllowlisted   = errors.New("the address is not on the funding allowlist")
	ErrBudgetExceeded   = errors.New("the rolling 24-hour funding budget would be exceeded")
	ErrReserveBreached  = errors.New("the funder would fall below its reserve")
	ErrFunderUnreadable = errors.New("cannot read the funder's balance")
)

// FundingPolicy is the whole rule set. Every number is required: there are no defaults.
type FundingPolicy struct {
	Denom       string
	Min         *big.Int // a target below this is topped up
	TopUp       *big.Int // what one top-up sends
	DailyBudget *big.Int // most that may be sent in any rolling 24 hours
	Reserve     *big.Int // the funder keeps at least this much after a send and its fee
	Allowed     []string // the only addresses ever paid
}

func parseAmountVar(getenv func(string) string, name string, allowZero bool) (*big.Int, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return nil, fmt.Errorf("%s is required (no default)", name)
	}
	if !isDigits(v) || (len(v) > 1 && v[0] == '0') {
		return nil, fmt.Errorf("%s must be a base-10 integer without a sign or leading zeros", name)
	}
	n, _ := new(big.Int).SetString(v, 10)
	if n.BitLen() > 128 {
		return nil, fmt.Errorf("%s does not fit in 128 bits", name)
	}
	if n.Sign() == 0 && !allowZero {
		return nil, fmt.Errorf("%s must be above zero", name)
	}
	return n, nil
}

// FundingPolicyFromEnv reads FUND_MIN_UMEC, FUND_TOPUP_UMEC, FUND_DAILY_BUDGET_UMEC and
// FUND_FUNDER_RESERVE_UMEC (all required, no defaults; the reserve may be 0) and FUND_ADDRESSES
// (optional comma list). The allowlist is gateway plus FUND_ADDRESSES; every address must carry
// the chain's bech32 prefix.
func FundingPolicyFromEnv(getenv func(string) string, denom, prefix, gateway string) (FundingPolicy, error) {
	var p FundingPolicy
	var err error
	p.Denom = denom
	if p.Min, err = parseAmountVar(getenv, "FUND_MIN_UMEC", false); err != nil {
		return p, err
	}
	if p.TopUp, err = parseAmountVar(getenv, "FUND_TOPUP_UMEC", false); err != nil {
		return p, err
	}
	if p.DailyBudget, err = parseAmountVar(getenv, "FUND_DAILY_BUDGET_UMEC", false); err != nil {
		return p, err
	}
	if p.Reserve, err = parseAmountVar(getenv, "FUND_FUNDER_RESERVE_UMEC", true); err != nil {
		return p, err
	}
	if p.TopUp.Cmp(p.DailyBudget) > 0 {
		return p, errors.New("FUND_TOPUP_UMEC is larger than FUND_DAILY_BUDGET_UMEC: no top-up could ever be sent")
	}
	seen := map[string]bool{}
	add := func(a, what string) error {
		if err := CheckBech32(a, prefix); err != nil {
			return fmt.Errorf("%s %w", what, err)
		}
		if !seen[a] {
			seen[a] = true
			p.Allowed = append(p.Allowed, a)
		}
		return nil
	}
	if err := add(gateway, EnvGatewayAddress); err != nil {
		return p, err
	}
	for _, a := range strings.Split(getenv("FUND_ADDRESSES"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			if err := add(a, "FUND_ADDRESSES entry "+a); err != nil {
				return p, err
			}
		}
	}
	return p, nil
}

// IsAllowed reports whether addr is on the allowlist.
func (p FundingPolicy) IsAllowed(addr string) bool {
	for _, a := range p.Allowed {
		if a == addr {
			return true
		}
	}
	return false
}

// ---- the budget ledger ----

// LedgerFile is the file name inside the data directory.
const LedgerFile = "funding-ledger.json"

const budgetWindow = 24 * time.Hour

// LedgerEntry is one send, recorded BEFORE it is attempted (so a crash after broadcasting still
// counts against the budget) and kept for 24 hours.
type LedgerEntry struct {
	ID     string `json:"id"`
	Unix   int64  `json:"unix"`
	To     string `json:"to"`
	Amount string `json:"amount"`
	Tx     string `json:"tx,omitempty"`
}

// Ledger is the file-backed record of recent sends. Safe for concurrent use inside a process, and
// across processes through an advisory file lock.
type Ledger struct {
	dir string
	mu  sync.Mutex
}

// OpenLedger uses dir (created if missing) for the ledger file.
func OpenLedger(dir string) (*Ledger, error) {
	if dir == "" {
		return nil, errors.New("a data directory is required for the funding ledger")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("funding ledger: %w", err)
	}
	return &Ledger{dir: dir}, nil
}

func (l *Ledger) path() string { return filepath.Join(l.dir, LedgerFile) }

func (l *Ledger) load(now time.Time) ([]LedgerEntry, error) {
	b, err := os.ReadFile(l.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("funding ledger: %w", err)
	}
	var f struct {
		Sends []LedgerEntry `json:"sends"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		// A damaged ledger must never be read as "nothing sent": refuse until a human looks.
		return nil, fmt.Errorf("funding ledger %s is unreadable (%v): refusing to send until it is repaired or removed", l.path(), err)
	}
	var keep []LedgerEntry
	for _, e := range f.Sends {
		if now.Sub(time.Unix(e.Unix, 0)) < budgetWindow {
			keep = append(keep, e)
		}
	}
	return keep, nil
}

func (l *Ledger) save(entries []LedgerEntry) error {
	b, err := json.MarshalIndent(map[string]any{"sends": entries}, "", " ")
	if err != nil {
		return err
	}
	tmp := l.path() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return fmt.Errorf("funding ledger: %w", err)
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return fmt.Errorf("funding ledger: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("funding ledger: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("funding ledger: %w", err)
	}
	return os.Rename(tmp, l.path())
}

// locked runs fn with the in-process mutex and the cross-process file lock held.
func (l *Ledger) locked(fn func() error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	unlock, err := lockFile(filepath.Join(l.dir, LedgerFile+".lock"))
	if err != nil {
		return fmt.Errorf("funding ledger: %w", err)
	}
	defer unlock()
	return fn()
}

func sumAmounts(entries []LedgerEntry) *big.Int {
	t := new(big.Int)
	for _, e := range entries {
		n, ok := new(big.Int).SetString(e.Amount, 10)
		if !ok {
			continue
		}
		t.Add(t, n)
	}
	return t
}

// Used is the total sent (or being sent) in the 24 hours before now.
func (l *Ledger) Used(now time.Time) (*big.Int, error) {
	var used *big.Int
	err := l.locked(func() error {
		e, err := l.load(now)
		used = sumAmounts(e)
		return err
	})
	return used, err
}

// Entries returns the entries inside the window.
func (l *Ledger) Entries(now time.Time) ([]LedgerEntry, error) {
	var out []LedgerEntry
	err := l.locked(func() error {
		var err error
		out, err = l.load(now)
		return err
	})
	return out, err
}

// reserve records an intended send if it fits the budget; the check and the write happen under one lock.
func (l *Ledger) reserve(now time.Time, to string, amount, budget *big.Int) (string, error) {
	var id string
	err := l.locked(func() error {
		entries, err := l.load(now)
		if err != nil {
			return err
		}
		if new(big.Int).Add(sumAmounts(entries), amount).Cmp(budget) > 0 {
			return fmt.Errorf("%w: %s already used of %s in the last 24 hours, and this send is %s",
				ErrBudgetExceeded, sumAmounts(entries), budget, amount)
		}
		id = fmt.Sprintf("%d-%d", now.UnixNano(), len(entries))
		entries = append(entries, LedgerEntry{ID: id, Unix: now.Unix(), To: to, Amount: amount.String()})
		return l.save(entries)
	})
	return id, err
}

func (l *Ledger) update(now time.Time, id string, fn func(e []LedgerEntry) []LedgerEntry) error {
	return l.locked(func() error {
		entries, err := l.load(now)
		if err != nil {
			return err
		}
		return l.save(fn(entries))
	})
}

func (l *Ledger) settle(now time.Time, id, tx string) error {
	return l.update(now, id, func(es []LedgerEntry) []LedgerEntry {
		for i := range es {
			if es[i].ID == id {
				es[i].Tx = tx
			}
		}
		return es
	})
}

func (l *Ledger) release(now time.Time, id string) error {
	return l.update(now, id, func(es []LedgerEntry) []LedgerEntry {
		var out []LedgerEntry
		for _, e := range es {
			if e.ID != id {
				out = append(out, e)
			}
		}
		return out
	})
}

// ---- the funder ----

// FundSender is what a Funder needs from the chain Client.
type FundSender interface {
	Address() string
	Fee() Coin
	Send(ctx context.Context, to string, amount []Coin) (*TxResult, error)
	Balance(ctx context.Context, addr, denom string) (*big.Int, error)
}

var _ FundSender = (*Client)(nil)

// Funder sends fee money under a FundingPolicy and a Ledger.
type Funder struct {
	Client FundSender
	Policy FundingPolicy
	Ledger *Ledger
	Now    func() time.Time     // default time.Now
	Logf   func(string, ...any) // every send is logged here; default none
}

func (f *Funder) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *Funder) logf(format string, a ...any) {
	if f.Logf != nil {
		f.Logf(format, a...)
	}
}

// FundPlan is what PlanTopUp decided for one target.
type FundPlan struct {
	To      string
	Balance *big.Int
	Amount  *big.Int // the top-up when Send is true
	Send    bool
	Err     error // non-nil: a top-up was due but is refused (ErrBudgetExceeded, ErrReserveBreached)
}

// funderSpare is the funder's balance minus the reserve and the fee of one more send, or an error.
func (f *Funder) funderBalance(ctx context.Context) (*big.Int, error) {
	b, err := f.Client.Balance(ctx, f.Client.Address(), f.Policy.Denom)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFunderUnreadable, err)
	}
	return b, nil
}

func (f *Funder) feeAmount() *big.Int {
	n, ok := new(big.Int).SetString(f.Client.Fee().Amount, 10)
	if !ok {
		return new(big.Int)
	}
	return n
}

func (f *Funder) checkReserve(bal, amount *big.Int) error {
	need := new(big.Int).Add(amount, f.feeAmount())
	need.Add(need, f.Policy.Reserve)
	if bal.Cmp(need) < 0 {
		return fmt.Errorf("%w: balance %s, send %s + fee %s + reserve %s", ErrReserveBreached, bal, amount, f.feeAmount(), f.Policy.Reserve)
	}
	return nil
}

// PlanTopUp decides, without sending anything, whether `to` needs a top-up and whether the rules
// allow it. planned is what an earlier plan in the same pass would already have spent from the
// budget and from the funder's balance (so a dry run counts like a live run does); pass zero
// otherwise. A returned error is a failure to read the chain or the ledger, not a refusal.
func (f *Funder) PlanTopUp(ctx context.Context, to string, planned *big.Int) (FundPlan, error) {
	plan := FundPlan{To: to, Amount: new(big.Int).Set(f.Policy.TopUp)}
	if !f.Policy.IsAllowed(to) {
		plan.Err = fmt.Errorf("%w: %s", ErrNotAllowlisted, to)
		return plan, nil
	}
	bal, err := f.Client.Balance(ctx, to, f.Policy.Denom)
	if err != nil {
		return plan, fmt.Errorf("balance of %s: %w", to, err)
	}
	plan.Balance = bal
	if bal.Cmp(f.Policy.Min) >= 0 {
		return plan, nil
	}
	used, err := f.Ledger.Used(f.now())
	if err != nil {
		return plan, err
	}
	if new(big.Int).Add(new(big.Int).Add(used, planned), plan.Amount).Cmp(f.Policy.DailyBudget) > 0 {
		plan.Err = fmt.Errorf("%w: %s used of %s, this top-up is %s", ErrBudgetExceeded, new(big.Int).Add(used, planned), f.Policy.DailyBudget, plan.Amount)
		return plan, nil
	}
	fb, err := f.funderBalance(ctx)
	if err != nil {
		return plan, err
	}
	if err := f.checkReserve(new(big.Int).Sub(fb, planned), plan.Amount); err != nil {
		plan.Err = err
		return plan, nil
	}
	plan.Send = true
	return plan, nil
}

// Fund sends amount to `to` after every rule has been checked again: allowlist, budget (recorded
// before the send, under a file lock) and reserve. It is what a live top-up and `chainctl fund` use.
func (f *Funder) Fund(ctx context.Context, to string, amount *big.Int) (*TxResult, error) {
	if amount == nil || amount.Sign() <= 0 {
		return nil, errors.New("the amount must be above zero")
	}
	if !f.Policy.IsAllowed(to) {
		return nil, fmt.Errorf("%w: %s", ErrNotAllowlisted, to)
	}
	fb, err := f.funderBalance(ctx)
	if err != nil {
		return nil, err
	}
	if err := f.checkReserve(fb, amount); err != nil {
		return nil, err
	}
	now := f.now()
	id, err := f.Ledger.reserve(now, to, amount, f.Policy.DailyBudget)
	if err != nil {
		return nil, err
	}
	res, err := f.Client.Send(ctx, to, []Coin{{Denom: f.Policy.Denom, Amount: amount.String()}})
	var notIncluded *NotIncludedError
	switch {
	case err == nil:
		_ = f.Ledger.settle(f.now(), id, res.Hash)
		f.logf("funded %s with %s%s from %s, tx %s", to, amount, f.Policy.Denom, f.Client.Address(), res.Hash)
		return res, nil
	case res == nil && !errors.As(err, &notIncluded) && isDefinitelyNotSent(err):
		// nothing reached the chain: the budget is not spent
		_ = f.Ledger.release(f.now(), id)
		return nil, err
	case res == nil && !errors.As(err, &notIncluded):
		// An error with no hash is not proof that the node never took the transaction: a timeout or a
		// dropped connection after the node accepted it looks exactly like this. The send stays counted
		// against the budget (the reservation is kept), so repeated ambiguous errors cannot spend more
		// than the budget by each looking like "nothing happened".
		f.logf("funding %s with %s%s: outcome unknown, counted against the budget: %v", to, amount, f.Policy.Denom, err)
		return nil, err
	default:
		// a hash exists (failed in a block, or not seen in time): keep it counted
		if res != nil {
			_ = f.Ledger.settle(f.now(), id, res.Hash)
		}
		f.logf("funding %s with %s%s: tx %s not confirmed: %v", to, amount, f.Policy.Denom, hashOf(res), err)
		return res, err
	}
}

// isDefinitelyNotSent: the error says the transaction never left (the account could not be read or
// the transaction not built) or was refused at broadcast for a reason that does not mean a copy is
// already waiting (a fee or signature problem, not "already in cache" or a sequence mismatch).
func isDefinitelyNotSent(err error) bool {
	var notSent *NotSentError
	if errors.As(err, &notSent) {
		return true
	}
	var failed *TxFailedError
	return errors.As(err, &failed) && failed.Rejected && !failed.Ambiguous()
}
