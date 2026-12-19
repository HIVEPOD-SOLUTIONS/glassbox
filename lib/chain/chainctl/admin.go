package chainctl

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"strings"

	"glassbox/lib/chain"
)

const adminUsage = `
Admin controls (contracts deployed with an admin; see docs/me-testnet.md). Every command signs with the admin key
(ME_ADMIN_KMS_KEY or ME_ADMIN_KEY_HEX) and prints the transaction hash once the chain reports it included; "status"
only reads and needs no key. The contract address comes from the environment, never a flag:

  chainctl treasury status                                      (ME_TREASURY_CONTRACT; read-only)
  chainctl treasury deposit --amount N --donation-ref REF --program P   (N in the treasury's denom; sends N from the signing key's account)
  chainctl treasury pause | unpause                             (pause: admin or a pauser; unpause: admin only)
  chainctl treasury propose-rules-key --pubkey KEY              (KEY: 64 hex, base64 or did:key; effective after delay_secs)
  chainctl treasury cancel-rules-key | apply-rules-key
  chainctl treasury propose-sweep --amount N                    (N in base units; pays only the reserve fixed at deploy)
  chainctl treasury cancel-sweep | execute-sweep
  chainctl treasury propose-rate --units-per-cent N
  chainctl treasury apply-rate | cancel-rate
  chainctl treasury set-global-cap --cap-cents N --window-secs N       (immediate; refused unless it tightens)
  chainctl treasury propose-global-cap --cap-cents N --window-secs N   (any change, after delay_secs)
  chainctl treasury apply-global-cap | cancel-global-cap
  chainctl treasury propose-admin --new-admin ADDR              (then ADDR runs: chainctl treasury accept-admin)
  chainctl treasury accept-admin
  chainctl anchor status                                        (ME_ANCHOR_CONTRACT; read-only)
  chainctl anchor update-operators [--add A,B] [--remove C]
  chainctl anchor propose-log-key --pubkey KEY | apply-log-key | cancel-log-key
  chainctl anchor propose-admin --new-admin ADDR                (then ADDR runs: chainctl anchor accept-admin; needs the anchor at version 0.2.0 or later)
  chainctl anchor accept-admin
  chainctl delegations status                                   (ME_DELEGATIONS_CONTRACT; read-only)
  chainctl delegations update-admins [--add A,B] [--remove C]

Environment: ME_REST_URL ME_CHAIN_ID ME_BECH32_PREFIX ME_FEE_DENOM ME_FEE_AMOUNT ME_GAS_LIMIT and the contract variable.
Nothing is sent unless the command is one of the above with valid flags; there is no confirmation prompt, so check the
arguments (and use "status" first). The "apply-*" and "execute-sweep" commands may be sent by anyone once the delay is over.
`

// listFlag is a repeatable, comma-separated string list flag.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// adminCmd describes one subcommand: which contract it targets, the flags it takes, and how it
// builds its message from them. build is called after flag parsing and may validate.
type adminCmd struct {
	contract string
	name     string
	flags    func(fs *flag.FlagSet) func(prefix string) ([]byte, error)
}

func none(msg func() ([]byte, error)) func(fs *flag.FlagSet) func(string) ([]byte, error) {
	return func(*flag.FlagSet) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return msg() }
	}
}

func pubkeyCmd(build func([]byte) ([]byte, error)) func(fs *flag.FlagSet) func(string) ([]byte, error) {
	return func(fs *flag.FlagSet) func(string) ([]byte, error) {
		key := fs.String("pubkey", "", "ed25519 public key: 64 hex, base64 or did:key")
		return func(string) ([]byte, error) {
			if *key == "" {
				return nil, errors.New("--pubkey is required")
			}
			pk, err := parsePubkey(*key)
			if err != nil {
				return nil, fmt.Errorf("--pubkey: %w", err)
			}
			return build(pk)
		}
	}
}

func capCmd(build func(capCents, windowSecs uint64) ([]byte, error)) func(fs *flag.FlagSet) func(string) ([]byte, error) {
	return func(fs *flag.FlagSet) func(string) ([]byte, error) {
		c := fs.Uint64("cap-cents", 0, "total US cents payable per window, across all delegations")
		w := fs.Uint64("window-secs", 0, "length of the rolling window, in seconds")
		return func(string) ([]byte, error) {
			if *c == 0 || *w == 0 {
				return nil, errors.New("--cap-cents and --window-secs are required and must be above zero")
			}
			return build(*c, *w)
		}
	}
}

func listCmd(build func(add, remove []string) ([]byte, error)) func(fs *flag.FlagSet) func(string) ([]byte, error) {
	return func(fs *flag.FlagSet) func(string) ([]byte, error) {
		var add, remove listFlag
		fs.Var(&add, "add", "addresses to add (comma separated, repeatable)")
		fs.Var(&remove, "remove", "addresses to remove (comma separated, repeatable)")
		return func(prefix string) ([]byte, error) {
			if len(add)+len(remove) == 0 {
				return nil, errors.New("give --add and/or --remove")
			}
			for _, a := range append(append([]string{}, add...), remove...) {
				if err := checkAddress(a, prefix); err != nil {
					return nil, fmt.Errorf("address %q: %w", a, err)
				}
			}
			return build(add, remove)
		}
	}
}

