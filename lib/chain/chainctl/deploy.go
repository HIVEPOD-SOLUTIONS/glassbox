package chainctl

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

const deployUsage = `
Deployment (run on the OWNER's machine with the deployer account; nothing here has a chain default):

  chainctl store-code  --expect-chain-id ID --wasm FILE --gas-limit N --fee N [--yes | --dry-run | --simulate]
  chainctl instantiate --expect-chain-id ID --code-id N --label L --msg-file F [--admin ADDR] --gas-limit N --fee N [--yes | --dry-run | --simulate]
  chainctl deploy      --expect-chain-id ID --config deploy.json [--out deployment.json] [--yes | --dry-run | --simulate]

Every one first runs a read-only preflight and prints the plan; nothing is signed or sent until --yes:
  - the node's chain id must equal --expect-chain-id (and ME_CHAIN_ID)
  - the deployer account must exist and hold the fees in the fee denom
  - each fee must meet the node's minimum gas price
  - code upload must be allowed for the deployer
--dry-run builds and signs every transaction but broadcasts nothing (prints sizes and hashes).
--simulate asks the node for a gas estimate of the store-code step(s); nothing is broadcast.

Environment (all required, no defaults): ME_REST_URL ME_CHAIN_ID ME_BECH32_PREFIX ME_FEE_DENOM
Signing key (exactly one): ME_DEPLOYER_KMS_KEY (production) or ME_DEPLOYER_KEY_HEX (local tests only).
deploy.json is documented in docs/me-testnet.md.
`

// DeployConfig is the deploy.json schema. Unknown fields are refused.
type DeployConfig struct {
	// Wasm paths (relative paths are relative to the config file) and optional pinned checksums.
	Contracts struct {
		Anchor      ContractFile `json:"anchor"`
		Delegations ContractFile `json:"delegations"`
		Treasury    ContractFile `json:"treasury"`
		// Multisig is required when the "multisig" section is present and refused otherwise.
		Multisig ContractFile `json:"multisig,omitempty"`
		// Stablecoin is required when the "stablecoin" section is present and refused otherwise.
		Stablecoin ContractFile `json:"stablecoin,omitempty"`
	} `json:"contracts"`
	Anchor struct {
		Operators []string `json:"operators"`  // chain addresses allowed to anchor
		LogPubkey string   `json:"log_pubkey"` // the log service's ed25519 key: 64 hex, base64, or did:key
		// Optional admin controls (all off when absent): the address that may update operators and
		// rotate the log key (a multisig contract address works), and the delay before a new log key applies.
		Admin     string `json:"admin,omitempty"`
		DelaySecs uint64 `json:"delay_secs,omitempty"`
	} `json:"anchor"`
	Delegations struct {
		Admins []string `json:"admins"` // chain addresses allowed to register and revoke delegations
	} `json:"delegations"`
	Treasury struct {
		// Denom is the asset's name. With a native coin it is the bank denom. With a token (the
		// "stablecoin" section, or cw20) it is the token's symbol, which the contract checks.
		Denom string `json:"denom"`
		// Cw20 is the address of an existing MRC20 token the treasury should hold. Leave it out when
		// the "stablecoin" section deploys the token: the treasury then holds that one.
		Cw20         string `json:"cw20,omitempty"`
		RulesPubkey  string `json:"rules_pubkey"`   // the rules service's ed25519 key: 64 hex, base64, or did:key
		UnitsPerCent string `json:"units_per_cent"` // base units of Denom paid per US cent
		// Optional admin controls. With no admin the treasury is immutable. Nothing here has an
		// implicit default: an absent value means "off" (or 0), so no number is deployed unless it is written down.
		Admin            string   `json:"admin,omitempty"`               // pause/unpause, key, sweep, cap, rate and admin changes
		Pausers          []string `json:"pausers,omitempty"`             // may Pause but not Unpause; needs admin
		Reserve          string   `json:"reserve,omitempty"`             // the only address a sweep may pay
		DelaySecs        uint64   `json:"delay_secs,omitempty"`          // rules-key, rate and cap-raising changes
		SweepDelaySecs   uint64   `json:"sweep_delay_secs,omitempty"`    // sweeps
		GlobalCapCents   uint64   `json:"global_cap_cents,omitempty"`    // treasury-wide cap per window; 0 = none
		GlobalWindowSecs uint64   `json:"global_window_secs,omitempty"`  // required with global_cap_cents
		MaxRateChangeBps uint32   `json:"max_rate_change_bps,omitempty"` // largest relative rate change; 0 = rate fixed
		// ME ID: when true, Pay refuses a recipient without an ACTIVE ME ID at KYC level min_kyc or
		// above, checked on chain. Default false. NOT verified against the live Hub (docs/me-testnet.md).
		RequireMeID bool `json:"require_me_id,omitempty"`
		// AllowZeroDelays acknowledges deploying an administered treasury whose delays are zero: every
		// change then takes effect in the same block it is proposed, so the delays protect nothing.
		AllowZeroDelays bool   `json:"allow_zero_delays,omitempty"`
		MinKYC          *uint8 `json:"min_kyc,omitempty"` // 0 to 5; absent = 1 (the contract's default)
	} `json:"treasury"`
	LabelPrefix string `json:"label_prefix"` // contracts are labelled <prefix>-anchor, -delegations, -treasury
	Admin       string `json:"admin"`        // optional chain address that may migrate the contracts; empty = immutable
	Gas         struct {
		StoreCode   GasFee `json:"store_code"`
		Instantiate GasFee `json:"instantiate"`
	} `json:"gas"`
	// Multisig, when present, is deployed FIRST and its address becomes the admin of all three
	// contracts (the CosmWasm migrate admin, the treasury admin, the anchor admin) and a delegations
	// admin. Then admin, anchor.admin and treasury.admin must be left unset: they come from here.
	Multisig *MultisigConfig `json:"multisig,omitempty"`
	// Stablecoin, when present, deploys a test stablecoin (an MRC20 token) before the treasury, and the
	// treasury holds it. Meant for testnets, where no stablecoin exists. See docs/stablecoin.md.
	Stablecoin *StablecoinConfig `json:"stablecoin,omitempty"`
}

