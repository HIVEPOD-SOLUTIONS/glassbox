package chainctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"strings"

	"glassbox/lib/chain"
)

const stablecoinUsage = `
Test stablecoin (an MRC20 token), at ME_STABLECOIN_CONTRACT (printed by deploy). Signs with ME_ADMIN_KMS_KEY or ME_ADMIN_KEY_HEX:
  chainctl stablecoin info
  chainctl stablecoin balance --address <addr>
  chainctl stablecoin mint     --to <addr> --amount <base units> [--yes]    (the token's minter only; 1000000 base units = 1 token = 1 US dollar)
  chainctl stablecoin transfer --to <addr> --amount <base units> [--yes]
`

func positiveAmount(s string) error {
	if n, ok := new(big.Int).SetString(s, 10); !ok || n.Sign() <= 0 || strings.HasPrefix(s, "+") || (len(s) > 1 && s[0] == '0') {
		return errors.New("--amount must be a positive base-10 integer")
	}
	return nil
}

func runStablecoin(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(errOut, stablecoinUsage)
		if len(args) == 0 {
			return errors.New("stablecoin needs a subcommand")
		}
		return flag.ErrHelp
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("chainctl stablecoin "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, stablecoinUsage) }
	to := fs.String("to", "", "recipient address")
	addr := fs.String("address", "", "address to read")
	amount := fs.String("amount", "", "amount in base units (6 decimals)")
	yes := yesFlag(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg, token, err := configFromEnvFor(getenv, "ME_STABLECOIN_CONTRACT")
	if err != nil {
		return err
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	switch sub {
	case "info":
		in, err := client.Cw20TokenInfo(ctx, token)
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(map[string]any{"contract": token, "name": in.Name, "symbol": in.Symbol, "decimals": in.Decimals, "total_supply": in.TotalSupply}, "", "  ")
		fmt.Fprintln(out, string(b))
		return nil
	case "balance":
		if *addr == "" {
			return errors.New("--address is required")
		}
		bal, err := client.Cw20Balance(ctx, token, *addr)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, bal)
		return nil
	case "mint", "transfer":
		if *to == "" {
			return errors.New("--to is required")
		}
		if err := positiveAmount(*amount); err != nil {
			return err
		}
		var msg []byte
		if sub == "mint" {
			msg, err = chain.Cw20MintMsg(*to, *amount)
		} else {
			msg, err = chain.Cw20TransferMsg(*to, *amount)
		}
		if err != nil {
			return err
		}
		if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "contract: "+token, "action:   stablecoin "+sub+" "+*amount+" to "+*to); err != nil {
			return err
		}
		hash, err := client.Execute(ctx, token, msg, nil)
		if err != nil {
			return fmt.Errorf("stablecoin %s: %w", sub, err)
		}
		fmt.Fprintln(out, hash)
		return nil
	}
	fmt.Fprint(errOut, stablecoinUsage)
	return fmt.Errorf("unknown stablecoin subcommand %q", sub)
}
