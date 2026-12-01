package chainsim

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chainctl"
)

// sx is a small harness for the upgrade, settings and multisig tests: a chain, chainctl driven
// with the environment a real operator would have, and a table of gas used per operation.
type sx struct {
	t    *testing.T
	c    *Chain
	e    *env
	acc  map[string]Account
	gas  *gasLog
	dep  chainctl.Deployment
	cfg  map[string]any
	rec  *recorder
	sums map[string]string
}

func newSX(t *testing.T, names []string) *sx {
	t.Helper()
	c := New(t, Options{Accounts: names})
	s := &sx{t: t, c: c, acc: c.Accounts, gas: &gasLog{}, rec: &recorder{}, sums: checksums(t)}
	t.Cleanup(func() {
		t.Log("GAS USED PER OPERATION (limit in brackets)")
		for _, r := range s.gas.rows {
			t.Logf("  %-58s %9s  [%s]", r[0], r[1], r[2])
		}
	})
	s.e = &env{t: t, c: c, dir: t.TempDir(), env: map[string]string{
		"ME_REST_URL": c.URL, "ME_CHAIN_ID": c.ChainID, "ME_EXPECT_CHAIN_ID": c.ChainID, "ME_BECH32_PREFIX": HubPrefix, "ME_FEE_DENOM": HubFeeDenom,
		"ME_DEPLOYER_KEY_HEX": hexKey(s.acc["deployer"]),
	}}
	return s
}

func (s *sx) art(name string) map[string]any {
	abs, _ := filepath.Abs(filepath.Join(workingArtifacts(s.t), name))
	return map[string]any{"wasm": abs, "sha256": s.sums[name]}
}

// baseConfig is a deploy.json with the three contracts, a log key and a rules key, and the gas limits.
// The caller adds the admin configuration.
func (s *sx) baseConfig(rules, log *lib.Signer, prefix string) map[string]any {
	return map[string]any{
		"contracts":    map[string]any{"anchor": s.art("glassbox_anchor.wasm"), "delegations": s.art("glassbox_delegations.wasm"), "treasury": s.art("glassbox_treasury.wasm")},
		"anchor":       map[string]any{"operators": []string{s.acc["operator"].Addr}, "log_pubkey": log.DID},
		"delegations":  map[string]any{"admins": []string{s.acc["dadmin"].Addr}},
		"treasury":     map[string]any{"denom": HubFeeDenom, "rules_pubkey": rules.DID, "units_per_cent": centsUnit},
		"label_prefix": prefix,
		"gas": map[string]any{"store_code": map[string]any{"gas_limit": storeGas, "fee": feeFor(storeGas)},
			"instantiate": map[string]any{"gas_limit": instGas, "fee": feeFor(instGas)}},
	}
}

// deploy writes cfg as deploy.json and runs chainctl deploy --yes, then points the environment at the contracts.
func (s *sx) deploy(cfg map[string]any, withMultisig bool) {
	s.t.Helper()
	s.cfg = cfg
	raw, _ := json.MarshalIndent(cfg, "", " ")
	cfgPath := filepath.Join(s.e.dir, "deploy.json")
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		s.t.Fatal(err)
	}
	depPath := filepath.Join(s.e.dir, "deployment.json")
	if out, err := s.e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--yes"); err != nil {
		s.t.Fatalf("deploy: %v\n%s", err, out)
	}
	rawDep, _ := os.ReadFile(depPath)
	if err := json.Unmarshal(rawDep, &s.dep); err != nil || !s.dep.Complete {
		s.t.Fatalf("deployment.json: %v %s", err, rawDep)
	}
	s.e.env["ME_FEE_AMOUNT"] = feeFor(execGas)
	s.e.env["ME_GAS_LIMIT"] = fmt.Sprint(execGas)
	s.e.env["ME_DELEGATIONS_CONTRACT"] = s.addr("delegations")
	s.e.env["ME_TREASURY_CONTRACT"] = s.addr("treasury")
	s.e.env["ME_ANCHOR_CONTRACT"] = s.addr("anchor")
	if withMultisig {
		s.e.env["ME_MULTISIG_CONTRACT"] = s.addr("multisig")
	}
}