// StablecoinConfig is the test stablecoin to deploy: six decimals, one token is one US dollar, mintable by
// Minter up to Cap. It has no value off the testnet.
type StablecoinConfig struct {
	Name           string            `json:"name"`
	Symbol         string            `json:"symbol"`
	Minter         string            `json:"minter"` // may mint; a multisig contract address works
	Cap            string            `json:"cap"`    // most that can ever exist, in base units (6 decimals)
	InitialBalance []StablecoinGrant `json:"initial_balances,omitempty"`
}

// StablecoinGrant is an opening balance.
type StablecoinGrant struct {
	Address string `json:"address"`
	Amount  string `json:"amount"`
}

// stablecoinUnitsPerCent is the treasury rate for a six-decimal token worth one dollar.
const stablecoinUnitsPerCent = "10000"

func (sc StablecoinConfig) check(prefix string) error {
	if strings.TrimSpace(sc.Name) == "" || len(sc.Name) > 50 {
		return errors.New("config: stablecoin.name is required (3 to 50 characters)")
	}
	if n := len(sc.Symbol); n < 3 || n > 12 {
		return errors.New("config: stablecoin.symbol must be 3 to 12 characters")
	}
	if err := checkAddress(sc.Minter, prefix); err != nil {
		return fmt.Errorf("config: stablecoin.minter: %w", err)
	}
	cap, ok := new(big.Int).SetString(sc.Cap, 10)
	if !isDigitsStr(sc.Cap) || !ok || cap.Sign() <= 0 {
		return errors.New("config: stablecoin.cap must be a positive integer string (base units, 6 decimals)")
	}
	total := new(big.Int)
	for _, g := range sc.InitialBalance {
		if err := checkAddress(g.Address, prefix); err != nil {
			return fmt.Errorf("config: stablecoin.initial_balances %q: %w", g.Address, err)
		}
		n, ok := new(big.Int).SetString(g.Amount, 10)
		if !isDigitsStr(g.Amount) || !ok || n.Sign() <= 0 {
			return fmt.Errorf("config: stablecoin.initial_balances %q: amount must be a positive integer string", g.Address)
		}
		total.Add(total, n)
	}
	if total.Cmp(cap) > 0 {
		return errors.New("config: stablecoin.initial_balances add up to more than stablecoin.cap")
	}
	return nil
}

func (sc StablecoinConfig) initMsg() ([]byte, error) {
	bal := []map[string]string{}
	for _, g := range sc.InitialBalance {
		bal = append(bal, map[string]string{"address": g.Address, "amount": g.Amount})
	}
	return json.Marshal(map[string]any{
		"name": sc.Name, "symbol": sc.Symbol, "decimals": 6, "initial_balances": bal,
		"mint": map[string]any{"minter": sc.Minter, "cap": sc.Cap},
	})
}

// ContractFile points at a wasm file; Sha256 (hex) optionally pins its checksum.
type ContractFile struct {
	Wasm   string `json:"wasm"`
	Sha256 string `json:"sha256"`
}

// GasFee is a gas limit and the fee (integer, in the fee denom) offered for it.
type GasFee struct {
	GasLimit uint64 `json:"gas_limit"`
	Fee      string `json:"fee"`
}

// Deployment is deployment.json, the result of a deploy.
type Deployment struct {
	Complete  bool                         `json:"complete"`
	ChainID   string                       `json:"chain_id"`
	Deployer  string                       `json:"deployer"`
	Admin     string                       `json:"admin,omitempty"`
	Contracts map[string]*DeployedContract `json:"contracts"`
	Env       map[string]string            `json:"env,omitempty"`
	Fees      map[string]string            `json:"fees_offered,omitempty"`
}

type DeployedContract struct {
	Label         string `json:"label"`
	WasmSHA256    string `json:"wasm_sha256"`
	WasmSize      int    `json:"wasm_size"`
	CodeID        uint64 `json:"code_id,omitempty"`
	StoreTx       string `json:"store_tx,omitempty"`
	Address       string `json:"address,omitempty"`
	InstantiateTx string `json:"instantiate_tx,omitempty"`
}

var contractOrder = []string{"anchor", "delegations", "treasury"}

// allContracts adds the optional multisig, which is deployed first.
var allContracts = append([]string{"multisig"}, contractOrder...)

// order is the contracts this config deploys, in deployment order: the multisig first when there is one.
func (cfg DeployConfig) order() []string {
	var o []string
	if cfg.Multisig != nil {
		o = append(o, "multisig")
	}
	o = append(o, "anchor", "delegations")
	if cfg.Stablecoin != nil {
		o = append(o, "stablecoin") // before the treasury, whose instantiate names it
	}
	return append(o, "treasury")
}

func parsePubkey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "did:key:") {
		pk, err := lib.PubFromDID(s)
		if err != nil {
			return nil, err
		}
		return pk, nil
	}
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil {
			return b, nil
		}
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("must be a 32-byte ed25519 key as 64 hex characters, standard base64, or a did:key")
	}
	return b, nil
}