// proposeAdminCmd is propose-admin for the treasury and the anchor: the first half of a two-step handover. Nothing changes until the proposed
// address sends accept-admin, so a wrong address can never take the role.
func proposeAdminCmd(fs *flag.FlagSet) func(string) ([]byte, error) {
	a := fs.String("new-admin", "", "chain address that will run accept-admin")
	return func(prefix string) ([]byte, error) {
		if err := checkAddress(*a, prefix); err != nil {
			return nil, fmt.Errorf("--new-admin: %w", err)
		}
		return chain.ProposeAdminMsg(*a)
	}
}

var adminCmds = func() map[string]adminCmd {
	m := map[string]adminCmd{}
	add := func(contract, name string, f func(fs *flag.FlagSet) func(string) ([]byte, error)) {
		m[contract+" "+name] = adminCmd{contract, name, f}
	}
	add("treasury", "pause", none(chain.TreasuryPauseMsg))
	add("treasury", "unpause", none(chain.TreasuryUnpauseMsg))
	add("treasury", "propose-rules-key", pubkeyCmd(chain.ProposeRulesKeyMsg))
	add("treasury", "cancel-rules-key", none(chain.CancelRulesKeyMsg))
	add("treasury", "apply-rules-key", none(chain.ApplyRulesKeyMsg))
	add("treasury", "propose-sweep", func(fs *flag.FlagSet) func(string) ([]byte, error) {
		amt := fs.String("amount", "", "amount in the treasury's base units")
		return func(string) ([]byte, error) {
			if *amt == "" {
				return nil, errors.New("--amount is required")
			}
			return chain.ProposeSweepMsg(*amt)
		}
	})
	add("treasury", "cancel-sweep", none(chain.CancelSweepMsg))
	add("treasury", "execute-sweep", none(chain.ExecuteSweepMsg))
	add("treasury", "propose-rate", func(fs *flag.FlagSet) func(string) ([]byte, error) {
		u := fs.String("units-per-cent", "", "base units paid per US cent")
		return func(string) ([]byte, error) {
			if *u == "" {
				return nil, errors.New("--units-per-cent is required")
			}
			return chain.ProposeRateMsg(*u)
		}
	})
	add("treasury", "apply-rate", none(chain.ApplyRateMsg))
	add("treasury", "cancel-rate", none(chain.CancelRateMsg))
	add("treasury", "set-global-cap", capCmd(chain.SetGlobalCapMsg))
	add("treasury", "propose-global-cap", capCmd(chain.ProposeGlobalCapMsg))
	add("treasury", "apply-global-cap", none(chain.ApplyGlobalCapMsg))
	add("treasury", "cancel-global-cap", none(chain.CancelGlobalCapMsg))
	add("treasury", "propose-admin", proposeAdminCmd)
	add("treasury", "accept-admin", none(chain.AcceptAdminMsg))
	add("anchor", "propose-admin", proposeAdminCmd)
	add("anchor", "accept-admin", none(chain.AcceptAdminMsg))
	add("anchor", "update-operators", listCmd(chain.UpdateOperatorsMsg))
	add("anchor", "propose-log-key", pubkeyCmd(chain.ProposeLogKeyMsg))
	add("anchor", "apply-log-key", none(chain.ApplyLogKeyMsg))
	add("anchor", "cancel-log-key", none(chain.CancelLogKeyMsg))
	add("delegations", "update-admins", listCmd(chain.UpdateAdminsMsg))
	return m
}()

var adminContractEnv = map[string]string{"treasury": "ME_TREASURY_CONTRACT", "anchor": "ME_ANCHOR_CONTRACT", "delegations": "ME_DELEGATIONS_CONTRACT"}

func runAdmin(ctx context.Context, group string, args []string, getenv func(string) string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(errOut, usage, adminUsage, settingsUsage)
		if len(args) == 0 {
			return fmt.Errorf("%s needs a subcommand", group)
		}
		return flag.ErrHelp
	}
	sub, rest := args[0], args[1:]
	envVar := adminContractEnv[group]
	if sub == "status" {
		if len(rest) > 0 {
			return fmt.Errorf("unexpected argument %q", rest[0])
		}
		return runStatus(ctx, group, envVar, getenv, out)
	}
	if group == "treasury" && sub == "deposit" {
		return runDeposit(ctx, rest, getenv, out, errOut)
	}
	c, ok := adminCmds[group+" "+sub]
	if !ok {
		fmt.Fprint(errOut, usage, adminUsage)
		return fmt.Errorf("unknown subcommand %q %q", group, sub)
	}
	fs := flag.NewFlagSet("chainctl "+group+" "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, adminUsage) }
	build := c.flags(fs)
	yes := yesFlag(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg, contract, err := configFromEnvFor(getenv, envVar)
	if err != nil {
		return err
	}
	msg, err := build(cfg.Bech32Prefix)
	if err != nil {
		return err
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "contract: "+contract, "action:   "+group+" "+sub+" "+string(msg)); err != nil {
		return err
	}
	hash, err := client.Execute(ctx, contract, msg, nil)
	if err != nil {
		return fmt.Errorf("%s %s: %w", group, sub, err)
	}
	fmt.Fprintln(out, hash)
	return nil
}

