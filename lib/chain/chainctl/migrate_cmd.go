package chainctl

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"glassbox/lib/chain"
)

func parseSecs(flagName, v string) (uint64, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a whole number", flagName)
	}
	return n, nil
}

// adminChainConfig is the chain configuration for commands that name their contract(s) another
// way than an environment variable (a flag): the same variables and the same admin key rules as
// the admin commands.
func adminChainConfig(getenv func(string) string) (chain.Config, error) {
	const unused = "ME_UNUSED_CONTRACT"
	cfg, _, err := configFromEnvFor(func(k string) string {
		if k == unused {
			return "unused"
		}
		return getenv(k)
	}, unused)
	return cfg, err
}

// readOnlyClient builds a client that can only query: its throwaway key never signs anything.
func readOnlyClient(getenv func(string) string) (*chain.Client, error) {
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("%s is required", name)
		}
		return v, nil
	}
	var v [3]string
	for i, name := range []string{"ME_REST_URL", "ME_CHAIN_ID", "ME_BECH32_PREFIX"} {
		s, err := need(name)
		if err != nil {
			return nil, err
		}
		v[i] = s
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	key[0] |= 0x01
	return chain.NewClient(chain.Config{RESTURL: v[0], ChainID: v[1], Bech32Prefix: v[2], FeeDenom: "x", FeeAmount: "0", GasLimit: 1, PrivateKey: key})
}

// readJSONFile reads a file that must hold one JSON value.
func readJSONFile(flagName, path string) ([]byte, error) {
	if path == "" {
		return nil, fmt.Errorf("%s is required", flagName)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("%s is not valid JSON", flagName)
	}
	return json.RawMessage(strings.TrimSpace(string(b))), nil
}

var sha256Hex = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

const codeHashHelp = "the sha256 of the wasm that code id holds, e.g. sha256sum contracts/artifacts/glassbox_treasury.wasm (store-code records it as wasm_sha256 in deployment.json)"

// verifyCodeHash pins a migrate to the code the operator means: the chain's recorded checksum for the code id
// must equal the --code-sha256 given (case-insensitively). A migrate bypasses every on-chain delay, so this runs
// before the plan is printed and before anything is signed. It returns the plan line naming the verified hash.
func verifyCodeHash(ctx context.Context, client *chain.Client, codeID uint64, want string) (string, error) {
	want = strings.TrimSpace(want)
	if want == "" {
		return "", errors.New("--code-sha256 is required: " + codeHashHelp)
	}
	if !sha256Hex.MatchString(want) {
		return "", errors.New("--code-sha256 must be 64 hex characters: " + codeHashHelp)
	}
	got, err := client.CodeChecksum(ctx, codeID)
	if errors.Is(err, chain.ErrNoSuchCode) {
		return "", fmt.Errorf("code id %d does not exist on this chain", codeID)
	}
	if err != nil {
		return "", fmt.Errorf("cannot read the checksum of code id %d: %w", codeID, err)
	}
	if !strings.EqualFold(got, want) {
		return "", fmt.Errorf("code id %d holds sha256 %s, not the --code-sha256 %s: refusing to migrate to other code", codeID, got, strings.ToLower(want))
	}
	return fmt.Sprintf("code: id %d, sha256 %s (matches --code-sha256)", codeID, got), nil
}

// runMigrate moves a contract to another stored code id.
func runMigrate(ctx context.Context, rest []string, getenv func(string) string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("chainctl migrate", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usage, settingsUsage) }
	contract := fs.String("contract", "", "address of the contract to migrate")
	codeID := fs.Uint64("code-id", 0, "code id to migrate to (already stored on chain)")
	msgFile := fs.String("msg-file", "", "file with the MigrateMsg JSON")
	codeSHA := fs.String("code-sha256", "", "sha256 (64 hex) the code id must hold on chain; required")
	yes := yesFlag(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg, err := adminChainConfig(getenv)
	if err != nil {
		return err
	}
	if err := checkAddress(*contract, cfg.Bech32Prefix); err != nil {
		return fmt.Errorf("--contract: %w", err)
	}
	if *codeID == 0 {
		return errors.New("--code-id is required and must be above zero")
	}
	msg, err := readJSONFile("--msg-file", *msgFile)
	if err != nil {
		return err
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	codeLine, err := verifyCodeHash(ctx, client, *codeID, *codeSHA)
	if err != nil {
		return err
	}
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "contract: "+*contract, fmt.Sprintf("action:   migrate to code %d with %s", *codeID, msg), codeLine); err != nil {
		return err
	}
	r, err := client.Migrate(ctx, *contract, *codeID, msg)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	fmt.Fprintln(out, r.Hash)
	return nil
}

// runUpdateAdmin implements `chainctl update-admin`: the CosmWasm admin of a contract hands that
// authority (migrating it to any code, bypassing every delay) to another account, normally the multisig.
// The signing key must be the CURRENT CosmWasm admin (ME_ADMIN_KMS_KEY or ME_ADMIN_KEY_HEX).
//
// The handover is one step and cannot be undone: if the new admin is an account nobody controls, the
// right to migrate the contract is lost for good. So the target must be a contract on the chain
// (the intended one is the multisig), and --confirm-new-admin must repeat it exactly.
func runUpdateAdmin(ctx context.Context, rest []string, getenv func(string) string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("chainctl update-admin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usage, settingsUsage) }
	contract := fs.String("contract", "", "address of the contract whose CosmWasm admin changes")
	newAdmin := fs.String("new-admin", "", "the new CosmWasm admin (normally the multisig contract); never empty")
	confirm := fs.String("confirm-new-admin", "", "the new admin address again; must equal --new-admin (the handover cannot be undone)")
	yes := yesFlag(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg, err := adminChainConfig(getenv)
	if err != nil {
		return err
	}
	if err := checkAddress(*contract, cfg.Bech32Prefix); err != nil {
		return fmt.Errorf("--contract: %w", err)
	}
	if err := checkAddress(*newAdmin, cfg.Bech32Prefix); err != nil {
		return fmt.Errorf("--new-admin: %w", err)
	}
	client, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	if *confirm != *newAdmin {
		return errors.New("--confirm-new-admin must equal --new-admin exactly: the handover cannot be undone")
	}
	if _, err := client.ContractInfo(ctx, *newAdmin); err != nil {
		return fmt.Errorf("--new-admin is not a contract on this chain (the new admin must be the multisig contract): %w", err)
	}
	if err := gateSend(ctx, client, cfg, getenv, *yes, errOut, "contract: "+*contract, "action:   hand the CosmWasm admin (the right to migrate it to any code) to "+*newAdmin,
		"WARNING:  this cannot be undone. Only the new admin can ever change the admin again; if it cannot sign, the contract can never be migrated."); err != nil {
		return err
	}
	r, err := client.UpdateContractAdmin(ctx, *contract, *newAdmin)
	if err != nil {
		return fmt.Errorf("update-admin: %w", err)
	}
	fmt.Fprintln(out, r.Hash)
	return nil
}
