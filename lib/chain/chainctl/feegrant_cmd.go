package chainctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"strings"
	"time"

	"glassbox/lib/chain"
)

const feegrantUsage = `
Fee grants (a recipient pays no gas: the FUNDER account pays it, up to a limit, until a date):

  chainctl feegrant grant  --grantee ADDR --limit N --expires-in 720h [--yes]
  chainctl feegrant revoke --grantee ADDR [--yes]

N is in base units of ME_FEE_DENOM and may not exceed FEEGRANT_MAX_UMEC (required, no default). A grant runs at most
366 days; the Hub refuses a second grant to the same grantee until the first is revoked. Nothing is sent without --yes:
the command prints what it would send. Signs with the FUNDER key (ME_FUNDER_KMS_KEY or ME_FUNDER_KEY_HEX).
Whether a wallet (ME Pass included) lets its user name a fee granter is not documented by Meta Earth: check before relying on it.
`

// runFeegrant implements `chainctl feegrant`.
func runFeegrant(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	if len(args) == 0 || (args[0] != "grant" && args[0] != "revoke") {
		fmt.Fprint(errOut, feegrantUsage)
		return errors.New("feegrant needs a subcommand: grant or revoke")
	}
	sub := args[0]
	fs := flag.NewFlagSet("chainctl feegrant "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, feegrantUsage) }
	grantee := fs.String("grantee", "", "the address that may spend the granter's gas")
	limit := fs.String("limit", "", "grant: the most fee the grantee may spend, in base units of ME_FEE_DENOM")
	expiresIn := fs.Duration("expires-in", 0, "grant: how long the grant lasts, e.g. 720h (at most 366 days)")
	yes := fs.Bool("yes", false, "send the transaction (without it, only print what would be sent)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*grantee) == "" {
		return errors.New("--grantee is required")
	}
	if sub == "revoke" && (*limit != "" || *expiresIn != 0) {
		return errors.New("--limit and --expires-in belong to grant")
	}
	cfg, err := chain.ConfigFromEnv(getenv, "ME_FUNDER_KMS_KEY", "ME_FUNDER_KEY_HEX")
	if err != nil {
		return err
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	if sub == "revoke" {
		fmt.Fprintf(errOut, "revoke the fee grant from %s to %s\n", client.Address(), strings.TrimSpace(*grantee))
		if !*yes {
			fmt.Fprintln(errOut, "not sent: add --yes")
			return nil
		}
		res, err := client.RevokeFee(ctx, *grantee)
		return printTx(out, res, err, "feegrant revoke")
	}

	n, ok := new(big.Int).SetString(*limit, 10)
	if !ok || n.Sign() <= 0 || strings.HasPrefix(*limit, "+") || (len(*limit) > 1 && (*limit)[0] == '0') {
		return errors.New("--limit must be a positive base-10 integer")
	}
	maxRaw := strings.TrimSpace(getenv("FEEGRANT_MAX_UMEC"))
	maxN, ok := new(big.Int).SetString(maxRaw, 10)
	if !ok || maxN.Sign() <= 0 {
		return errors.New("FEEGRANT_MAX_UMEC is required: the most any one grant may be (a positive integer, no default)")
	}
	if n.Cmp(maxN) > 0 {
		return fmt.Errorf("--limit %s is above FEEGRANT_MAX_UMEC %s", n, maxN)
	}
	if *expiresIn <= 0 {
		return errors.New("--expires-in is required (e.g. 720h)")
	}
	expires := time.Now().Add(*expiresIn)
	fmt.Fprintf(errOut, "grant %s %s of fees from %s to %s until %s\n", n, cfg.FeeDenom, client.Address(), strings.TrimSpace(*grantee), expires.UTC().Format(time.RFC3339))
	if !*yes {
		fmt.Fprintln(errOut, "not sent: add --yes")
		return nil
	}
	res, err := client.GrantFee(ctx, *grantee, chain.Coin{Denom: cfg.FeeDenom, Amount: n.String()}, expires)
	return printTx(out, res, err, "feegrant grant")
}

func printTx(out io.Writer, res *chain.TxResult, err error, what string) error {
	if err != nil {
		if res != nil {
			return fmt.Errorf("%s: %w (tx %s)", what, err, res.Hash)
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	fmt.Fprintln(out, res.Hash)
	return nil
}