// LoadDeployConfig reads and validates deploy.json. prefix is the chain's bech32 prefix.
func LoadDeployConfig(path, prefix string) (DeployConfig, error) {
	var cfg DeployConfig
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)
	files := []*ContractFile{&cfg.Contracts.Anchor, &cfg.Contracts.Delegations, &cfg.Contracts.Treasury}
	if cfg.Stablecoin != nil {
		files = append(files, &cfg.Contracts.Stablecoin)
	}
	if cfg.Multisig != nil {
		files = append(files, &cfg.Contracts.Multisig)
	} else if cfg.Contracts.Multisig.Wasm != "" || cfg.Contracts.Multisig.Sha256 != "" {
		return cfg, errors.New("config: contracts.multisig is set but there is no multisig section")
	}
	for _, cf := range files {
		if cf.Wasm == "" {
			return cfg, errors.New("config: contracts.anchor/delegations/treasury (and contracts.multisig with a multisig section) each need a wasm path")
		}
		if !filepath.IsAbs(cf.Wasm) {
			cf.Wasm = filepath.Join(dir, cf.Wasm)
		}
	}
	if err := cfg.checkMultisig(prefix); err != nil {
		return cfg, err
	}
	checkAll := func(what string, addrs []string) error {
		if len(addrs) == 0 {
			return fmt.Errorf("config: %s needs at least one address", what)
		}
		for _, a := range addrs {
			if err := checkAddress(a, prefix); err != nil {
				return fmt.Errorf("config: %s %q: %w", what, a, err)
			}
		}
		return nil
	}
	if err := checkAll("anchor.operators", cfg.Anchor.Operators); err != nil {
		return cfg, err
	}
	if cfg.Multisig != nil && len(cfg.Delegations.Admins) == 0 {
		// the multisig is the only delegations admin
	} else if err := checkAll("delegations.admins", cfg.Delegations.Admins); err != nil {
		return cfg, err
	}
	if cfg.Admin != "" {
		if err := checkAddress(cfg.Admin, prefix); err != nil {
			return cfg, fmt.Errorf("config: admin: %w", err)
		}
	}
	if err := cfg.withMultisig(cfg.placeholderMultisig()).checkAdminControls(prefix); err != nil {
		return cfg, err
	}
	if _, err := parsePubkey(cfg.Anchor.LogPubkey); err != nil {
		return cfg, fmt.Errorf("config: anchor.log_pubkey: %w", err)
	}
	if _, err := parsePubkey(cfg.Treasury.RulesPubkey); err != nil {
		return cfg, fmt.Errorf("config: treasury.rules_pubkey: %w", err)
	}
	if cfg.Stablecoin != nil {
		if err := cfg.Stablecoin.check(prefix); err != nil {
			return cfg, err
		}
		if cfg.Treasury.Cw20 != "" {
			return cfg, errors.New("config: treasury.cw20 and the stablecoin section both name the treasury's token: use one")
		}
		if cfg.Treasury.Denom != "" && cfg.Treasury.Denom != cfg.Stablecoin.Symbol {
			return cfg, fmt.Errorf("config: treasury.denom %q is not the stablecoin's symbol %q (leave it out)", cfg.Treasury.Denom, cfg.Stablecoin.Symbol)
		}
		cfg.Treasury.Denom = cfg.Stablecoin.Symbol
		if cfg.Treasury.UnitsPerCent != stablecoinUnitsPerCent {
			return cfg, fmt.Errorf("config: treasury.units_per_cent must be %s for a six-decimal stablecoin worth one dollar (1 cent is 10000 of 1000000 units)", stablecoinUnitsPerCent)
		}
	} else if cfg.Contracts.Stablecoin.Wasm != "" || cfg.Contracts.Stablecoin.Sha256 != "" {
		return cfg, errors.New("config: contracts.stablecoin is set but there is no stablecoin section")
	}
	if cfg.Treasury.Cw20 != "" {
		if err := checkAddress(cfg.Treasury.Cw20, prefix); err != nil {
			return cfg, fmt.Errorf("config: treasury.cw20: %w", err)
		}
	}
	if cfg.Treasury.Denom == "" {
		return cfg, errors.New("config: treasury.denom is required (for a token, its symbol)")
	}
	if n, ok := new(big.Int).SetString(cfg.Treasury.UnitsPerCent, 10); !ok || n.Sign() <= 0 {
		return cfg, errors.New("config: treasury.units_per_cent must be a positive integer string")
	}
	if cfg.LabelPrefix == "" {
		return cfg, errors.New("config: label_prefix is required")
	}
	for name, g := range map[string]GasFee{"gas.store_code": cfg.Gas.StoreCode, "gas.instantiate": cfg.Gas.Instantiate} {
		if g.GasLimit == 0 || !isDigitsStr(g.Fee) {
			return cfg, fmt.Errorf("config: %s needs gas_limit above zero and fee as an integer string", name)
		}
	}
	return cfg, nil
}

// checkAdminControls validates the optional admin fields the way the contracts will, so a bad
// value is found before anything is sent.
func (cfg DeployConfig) checkAdminControls(prefix string) error {
	t := cfg.Treasury
	for _, a := range []struct{ what, addr string }{{"treasury.admin", t.Admin}, {"treasury.reserve", t.Reserve}, {"anchor.admin", cfg.Anchor.Admin}} {
		if a.addr == "" {
			continue
		}
		if err := checkAddress(a.addr, prefix); err != nil {
			return fmt.Errorf("config: %s: %w", a.what, err)
		}
	}
	for _, p := range t.Pausers {
		if err := checkAddress(p, prefix); err != nil {
			return fmt.Errorf("config: treasury.pausers %q: %w", p, err)
		}
	}
	if len(t.Pausers) > 0 && t.Admin == "" {
		return errors.New("config: treasury.pausers needs treasury.admin (nobody could unpause)")
	}
	if t.MinKYC != nil && *t.MinKYC > chain.MaxKYC {
		return fmt.Errorf("config: treasury.min_kyc must be 0 to %d", chain.MaxKYC)
	}
	if t.MinKYC != nil && !t.RequireMeID {
		return errors.New("config: treasury.min_kyc does nothing without treasury.require_me_id")
	}
	if t.GlobalCapCents > 0 && t.GlobalWindowSecs == 0 {
		return errors.New("config: treasury.global_window_secs is required with treasury.global_cap_cents")
	}
	if t.GlobalCapCents == 0 && t.GlobalWindowSecs > 0 {
		return errors.New("config: treasury.global_window_secs is set but treasury.global_cap_cents is not")
	}
	if t.Admin != "" && (t.DelaySecs == 0 || t.SweepDelaySecs == 0) && !t.AllowZeroDelays {
		return errors.New("config: treasury.delay_secs and treasury.sweep_delay_secs must be above zero when treasury.admin is set: with no delay a change is proposed and applied in the same block, and the delays protect nothing (set them, or treasury.allow_zero_delays=true to deploy without)")
	}
	if t.Admin == "" && (t.Reserve != "" || t.DelaySecs > 0 || t.SweepDelaySecs > 0 || t.MaxRateChangeBps > 0) {
		return errors.New("config: treasury.reserve, delay_secs, sweep_delay_secs and max_rate_change_bps do nothing without treasury.admin")
	}
	if cfg.Anchor.Admin == "" && cfg.Anchor.DelaySecs > 0 {
		return errors.New("config: anchor.delay_secs does nothing without anchor.admin")
	}
	return nil
}

