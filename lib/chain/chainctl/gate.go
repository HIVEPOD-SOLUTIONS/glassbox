package chainctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"glassbox/lib/chain"
)

// gateSend is the one gate every raw sending command (treasury/anchor/delegations admin, migrate,
// multisig propose/vote/execute/close, register/revoke-delegation, fund, feegrant) passes before it signs.
// It prints the plan (chain id, sender, then the caller's lines naming the contract and the action) to
// errOut, then runs the read-only chain check: ME_EXPECT_CHAIN_ID is required (no default) and the node's
// reported network must equal it. Only with yes does it return nil; otherwise it returns "not sent: add --yes"
// (non-zero, like deploy) and nothing was signed or broadcast.
func gateSend(ctx context.Context, cl *chain.Client, cfg chain.Config, getenv func(string) string, yes bool, errOut io.Writer, lines ...string) error {
	fmt.Fprintf(errOut, "plan:\n  chain id: %s\n  sender:   %s\n", cfg.ChainID, cl.Address())
	for _, l := range lines {
		fmt.Fprintf(errOut, "  %s\n", l)
	}
	if _, err := checkChainID(ctx, cl, "ME_EXPECT_CHAIN_ID", strings.TrimSpace(getenv("ME_EXPECT_CHAIN_ID")), cfg.ChainID); err != nil {
		return err
	}
	if !yes {
		return errors.New("not sent: add --yes")
	}
	return nil
}

// yesFlag registers the shared --yes flag.
func yesFlag(fs interface {
	Bool(name string, value bool, usage string) *bool
}) *bool {
	return fs.Bool("yes", false, "send the transaction (without it, only print the plan)")
}
