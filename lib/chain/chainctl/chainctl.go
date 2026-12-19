// Package chainctl implements the chainctl command (see ../cmd/chainctl) so it can be tested, and
// driven against a simulated chain, from other packages. chainctl is the charity administrator's tool for the delegations contract on ME Network:
// it registers and revokes agent delegations on chain.
//
// It is meant to run on the administrator's own machine. The admin key (an AWS KMS key named by
// ME_ADMIN_KMS_KEY, or ME_ADMIN_KEY_HEX in development) must never be given to the API server,
// the gateway or any agent: whoever holds it can register or revoke delegations, and so decides
// what the agents may spend.
package chainctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcutil/bech32"

	"glassbox/lib/chain"
)

// Main runs chainctl with the process's arguments and environment and returns the exit code.
func Main() int {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "chainctl:", err)
			return 1
		}
	}
	return 0
}

// Run executes one chainctl invocation. Everything it needs comes in as arguments.
func Run(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	return run(ctx, args, getenv, out, errOut)
}

const usage = `chainctl: register and revoke agent delegations on the glassbox-delegations contract.

Run this on the charity administrator's own machine. The admin key (ME_ADMIN_KMS_KEY or ME_ADMIN_KEY_HEX) must NOT be
set on the API server, the gateway or anywhere an agent can reach: it decides what agents may spend.
Keep it out of shell history (export it from a password manager or a file with tight permissions).

Usage:
  chainctl address            (prints the deployer account's address, no network)
  chainctl register-delegation --id ID --agent-address ADDR --token-hash sha256:HEX \
      --per-tx-cents N --per-period-cents N --period-secs N --expires 2027-01-31T00:00:00Z
  chainctl revoke-delegation --id ID

The token hash and caps are what the API printed when the delegation was created. The agent
address is the chain account the gateway signs payouts with (the address of the ME_AGENT_KMS_KEY / ME_AGENT_KEY_HEX key).

Every command that signs and sends a transaction (these, and treasury/anchor/delegations/migrate/multisig/fund/feegrant) first
prints a plan (chain id, sender, contract, action) to stderr and sends NOTHING unless you add --yes (without it: "not sent:
add --yes", non-zero exit). It also requires ME_EXPECT_CHAIN_ID (no default: the chain id you intend) and refuses unless it
equals ME_CHAIN_ID and the network the node at ME_REST_URL reports. address and every status command only read.

Environment (all required, no defaults: they depend on the chain; ME_EXPECT_CHAIN_ID too, for every sending command):
  ME_REST_URL  ME_CHAIN_ID  ME_BECH32_PREFIX  ME_FEE_DENOM  ME_FEE_AMOUNT  ME_GAS_LIMIT
  ME_DELEGATIONS_CONTRACT

Signing key (exactly one):
  ME_ADMIN_KMS_KEY   AWS KMS key id, ARN or alias of an ECC_SECG_P256K1 key (production; the key
                     never leaves KMS and uses the default AWS credential chain)
  ME_ADMIN_KEY_HEX   32-byte secp256k1 key, hex (local development and tests only)
  Setting both is refused. With GLASSBOX_KEY_PROVIDER=aws-kms only ME_ADMIN_KMS_KEY is accepted.

On success the transaction hash is printed to standard output once the chain reports it included.
`

var tokenHashRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// run executes one subcommand. Everything it needs comes in as arguments; it writes the result to out.
func run(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(errOut, usage, adminUsage, deployUsage, fundUsage, feegrantUsage)
		if len(args) == 0 {
			return errors.New("a subcommand is required")
		}
		return flag.ErrHelp
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "store-code", "instantiate", "deploy":
		return runDeployCmd(ctx, cmd, rest, getenv, out, errOut)
	case "address":
		return runAddress(rest, getenv, out)
	case "migrate":
		return runMigrate(ctx, rest, getenv, out, errOut)
	case "update-admin":
		return runUpdateAdmin(ctx, rest, getenv, out, errOut)
	case "multisig":
		return runMultisig(ctx, rest, getenv, out, errOut)
	case "fund":
		return runFund(ctx, rest, getenv, out, errOut)
	case "feegrant":
		return runFeegrant(ctx, rest, getenv, out, errOut)
	case "treasury", "anchor", "delegations":
		return runAdmin(ctx, cmd, rest, getenv, out, errOut)
	case "stablecoin":
		return runStablecoin(ctx, rest, getenv, out, errOut)
	}
	fs := flag.NewFlagSet("chainctl "+cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usage) }

	var (
		id, agent, tokenHash, expires string
		perTx, perPeriod, periodSecs  uint64
	)
	fs.StringVar(&id, "id", "", "delegation id (as issued by the API)")
	yes := yesFlag(fs)
	switch cmd {
	case "register-delegation":
		fs.StringVar(&agent, "agent-address", "", "chain address of the agent's account")
		fs.StringVar(&tokenHash, "token-hash", "", "sha256:<64 hex> of the delegation token")
		fs.Uint64Var(&perTx, "per-tx-cents", 0, "cap per payment, in US cents")
		fs.Uint64Var(&perPeriod, "per-period-cents", 0, "cap per period, in US cents")
		fs.Uint64Var(&periodSecs, "period-secs", 0, "length of the cap period, in seconds")
		fs.StringVar(&expires, "expires", "", "expiry, RFC 3339 (e.g. 2027-01-31T00:00:00Z)")
	case "revoke-delegation":
	default:
		fmt.Fprint(errOut, usage)
		return fmt.Errorf("unknown subcommand %q", cmd)
	}
	if err := fs.Parse(rest); err != nil {
		return err // ErrHelp or a flag error already printed
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	cfg, contract, err := configFromEnv(getenv)
	if err != nil {
		return err
	}
	if strings.TrimSpace(id) == "" {
		return errors.New("--id is required")
	}
	var msg []byte
	if cmd == "register-delegation" {
		if err := checkAddress(agent, cfg.Bech32Prefix); err != nil {
			return fmt.Errorf("--agent-address: %w", err)
		}
		if !tokenHashRE.MatchString(tokenHash) {
			return errors.New("--token-hash must be sha256: followed by 64 lowercase hex characters")
		}
		if perTx == 0 || perPeriod == 0 || periodSecs == 0 {
			return errors.New("--per-tx-cents, --per-period-cents and --period-secs are required and must be above zero")
		}
		if perTx > perPeriod {
			return errors.New("--per-tx-cents cannot exceed --per-period-cents")
		}
		exp, err := time.Parse(time.RFC3339, expires)
		if err != nil {
			return errors.New("--expires must be an RFC 3339 time such as 2027-01-31T00:00:00Z")
		}
		if !exp.After(time.Now()) {
			return errors.New("--expires is in the past")
		}
		msg, err = chain.RegisterMsg(id, agent, tokenHash, chain.Caps{PerTxCents: perTx, PerPeriodCents: perPeriod, PeriodSecs: periodSecs}, exp)
		if err != nil {
			return err
		}
	} else {
		if msg, err = chain.RevokeMsg(id); err != nil {
			return err
		}
	}

	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "contract: "+contract, "action:   "+cmd+" "+string(msg)); err != nil {
		return err
	}
	hash, err := client.Execute(ctx, contract, msg, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	fmt.Fprintln(out, hash)
	return nil
}

// checkAddress makes sure addr is a bech32 address with the configured prefix, so a typo or an
// address from another chain is caught before a transaction is paid for.
func checkAddress(addr, prefix string) error {
	if addr == "" {
		return errors.New("is required")
	}
	hrp, _, err := bech32.DecodeToBase256(addr)
	if err != nil {
		return errors.New("is not a valid bech32 address")
	}
	if hrp != prefix {
		return fmt.Errorf("has prefix %q but ME_BECH32_PREFIX is %q", hrp, prefix)
	}
	return nil
}

// configFromEnv reads the chain configuration. Errors name the variable and never repeat a value
// (ME_ADMIN_KEY_HEX is a private key).
func configFromEnv(getenv func(string) string) (chain.Config, string, error) {
	return configFromEnvFor(getenv, "ME_DELEGATIONS_CONTRACT")
}

// configFromEnvFor is configFromEnv for the contract named by contractVar.
func configFromEnvFor(getenv func(string) string, contractVar string) (chain.Config, string, error) {
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("%s is required (no default: it depends on the chain)", name)
		}
		return v, nil
	}
	var v struct{ rest, id, prefix, denom, fee, gas, contract string }
	for _, f := range []struct {
		name string
		dst  *string
	}{{"ME_REST_URL", &v.rest}, {"ME_CHAIN_ID", &v.id}, {"ME_BECH32_PREFIX", &v.prefix}, {"ME_FEE_DENOM", &v.denom},
		{"ME_FEE_AMOUNT", &v.fee}, {"ME_GAS_LIMIT", &v.gas}, {contractVar, &v.contract}} {
		s, err := need(f.name)
		if err != nil {
			return chain.Config{}, "", err
		}
		*f.dst = s
	}
	gas, err := strconv.ParseUint(v.gas, 10, 64)
	if err != nil || gas == 0 {
		return chain.Config{}, "", errors.New("ME_GAS_LIMIT must be a positive integer")
	}
	ks, err := chain.KeyFromEnv(getenv, "ME_ADMIN_KMS_KEY", "ME_ADMIN_KEY_HEX")
	if err != nil {
		return chain.Config{}, "", err
	}
	cfg := chain.Config{RESTURL: v.rest, ChainID: v.id, Bech32Prefix: v.prefix, FeeDenom: v.denom, FeeAmount: v.fee, GasLimit: gas}
	ks.Apply(&cfg)
	return cfg, v.contract, nil
}