func isDigitsStr(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// The three contracts' InstantiateMsgs (see contracts/*/src/lib.rs).
func (cfg DeployConfig) anchorInit() ([]byte, error) {
	pk, _ := parsePubkey(cfg.Anchor.LogPubkey)
	m := map[string]any{"operators": cfg.Anchor.Operators, "log_pubkey": pk}
	if cfg.Anchor.Admin != "" {
		m["admin"] = cfg.Anchor.Admin
		if cfg.Anchor.DelaySecs > 0 {
			m["delay_secs"] = cfg.Anchor.DelaySecs
		}
	}
	return json.Marshal(m)
}

func (cfg DeployConfig) delegationsInit() ([]byte, error) {
	return json.Marshal(map[string]any{"admins": cfg.Delegations.Admins})
}

// treasuryInit is the treasury's InstantiateMsg. token is the stablecoin this deploy made, if any;
// otherwise treasury.cw20 (an existing token) is used, or the treasury holds the native coin.
func (cfg DeployConfig) treasuryInit(delegations, token string) ([]byte, error) {
	pk, _ := parsePubkey(cfg.Treasury.RulesPubkey)
	t := cfg.Treasury
	m := map[string]any{"denom": t.Denom, "rules_pubkey": pk, "delegations": delegations, "units_per_cent": t.UnitsPerCent}
	if token == "" {
		token = t.Cw20
	}
	if token != "" {
		m["cw20"] = token
	}
	// The optional fields are left out when unset, so a config without them instantiates exactly as before.
	if t.Admin != "" {
		m["admin"] = t.Admin
	}
	if len(t.Pausers) > 0 {
		m["pausers"] = t.Pausers
	}
	if t.RequireMeID {
		m["require_me_id"] = true
	}
	if t.MinKYC != nil {
		m["min_kyc"] = *t.MinKYC
	}
	if t.Reserve != "" {
		m["reserve"] = t.Reserve
	}
	for k, v := range map[string]uint64{"delay_secs": t.DelaySecs, "sweep_delay_secs": t.SweepDelaySecs, "global_cap_cents": t.GlobalCapCents,
		"global_window_secs": t.GlobalWindowSecs, "max_rate_change_bps": uint64(t.MaxRateChangeBps)} {
		if v > 0 {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

type step struct {
	kind  string // "store_code" or "instantiate"
	name  string
	limit GasFee
}

// plan is what the preflight checks and the operator approves.
type plan struct {
	chainID, deployer, denom string
	steps                    []step
	wasm                     map[string][]byte
}

func (p plan) totalFees() *big.Int {
	t := new(big.Int)
	for _, s := range p.steps {
		f, _ := new(big.Int).SetString(s.limit.Fee, 10)
		t.Add(t, f)
	}
	return t
}

// checkChainID is the read-only chain check every sending command runs first: expect (named by
// what, e.g. --expect-chain-id or ME_EXPECT_CHAIN_ID) is required and has no default, must equal the configured
// ME_CHAIN_ID, and must equal the network the node at ME_REST_URL reports.
func checkChainID(ctx context.Context, cl *chain.Client, what, expect, cfgChainID string) (chain.NodeInfo, error) {
	if expect == "" {
		return chain.NodeInfo{}, fmt.Errorf("%s is required (no default): pass the chain id you intend to send to", what)
	}
	if cfgChainID != expect {
		return chain.NodeInfo{}, fmt.Errorf("ME_CHAIN_ID is %q but %s is %q", cfgChainID, what, expect)
	}
	ni, err := cl.NodeInfo(ctx)
	if err != nil {
		return chain.NodeInfo{}, fmt.Errorf("preflight: node_info: %w", err)
	}
	if ni.Network != expect {
		return chain.NodeInfo{}, fmt.Errorf("preflight: the node at ME_REST_URL reports chain id %q, not the expected %q: refusing to send anything", ni.Network, expect)
	}
	return ni, nil
}

// preflight is read-only. It returns an error naming the first thing that makes a transaction
// unsafe to send, and writes the plan to out.
func preflight(ctx context.Context, cl *chain.Client, expectChainID, cfgChainID string, p plan, out io.Writer) error {
	ni, err := checkChainID(ctx, cl, "--expect-chain-id", expectChainID, cfgChainID)
	if err != nil {
		return err
	}
	if _, _, err := cl.Account(ctx); err != nil {
		return fmt.Errorf("preflight: deployer account %s: %w", p.deployer, err)
	}
	bal, err := cl.Balance(ctx, p.deployer, p.denom)
	if err != nil {
		return fmt.Errorf("preflight: balance: %w", err)
	}
	need := p.totalFees()
	if bal.Cmp(need) < 0 {
		return fmt.Errorf("preflight: balance %s%s does not cover the fees %s%s", bal, p.denom, need, p.denom)
	}
	price, err := cl.MinGasPrice(ctx, p.denom)
	if err != nil {
		return fmt.Errorf("preflight: minimum gas price: %w", err)
	}
	for _, s := range p.steps {
		fee, _ := new(big.Int).SetString(s.limit.Fee, 10)
		minFee := new(big.Rat).Mul(price, new(big.Rat).SetUint64(s.limit.GasLimit))
		if new(big.Rat).SetInt(fee).Cmp(minFee) < 0 {
			return fmt.Errorf("preflight: fee %s%s for %s %s (gas %d) is below the node's minimum gas price %s%s per gas (needs at least %s%s)",
				s.limit.Fee, p.denom, s.kind, s.name, s.limit.GasLimit, price.FloatString(6), p.denom, ceil(minFee), p.denom)
		}
	}
	// The chain charges gas per byte of transaction, so an upload needs at least size x cost before it
	// runs anything. A limit below that is rejected at broadcast ("out of gas in location: txSize");
	// say so here, with the number, instead of after the first failed upload.
	perByte, err := cl.TxSizeCostPerByte(ctx)
	if err != nil {
		return fmt.Errorf("preflight: tx size gas cost: %w", err)
	}
	for _, s := range p.steps {
		if s.kind != "store_code" {
			continue
		}
		if floor := uint64(len(p.wasm[s.name])) * perByte; s.limit.GasLimit <= floor {
			return fmt.Errorf("preflight: gas limit %d for %s %s is below what the chain charges for the transaction's size alone (%d bytes x %d gas per byte = %d, plus the upload itself): raise the limit (run --simulate for the node's own figure) and the fee with it",
				s.limit.GasLimit, s.kind, s.name, len(p.wasm[s.name]), perByte, floor)
		}
	}
	ok, perm, err := cl.CodeUploadAllowed(ctx, p.deployer)
	if err != nil {
		return fmt.Errorf("preflight: code upload permission: %w", err)
	}
	if !ok {
		return fmt.Errorf("preflight: code upload is %q on this chain and %s is not allowed to upload", perm, p.deployer)
	}

	fmt.Fprintf(out, "PLAN\n  chain id:      %s (node app: %s %s)\n  sender:        %s\n  balance:       %s%s\n  min gas price: %s%s\n  code upload:   %s\n",
		ni.Network, ni.AppName, ni.AppVersion, p.deployer, bal, p.denom, price.FloatString(4), p.denom, perm)
	for _, name := range allContracts {
		if w, ok := p.wasm[name]; ok {
			fmt.Fprintf(out, "  contract:      %-12s %d bytes  sha256 %s\n", name, len(w), chain.WasmSHA256(w))
		}
	}
	for _, s := range p.steps {
		fmt.Fprintf(out, "  tx:            %-10s %-12s gas %d  fee %s%s\n", s.kind, s.name, s.limit.GasLimit, s.limit.Fee, p.denom)
	}
	fmt.Fprintf(out, "  total fees:    %s%s (%d transactions)\n", need, p.denom, len(p.steps))
	return nil
}

func ceil(r *big.Rat) *big.Int {
	q, m := new(big.Int).DivMod(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// deployFlags are shared by the three deployment subcommands.
type deployFlags struct {
	expectChainID string
	yes, dryRun   bool
	simulate      bool
}

func addDeployFlags(fs *flag.FlagSet, f *deployFlags) {
	fs.StringVar(&f.expectChainID, "expect-chain-id", "", "chain id the node must report (required)")
	fs.BoolVar(&f.yes, "yes", false, "proceed: sign and broadcast")
	fs.BoolVar(&f.dryRun, "dry-run", false, "build and sign, broadcast nothing")
	fs.BoolVar(&f.simulate, "simulate", false, "ask the node for gas estimates, broadcast nothing")
}

func (f deployFlags) check() error {
	n := 0
	for _, b := range []bool{f.yes, f.dryRun, f.simulate} {
		if b {
			n++
		}
	}
	if n > 1 {
		return errors.New("--yes, --dry-run and --simulate are mutually exclusive")
	}
	return nil
}

// envSeconds reads an optional whole number of seconds (1 to 3600). Unset gives 0, which means "use the default".
func envSeconds(getenv func(string) string, name string) (time.Duration, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 3600 {
		return 0, fmt.Errorf("%s must be a whole number of seconds from 1 to 3600", name)
	}
	return time.Duration(n) * time.Second, nil
}

// deployerClient reads the chain environment. gas and fee are for the first step; callers use WithLimits.
func deployerClient(getenv func(string) string, gas uint64, fee string) (*chain.Client, chain.Config, error) {
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("%s is required (no default: it depends on the chain)", name)
		}
		return v, nil
	}
	var v struct{ rest, id, prefix, denom string }
	for _, f := range []struct {
		name string
		dst  *string
	}{{"ME_REST_URL", &v.rest}, {"ME_CHAIN_ID", &v.id}, {"ME_BECH32_PREFIX", &v.prefix}, {"ME_FEE_DENOM", &v.denom}} {
		s, err := need(f.name)
		if err != nil {
			return nil, chain.Config{}, err
		}
		*f.dst = s
	}
	ks, err := chain.KeyFromEnv(getenv, "ME_DEPLOYER_KMS_KEY", "ME_DEPLOYER_KEY_HEX")
	if err != nil {
		return nil, chain.Config{}, err
	}
	cfg := chain.Config{RESTURL: v.rest, ChainID: v.id, Bech32Prefix: v.prefix, FeeDenom: v.denom, FeeAmount: fee, GasLimit: gas}
	// A store-code transaction carries the whole wasm file, so fetching it to confirm inclusion is a ~600 KB download.
	// On a slow node that outlasts the client's 20 s request limit and 60 s wait, and a transaction that was in fact
	// included is reported as not included. These two optional settings widen both; unset keeps the defaults.
	if d, err := envSeconds(getenv, "ME_TX_POLL_TIMEOUT_SECONDS"); err != nil {
		return nil, chain.Config{}, err
	} else {
		cfg.PollTimeout = d
	}
	if d, err := envSeconds(getenv, "ME_HTTP_TIMEOUT_SECONDS"); err != nil {
		return nil, chain.Config{}, err
	} else if d > 0 {
		cfg.HTTPClient = &http.Client{Timeout: d}
	}
	ks.Apply(&cfg)
	cl, err := chain.NewClient(cfg)
	if err != nil {
		return nil, chain.Config{}, fmt.Errorf("chain configuration: %w", err)
	}
	return cl, cfg, nil
}

func jsonLine(out io.Writer, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintln(out, string(b))
}

// runDeployCmd handles store-code, instantiate and deploy.
func runDeployCmd(ctx context.Context, cmd string, rest []string, getenv func(string) string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("chainctl "+cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usage, deployUsage) }
	var df deployFlags
	addDeployFlags(fs, &df)
	var (
		wasmPath, label, msgFile, admin, config, outPath, fee string
		codeID, gasLimit                                      uint64
	)
	switch cmd {
	case "store-code":
		fs.StringVar(&wasmPath, "wasm", "", "wasm file to upload")
		fs.Uint64Var(&gasLimit, "gas-limit", 0, "gas limit of the transaction (required)")
		fs.StringVar(&fee, "fee", "", "fee in the fee denom, integer (required)")
	case "instantiate":
		fs.Uint64Var(&codeID, "code-id", 0, "code id to instantiate")
		fs.StringVar(&label, "label", "", "contract label")
		fs.StringVar(&msgFile, "msg-file", "", "file with the InstantiateMsg JSON")
		fs.StringVar(&admin, "admin", "", "optional address that may migrate the contract")
		fs.Uint64Var(&gasLimit, "gas-limit", 0, "gas limit of the transaction (required)")
		fs.StringVar(&fee, "fee", "", "fee in the fee denom, integer (required)")
	case "deploy":
		fs.StringVar(&config, "config", "", "deploy.json")
		fs.StringVar(&outPath, "out", "deployment.json", "where to write the result")
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := df.check(); err != nil {
		return err
	}
	if df.expectChainID == "" {
		return errors.New("--expect-chain-id is required (no default): pass the chain id you intend to deploy to")
	}

	switch cmd {
	case "store-code":
		if wasmPath == "" || gasLimit == 0 || fee == "" {
			return errors.New("--wasm, --gas-limit and --fee are required")
		}
		wasm, err := os.ReadFile(wasmPath)
		if err != nil {
			return err
		}
		cl, cfg, err := deployerClient(getenv, gasLimit, fee)
		if err != nil {
			return err
		}
		p := plan{chainID: cfg.ChainID, deployer: cl.Address(), denom: cfg.FeeDenom, wasm: map[string][]byte{filepath.Base(wasmPath): wasm},
			steps: []step{{"store_code", filepath.Base(wasmPath), GasFee{gasLimit, fee}}}}
		if err := preflight(ctx, cl, df.expectChainID, cfg.ChainID, p, out); err != nil {
			return err
		}
		return execute(ctx, df, out, p, func(ctx context.Context, mode string) error {
			switch mode {
			case "simulate":
				g, err := cl.SimulateStoreCode(ctx, wasm)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "simulated gas for store-code: %d (offered limit %d)\n", g, gasLimit)
			case "dry-run":
				an, seq, err := cl.Account(ctx)
				if err != nil {
					return err
				}
				tx, err := cl.BuildStoreCodeTx(ctx, wasm, an, seq)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "dry run: store-code tx built and signed, %d bytes, NOT sent\n", len(tx))
			default:
				id, hash, err := cl.StoreCode(ctx, wasm)
				if err != nil {
					return fmt.Errorf("store-code: %w", err)
				}
				jsonLine(out, map[string]any{"code_id": id, "tx": hash, "wasm_sha256": chain.WasmSHA256(wasm)})
			}
			return nil
		})
	case "instantiate":
		if codeID == 0 || label == "" || msgFile == "" || gasLimit == 0 || fee == "" {
			return errors.New("--code-id, --label, --msg-file, --gas-limit and --fee are required")
		}
		msg, err := os.ReadFile(msgFile)
		if err != nil {
			return err
		}
		if !json.Valid(msg) {
			return errors.New("--msg-file is not valid JSON")
		}
		cl, cfg, err := deployerClient(getenv, gasLimit, fee)
		if err != nil {
			return err
		}
		if admin != "" {
			if err := checkAddress(admin, cfg.Bech32Prefix); err != nil {
				return fmt.Errorf("--admin: %w", err)
			}
		}
		p := plan{chainID: cfg.ChainID, deployer: cl.Address(), denom: cfg.FeeDenom,
			steps: []step{{"instantiate", fmt.Sprintf("code %d", codeID), GasFee{gasLimit, fee}}}}
		if err := preflight(ctx, cl, df.expectChainID, cfg.ChainID, p, out); err != nil {
			return err
		}
		return execute(ctx, df, out, p, func(ctx context.Context, mode string) error {
			switch mode {
			case "simulate":
				g, err := cl.SimulateInstantiate(ctx, codeID, label, msg, admin, nil)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "simulated gas for instantiate: %d (offered limit %d)\n", g, gasLimit)
			case "dry-run":
				an, seq, err := cl.Account(ctx)
				if err != nil {
					return err
				}
				tx, err := cl.BuildInstantiateTx(ctx, codeID, label, msg, admin, nil, an, seq)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "dry run: instantiate tx built and signed, %d bytes, NOT sent\n", len(tx))
			default:
				addr, hash, err := cl.Instantiate(ctx, codeID, label, msg, admin, nil)
				if err != nil {
					return fmt.Errorf("instantiate: %w", err)
				}
				jsonLine(out, map[string]any{"contract": addr, "tx": hash})
			}
			return nil
		})
	default: // deploy
		if config == "" {
			return errors.New("--config is required")
		}
		return runDeploy(ctx, df, config, outPath, getenv, out)
	}
}