func (s *sx) addr(contract string) string { return s.dep.Contracts[contract].Address }

// as runs chainctl signing as the named account.
func (s *sx) as(who string, args ...string) (string, error) {
	s.e.env["ME_ADMIN_KEY_HEX"] = hexKey(s.acc[who])
	defer delete(s.e.env, "ME_ADMIN_KEY_HEX")
	return s.e.ctl(args...)
}

// ok runs it, requires success, records the gas under label (when not empty) and returns the stdout.
func (s *sx) ok(label, who string, args ...string) string {
	s.t.Helper()
	out, err := s.as(who, args...)
	if err != nil {
		s.t.Fatalf("%s as %s: %v", strings.Join(args, " "), who, err)
	}
	if label != "" {
		s.gas.add(label, s.c.GasUsed(strings.Fields(out)[0]), execGas)
	}
	return out
}

// refused requires the chain to include the transaction and fail it with a message containing want.
func (s *sx) refused(who, want string, args ...string) {
	s.t.Helper()
	_, err := s.as(who, args...)
	if err == nil || !strings.Contains(err.Error(), "failed in block") || !strings.Contains(err.Error(), want) {
		s.t.Fatalf("%s as %s: want a chain error containing %q, got: %v", strings.Join(args, " "), who, want, err)
	}
}

// treasuryConfig is the treasury's Config query as the contract answers it.
type sxTreasuryConfig struct {
	Admin            string   `json:"admin"`
	Pausers          []string `json:"pausers"`
	Reserve          string   `json:"reserve"`
	DelaySecs        uint64   `json:"delay_secs"`
	SweepDelaySecs   uint64   `json:"sweep_delay_secs"`
	RequireMeID      bool     `json:"require_me_id"`
	MinKYC           uint8    `json:"min_kyc"`
	Paused           bool     `json:"paused"`
	RulesPubkey      []byte   `json:"rules_pubkey"`
	PendingReserve   *sxPend  `json:"pending_reserve"`
	PendingDelays    *sxPend  `json:"pending_delays"`
	PendingMeIDPol   *sxPend  `json:"pending_me_id_policy"`
	PendingRulesKey  *sxPend  `json:"pending_rules_key"`
	PendingSweep     *sxPend  `json:"pending_sweep"`
	UnitsPerCentText string   `json:"units_per_cent"`
}

type sxPend struct {
	EffectiveAt uint64 `json:"effective_at"`
}