// runStatus asks the contract for its configuration and prints it as JSON. It signs nothing and
// needs no admin key: the client it builds holds a throwaway key that is never used.
func runStatus(ctx context.Context, group, envVar string, getenv func(string) string, out io.Writer) error {
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("%s is required", name)
		}
		return v, nil
	}
	var v [4]string
	for i, name := range []string{"ME_REST_URL", "ME_CHAIN_ID", "ME_BECH32_PREFIX", envVar} {
		s, err := need(name)
		if err != nil {
			return err
		}
		v[i] = s
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	key[0] |= 0x01 // a random 32-byte value is a valid secp256k1 key with overwhelming probability
	client, err := chain.NewClient(chain.Config{RESTURL: v[0], ChainID: v[1], Bech32Prefix: v[2], FeeDenom: "x", FeeAmount: "0", GasLimit: 1, PrivateKey: key})
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	queries := map[string][]string{
		"treasury":    {"config", "global_spent", "balance"},
		"anchor":      {"config"},
		"delegations": {"config"},
	}[group]
	result := map[string]json.RawMessage{}
	for _, q := range queries {
		raw, err := client.SmartQuery(ctx, v[3], []byte(`{"`+q+`":{}}`))
		if err != nil {
			return fmt.Errorf("%s status: query %s: %w (an instance deployed before admin controls does not answer it)", group, q, err)
		}
		result[q] = raw
	}
	var b bytes.Buffer
	enc, _ := json.Marshal(result)
	if err := json.Indent(&b, enc, "", "  "); err != nil {
		return err
	}
	fmt.Fprintln(out, b.String())
	return nil
}

// runDeposit puts funds into the treasury. Anyone may deposit, so the signing key is whichever one the
// environment names (ME_ADMIN_KMS_KEY or ME_ADMIN_KEY_HEX, as for the other treasury commands); it pays the
// amount and the fee. A native treasury is sent ExecuteMsg::Deposit with the fee denom as funds (the
// treasury's own denom on every native deployment this repository makes; the contract refuses any other
// coin). A treasury that holds an MRC20 token is asked for its token and sent that token's Send, which
// calls the treasury's Receive hook; the key must then hold the token, and pay the fee in the fee denom.
func runDeposit(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("chainctl treasury deposit", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, adminUsage) }
	amount := fs.String("amount", "", "amount in the treasury's base units (for example umec, or the token's 6-decimal units)")
	yes := yesFlag(fs)
	ref := fs.String("donation-ref", "", "the donation record this deposit belongs to")
	program := fs.String("program", "", "the program the money is for")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if n, ok := new(big.Int).SetString(*amount, 10); !ok || n.Sign() <= 0 || strings.HasPrefix(*amount, "+") || (len(*amount) > 1 && (*amount)[0] == '0') {
		return errors.New("--amount must be a positive base-10 integer")
	}
	msg, err := chain.TreasuryDepositMsg(*ref, *program)
	if err != nil {
		return err
	}
	cfg, contract, err := configFromEnvFor(getenv, "ME_TREASURY_CONTRACT")
	if err != nil {
		return err
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	// Ask the treasury what it holds. An instance made before token support has no cw20 field and reads as native.
	raw, err := client.SmartQuery(ctx, contract, []byte(`{"config":{}}`))
	if err != nil {
		return fmt.Errorf("treasury deposit: read the treasury's config: %w", err)
	}
	var held struct {
		Denom string `json:"denom"`
		Cw20  string `json:"cw20"`
	}
	if err := json.Unmarshal(raw, &held); err != nil {
		return fmt.Errorf("treasury deposit: unreadable config: %w", err)
	}
	if held.Cw20 != "" {
		tmsg, err := chain.TreasuryTokenDepositMsg(contract, *amount, *ref, *program)
		if err != nil {
			return err
		}
		if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "token:    "+held.Cw20, "contract: "+contract, "action:   treasury deposit "+*amount+" token units "+string(msg)); err != nil {
			return err
		}
		hash, err := client.Execute(ctx, held.Cw20, tmsg, nil)
		if err != nil {
			return fmt.Errorf("treasury deposit: %w", err)
		}
		fmt.Fprintln(out, hash)
		return nil
	}
	// A native treasury holds the coin its config names. That is the fee coin on most deployments, but a bank-denom stablecoin is not.
	coin := held.Denom
	if coin == "" {
		coin = cfg.FeeDenom
	}
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "contract: "+contract, "action:   treasury deposit "+*amount+" "+coin+" "+string(msg)); err != nil {
		return err
	}
	hash, err := client.Execute(ctx, contract, msg, []chain.Coin{{Denom: coin, Amount: *amount}})
	if err != nil {
		return fmt.Errorf("treasury deposit: %w", err)
	}
	fmt.Fprintln(out, hash)
	return nil
}
