package chainctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"strings"

	"glassbox/lib/chain"
)

const fundUsage = `
Manual fee funding (the same rules as services/chainsync's automatic funding):

  chainctl fund --to ADDR --amount N       (N in base units of ME_FEE_DENOM)

Signs with the FUNDER key (ME_FUNDER_KMS_KEY or ME_FUNDER_KEY_HEX; not the admin key) and sends only to the allowlist:
the gateway's address (ME_GATEWAY_ADDRESS, or derived from the public key of ME_AGENT_KMS_KEY) and FUND_ADDRESSES.
The rolling 24-hour budget (FUND_DAILY_BUDGET_UMEC) and the funder reserve (FUND_FUNDER_RESERVE_UMEC) apply, and the budget
is shared with chainsync through the ledger in CHAINSYNC_DATA_DIR, so run it where chainsync's data directory is mounted.
Also required: FUND_MIN_UMEC and FUND_TOPUP_UMEC (read, not used by this command), and the six chain variables.
`

// runFund implements `chainctl fund`.
func runFund(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("chainctl fund", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, fundUsage) }
	to := fs.String("to", "", "recipient address (must be on the allowlist)")
	amount := fs.String("amount", "", "amount in base units of ME_FEE_DENOM")
	yes := yesFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*to) == "" {
		return errors.New("--to is required")
	}
	n, ok := new(big.Int).SetString(*amount, 10)
	if !ok || n.Sign() <= 0 || strings.HasPrefix(*amount, "+") || (len(*amount) > 1 && (*amount)[0] == '0') {
		return errors.New("--amount must be a positive base-10 integer")
	}
	cfg, err := chain.ConfigFromEnv(getenv, "ME_FUNDER_KMS_KEY", "ME_FUNDER_KEY_HEX")
	if err != nil {
		return err
	}
	gw, err := chain.GatewayAddressFromEnv(ctx, getenv, cfg.Bech32Prefix, nil)
	if err != nil {
		return err
	}
	pol, err := chain.FundingPolicyFromEnv(getenv, cfg.FeeDenom, cfg.Bech32Prefix, gw)
	if err != nil {
		return err
	}
	dir := strings.TrimSpace(getenv("CHAINSYNC_DATA_DIR"))
	if dir == "" {
		return errors.New("CHAINSYNC_DATA_DIR is required (the funding budget ledger lives there)")
	}
	ledger, err := chain.OpenLedger(dir)
	if err != nil {
		return err
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "action:   fund "+n.String()+" "+cfg.FeeDenom+" to "+strings.TrimSpace(*to)); err != nil {
		return err
	}
	f := &chain.Funder{Client: client, Policy: pol, Ledger: ledger, Logf: func(format string, a ...any) { fmt.Fprintf(errOut, "chainctl fund: "+format+"\n", a...) }}
	res, err := f.Fund(ctx, strings.TrimSpace(*to), n)
	if err != nil {
		if res != nil {
			return fmt.Errorf("fund: %w (tx %s)", err, res.Hash)
		}
		return fmt.Errorf("fund: %w", err)
	}
	fmt.Fprintln(out, res.Hash)
	return nil
}