func (s *sx) tconfig() sxTreasuryConfig {
	s.t.Helper()
	out, err := s.e.ctl("treasury", "status")
	if err != nil {
		s.t.Fatalf("status: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		s.t.Fatal(err)
	}
	var cfg sxTreasuryConfig
	if err := json.Unmarshal(m["config"], &cfg); err != nil {
		s.t.Fatal(err)
	}
	return cfg
}

// contractInfo is the chain's own record of a contract: its code id and its CosmWasm (migrate) admin.
func (s *sx) contractInfo(addr string) (codeID uint64, admin string) {
	s.t.Helper()
	var r struct {
		ContractInfo struct {
			CodeID string `json:"code_id"`
			Admin  string `json:"admin"`
		} `json:"contract_info"`
	}
	getJSON(s.t, s.c.URL+"/cosmwasm/wasm/v1/contract/"+addr, &r)
	fmt.Sscan(r.ContractInfo.CodeID, &codeID)
	return codeID, r.ContractInfo.Admin
}

func (s *sx) bal(addr string) *big.Int {
	v, _ := new(big.Int).SetString(s.c.Balance(addr, HubFeeDenom), 10)
	return v
}

func (s *sx) advance(secs uint64) { s.c.Advance(time.Duration(secs) * time.Second) }

// payFixture is a funded treasury with a delegation, an agent client and a way to send approved payments.
type sxPay struct {
	s         *sx
	agent     *chain.Client
	recipient string
	salt      []byte
}

func (s *sx) payFixture() *sxPay {
	s.t.Helper()
	exp := s.c.Now().Add(60 * 24 * time.Hour).UTC().Format(time.RFC3339)
	tokenHash := "sha256:" + strings.Repeat("ab", 32)
	if out, err := s.as("dadmin", "register-delegation", "--id", "dlg_1", "--agent-address", s.acc["agent"].Addr, "--token-hash", tokenHash,
		"--per-tx-cents", "50000", "--per-period-cents", "10000000", "--period-secs", "86400", "--expires", exp); err != nil {
		s.t.Fatalf("register: %v\n%s", err, out)
	}
	if _, err := clientFor(s.t, s.c, "funder", execGas).ExecuteTx(ctx(s.t), s.addr("treasury"), []byte(`{"deposit":{"donation_ref":"don_1","program":"flood"}}`),
		[]chain.Coin{{Denom: HubFeeDenom, Amount: "5000000000"}}); err != nil {
		s.t.Fatal(err)
	}
	k := sha256.Sum256([]byte("chainsim/recipient"))
	rcpt, _ := chain.AddressFromPubKey(HubPrefix, pubOf(k[:]))
	agentCfg := chain.Config{RESTURL: s.c.URL, ChainID: s.c.ChainID, Bech32Prefix: HubPrefix, FeeDenom: HubFeeDenom, FeeAmount: feeFor(execGas), GasLimit: execGas,
		PrivateKey: s.acc["agent"].Key, PollInterval: 20 * time.Millisecond, PollTimeout: 20 * time.Second, HTTPClient: &http.Client{Timeout: 30 * time.Second}}
	agent, err := chain.NewClient(agentCfg)
	if err != nil {
		s.t.Fatal(err)
	}
	return &sxPay{s: s, agent: agent, recipient: rcpt, salt: bytes.Repeat([]byte{7}, 32)}
}

func (p *sxPay) approval(caseID string, usd float64, signer *lib.Signer) lib.Approval {
	ap := lib.Approval{ChainID: p.s.c.ChainID, Treasury: p.s.addr("treasury"), CaseID: caseID, AmountUSD: usd, RecipientCommitment: chain.RecipientCommitment(p.salt, p.recipient, caseID),
		DecisionLeaf: "sha256:" + strings.Repeat("01", 32), Expires: p.s.c.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)}
	if err := ap.Sign(signer); err != nil {
		p.s.t.Fatal(err)
	}
	return ap
}

// raw sends a Pay without PayCase's pre-checks so a refusal reaches the chain.
func (p *sxPay) raw(caseID string, usd float64, signer *lib.Signer) (*chain.TxResult, error) {
	msg, err := chain.PayMsg(p.approval(caseID, usd, signer), p.recipient, p.salt, caseID, "dlg_1")
	if err != nil {
		p.s.t.Fatal(err)
	}
	return p.agent.ExecuteTx(ctx(p.s.t), p.s.addr("treasury"), msg, nil)
}

func (p *sxPay) ok(label, caseID string, usd float64, signer *lib.Signer) {
	p.s.t.Helper()
	res, err := p.raw(caseID, usd, signer)
	if err != nil {
		p.s.t.Fatalf("pay %s: %v", caseID, err)
	}
	if label != "" {
		p.s.gas.add(label, int64(res.GasUsed), execGas)
	}
}

func (p *sxPay) refused(caseID string, usd float64, signer *lib.Signer, want string) {
	p.s.t.Helper()
	before := p.s.bal(p.recipient)
	res, err := p.raw(caseID, usd, signer)
	wantFail(p.s.t, p.s.c, res, err, want)
	if q, _ := chain.QueryPayout(ctx(p.s.t), p.agent, p.s.addr("treasury"), caseID); q != nil {
		p.s.t.Fatalf("a refused payment shows as paid: %s", caseID)
	}
	if p.s.bal(p.recipient).Cmp(before) != 0 {
		p.s.t.Fatalf("the recipient's balance changed on a refused payment")
	}
}

type bigInt = big.Int