// execute runs the chosen mode, after enforcing the --yes gate.
func execute(ctx context.Context, df deployFlags, out io.Writer, p plan, do func(ctx context.Context, mode string) error) error {
	switch {
	case df.simulate:
		return do(ctx, "simulate")
	case df.dryRun:
		return do(ctx, "dry-run")
	case !df.yes:
		fmt.Fprintln(out, "\nNothing was sent. Re-run with --yes to sign and broadcast, --dry-run to build and sign only, or --simulate for gas estimates.")
		return errors.New("not executed: --yes is required")
	}
	fmt.Fprintln(out, "\nproceeding (--yes)")
	return do(ctx, "send")
}

func runDeploy(ctx context.Context, df deployFlags, configPath, outPath string, getenv func(string) string, out io.Writer) error {
	prefix := strings.TrimSpace(getenv("ME_BECH32_PREFIX"))
	if prefix == "" {
		return errors.New("ME_BECH32_PREFIX is required (no default: it depends on the chain)")
	}
	cfg, err := LoadDeployConfig(configPath, prefix)
	if err != nil {
		return err
	}
	p := plan{wasm: map[string][]byte{}}
	files := map[string]ContractFile{"multisig": cfg.Contracts.Multisig, "anchor": cfg.Contracts.Anchor, "delegations": cfg.Contracts.Delegations, "treasury": cfg.Contracts.Treasury, "stablecoin": cfg.Contracts.Stablecoin}
	order := cfg.order()
	for _, name := range order {
		w, err := os.ReadFile(files[name].Wasm)
		if err != nil {
			return err
		}
		if pin := strings.ToLower(files[name].Sha256); pin != "" && pin != chain.WasmSHA256(w) {
			return fmt.Errorf("contracts.%s: %s hashes to %s but the config pins %s", name, files[name].Wasm, chain.WasmSHA256(w), pin)
		}
		p.wasm[name] = w
	}
	cl, ccfg, err := deployerClient(getenv, cfg.Gas.StoreCode.GasLimit, cfg.Gas.StoreCode.Fee)
	if err != nil {
		return err
	}
	if cfg.Treasury.Cw20 == "" && cfg.Stablecoin == nil && ccfg.FeeDenom != cfg.Treasury.Denom {
		// not an error in general (the treasury may hold another coin) but almost always a typo
		fmt.Fprintf(out, "note: treasury.denom %q differs from the fee denom %q\n", cfg.Treasury.Denom, ccfg.FeeDenom)
	}
	p.chainID, p.deployer, p.denom = ccfg.ChainID, cl.Address(), ccfg.FeeDenom
	for _, name := range order {
		p.steps = append(p.steps, step{"store_code", name, cfg.Gas.StoreCode})
	}
	for _, name := range order {
		p.steps = append(p.steps, step{"instantiate", name, cfg.Gas.Instantiate})
	}
	if err := preflight(ctx, cl, df.expectChainID, ccfg.ChainID, p, out); err != nil {
		return err
	}
	if cfg.Multisig != nil {
		fmt.Fprintf(out, "  admin:         a %s multisig, deployed first, becomes the admin of all three contracts (it can migrate them) and a delegations admin\n", cfg.Multisig.describe())
		fmt.Fprintf(out, "  WARNING:       %s\n", multisigLockWarning)
	} else if cfg.Admin != "" {
		fmt.Fprintf(out, "  admin:         %s (may migrate all three contracts)\n", cfg.Admin)
	} else {
		fmt.Fprintf(out, "  admin:         none (contracts are immutable)\n")
	}
	if !df.yes && !df.dryRun && !df.simulate {
		fmt.Fprintln(out, "\nNothing was sent. Re-run with --yes to sign and broadcast, --dry-run to build and sign only, or --simulate for gas estimates.")
		return errors.New("not executed: --yes is required")
	}

	storeCl, err := cl.WithLimits(cfg.Gas.StoreCode.GasLimit, cfg.Gas.StoreCode.Fee)
	if err != nil {
		return err
	}
	instCl, err := cl.WithLimits(cfg.Gas.Instantiate.GasLimit, cfg.Gas.Instantiate.Fee)
	if err != nil {
		return err
	}
	label := func(name string) string { return cfg.LabelPrefix + "-" + name }

	if df.simulate {
		for _, name := range order {
			g, err := storeCl.SimulateStoreCode(ctx, p.wasm[name])
			if err != nil {
				return fmt.Errorf("simulate store-code %s: %w", name, err)
			}
			fmt.Fprintf(out, "simulated gas, store-code %-12s %d (offered limit %d)\n", name, g, cfg.Gas.StoreCode.GasLimit)
		}
		fmt.Fprintln(out, "instantiate cannot be simulated before its code is stored; once stored, run: chainctl instantiate ... --simulate")
		return nil
	}

	if df.dryRun {
		an, seq, err := cl.Account(ctx)
		if err != nil {
			return err
		}
		inits := map[string][]byte{}
		eff := cfg.withMultisig(cl.Address()) // placeholder address: the multisig's real one exists only after instantiating it
		if cfg.Multisig != nil {
			inits["multisig"], err = cfg.Multisig.initMsg()
			if err != nil {
				return err
			}
		}
		inits["anchor"], _ = eff.anchorInit()
		inits["delegations"], _ = eff.delegationsInit()
		token := ""
		if cfg.Stablecoin != nil {
			inits["stablecoin"], _ = cfg.Stablecoin.initMsg()
			token = cl.Address() // placeholder: the token's real address exists only after instantiating it
		}
		inits["treasury"], _ = eff.treasuryInit(cl.Address(), token) // placeholder address: the real one exists only after instantiating delegations
		for _, name := range order {
			tx, err := storeCl.BuildStoreCodeTx(ctx, p.wasm[name], an, seq)
			if err != nil {
				return err
			}
			seq++
			fmt.Fprintf(out, "dry run: store-code %-12s signed tx %d bytes, wasm %d bytes sha256 %s\n", name, len(tx), len(p.wasm[name]), chain.WasmSHA256(p.wasm[name]))
		}
		for i, name := range order {
			admin := eff.Admin
			if name == "multisig" {
				admin = "" // the multisig's own code is not migratable
			}
			tx, err := instCl.BuildInstantiateTx(ctx, uint64(i+1), label(name), inits[name], admin, nil, an, seq)
			if err != nil {
				return err
			}
			seq++
			fmt.Fprintf(out, "dry run: instantiate %-12s signed tx %d bytes, msg %d bytes (code id and the treasury's delegations address are placeholders)\n", name, len(tx), len(inits[name]))
		}
		fmt.Fprintln(out, "dry run complete: nothing was broadcast")
		return nil
	}

	// --yes: send. The result file is rewritten after every transaction so a failure part-way
	// still leaves the code ids and addresses created so far on disk.
	if _, err := os.Stat(outPath); err == nil {
		return fmt.Errorf("%s already exists: refusing to overwrite a previous deployment result (move it first)", outPath)
	}
	d := &Deployment{ChainID: ccfg.ChainID, Deployer: cl.Address(), Admin: cfg.Admin, Contracts: map[string]*DeployedContract{},
		Fees: map[string]string{"total": p.totalFees().String() + ccfg.FeeDenom}}
	for _, name := range order {
		d.Contracts[name] = &DeployedContract{Label: label(name), WasmSHA256: chain.WasmSHA256(p.wasm[name]), WasmSize: len(p.wasm[name])}
	}
	save := func() error {
		b, _ := json.MarshalIndent(d, "", "  ")
		return os.WriteFile(outPath, append(b, '\n'), 0o644)
	}
	if err := save(); err != nil {
		return err
	}
	fail := func(err error) error { return fmt.Errorf("%w (progress so far is in %s)", err, outPath) }

	for _, name := range order {
		id, hash, err := storeCl.StoreCode(ctx, p.wasm[name])
		if hash != "" {
			d.Contracts[name].StoreTx = hash
		}
		if err != nil {
			_ = save()
			return fail(fmt.Errorf("store-code %s: %w", name, err))
		}
		d.Contracts[name].CodeID = id
		_ = save()
		fmt.Fprintf(out, "stored %-12s code_id=%d tx=%s\n", name, id, hash)
	}
	eff := cfg // with a multisig, set to cfg plus the multisig's address once it exists
	for _, name := range order {
		var msg []byte
		admin := eff.Admin
		switch name {
		case "multisig":
			msg, _ = cfg.Multisig.initMsg()
			admin = "" // the multisig's own code is not migratable
		case "anchor":
			msg, _ = eff.anchorInit()
		case "delegations":
			msg, _ = eff.delegationsInit()
		case "stablecoin":
			msg, _ = cfg.Stablecoin.initMsg()
		case "treasury":
			token := ""
			if sc := d.Contracts["stablecoin"]; sc != nil {
				token = sc.Address
			}
			msg, _ = eff.treasuryInit(d.Contracts["delegations"].Address, token)
		}
		addr, hash, err := instCl.Instantiate(ctx, d.Contracts[name].CodeID, label(name), msg, admin, nil)
		if hash != "" {
			d.Contracts[name].InstantiateTx = hash
		}
		if err != nil {
			_ = save()
			return fail(fmt.Errorf("instantiate %s: %w", name, err))
		}
		d.Contracts[name].Address = addr
		if name == "multisig" {
			eff = cfg.withMultisig(addr)
			d.Admin = addr
		}
		_ = save()
		fmt.Fprintf(out, "instantiated %-12s %s tx=%s\n", name, addr, hash)
	}
	d.Complete = true
	d.Env = map[string]string{
		"ME_ANCHOR_CONTRACT":      d.Contracts["anchor"].Address,
		"ME_DELEGATIONS_CONTRACT": d.Contracts["delegations"].Address,
		"ME_TREASURY_CONTRACT":    d.Contracts["treasury"].Address,
	}
	if m := d.Contracts["multisig"]; m != nil {
		d.Env["ME_MULTISIG_CONTRACT"] = m.Address
	}
	if sc := d.Contracts["stablecoin"]; sc != nil {
		d.Env["ME_STABLECOIN_CONTRACT"] = sc.Address
	} else if cfg.Treasury.Cw20 != "" {
		d.Env["ME_STABLECOIN_CONTRACT"] = cfg.Treasury.Cw20
	}
	if err := save(); err != nil {
		return err
	}
	fmt.Fprintf(out, "deployment complete: result written to %s\n", outPath)
	return nil
}

// runAddress prints the deployer account's address (the one to fund). It makes no network request.
func runAddress(rest []string, getenv func(string) string, out io.Writer) error {
	if len(rest) > 0 {
		return fmt.Errorf("unexpected argument %q", rest[0])
	}
	prefix := strings.TrimSpace(getenv("ME_BECH32_PREFIX"))
	if prefix == "" {
		return errors.New("ME_BECH32_PREFIX is required (no default: it depends on the chain)")
	}
	ks, err := chain.KeyFromEnv(getenv, "ME_DEPLOYER_KMS_KEY", "ME_DEPLOYER_KEY_HEX")
	if err != nil {
		return err
	}
	// NewClient needs a complete config, but nothing is sent: the REST URL, chain id and fee are placeholders.
	cfg := chain.Config{RESTURL: "http://unused.invalid", ChainID: "unused", Bech32Prefix: prefix, FeeDenom: "unused", FeeAmount: "0", GasLimit: 1}
	ks.Apply(&cfg)
	cl, err := chain.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chain configuration: %w", err)
	}
	fmt.Fprintln(out, cl.Address())
	return nil
}
