package chainsim

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chainctl"
)

const (
	execGas   = uint64(400_000)
	storeGas  = uint64(6_000_000)
	instGas   = uint64(800_000)
	minPrice  = 0.02
	centsUnit = "10000" // umec per US cent
)

type env struct {
	t   *testing.T
	c   *Chain
	env map[string]string
	dir string
}

func (e *env) ctl(args ...string) (string, error) {
	var out, errOut bytes.Buffer
	if sends(args) {
		args = append(append([]string{}, args...), "--yes") // raw sending commands do nothing without it
	}
	err := chainctl.Run(ctx(e.t), args, func(k string) string { return e.env[k] }, &out, &errOut)
	if err != nil {
		return out.String(), fmt.Errorf("%w\n%s", err, errOut.String())
	}
	return out.String(), nil
}

// sends reports raw sending commands, which need --yes; deploy sets its own flags and status/address only read.
func sends(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "deploy", "store-code", "instantiate", "address", "help":
		return false
	}
	for _, a := range args {
		if a == "status" {
			return false
		}
	}
	return true
}

func hexKey(a Account) string { return hex.EncodeToString(a.Key) }

func checksums(t *testing.T) map[string]string {
	t.Helper()
	b := workingArtifact(t, "checksums.txt")
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(l)
		m[f[1]] = f[0]
	}
	return m
}

type gasLog struct{ rows [][3]string }

func (g *gasLog) add(op string, used int64, limit uint64) {
	g.rows = append(g.rows, [3]string{op, fmt.Sprint(used), fmt.Sprint(limit)})
}

// TestEndToEnd drives the three contracts (built so the real VM can run them, see workingArtifacts) through the real chain with our tooling only.
func TestEndToEnd(t *testing.T) {
	c := New(t, Options{Accounts: []string{"deployer", "operator", "agent", "admin", "funder", "stranger"}})
	acc := c.Accounts
	gas := &gasLog{}
	defer func() {
		t.Log("GAS USED PER OPERATION (limit in brackets)")
		for _, r := range gas.rows {
			t.Logf("  %-42s %9s  [%s]", r[0], r[1], r[2])
		}
	}()

	e := &env{t: t, c: c, dir: t.TempDir(), env: map[string]string{
		"ME_REST_URL": c.URL, "ME_CHAIN_ID": c.ChainID, "ME_EXPECT_CHAIN_ID": c.ChainID, "ME_BECH32_PREFIX": HubPrefix, "ME_FEE_DENOM": HubFeeDenom,
		"ME_DEPLOYER_KEY_HEX": hexKey(acc["deployer"]),
	}}
	logPub := lib.DevSigner(lib.RoleLog).DID
	rulesSigner := lib.DevSigner(lib.RoleRules)

	// ---- deploy.json from the real artifacts, pinned to checksums.txt ----
	sums := checksums(t)
	art := func(n string) map[string]any {
		abs, _ := filepath.Abs(filepath.Join(workingArtifacts(t), n))
		return map[string]any{"wasm": abs, "sha256": sums[n]}
	}
	cfg := map[string]any{
		"contracts":    map[string]any{"anchor": art("glassbox_anchor.wasm"), "delegations": art("glassbox_delegations.wasm"), "treasury": art("glassbox_treasury.wasm")},
		"anchor":       map[string]any{"operators": []string{acc["operator"].Addr}, "log_pubkey": logPub},
		"delegations":  map[string]any{"admins": []string{acc["admin"].Addr}},
		"treasury":     map[string]any{"denom": HubFeeDenom, "rules_pubkey": rulesSigner.DID, "units_per_cent": centsUnit},
		"label_prefix": "glassbox-sim",
		"admin":        acc["deployer"].Addr,
		"gas": map[string]any{"store_code": map[string]any{"gas_limit": storeGas, "fee": feeFor(storeGas)},
			"instantiate": map[string]any{"gas_limit": instGas, "fee": feeFor(instGas)}},
	}
	writeJSON := func(name string, v any) string {
		b, _ := json.MarshalIndent(v, "", " ")
		p := filepath.Join(e.dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfgPath := writeJSON("deploy.json", cfg)
	depPath := filepath.Join(e.dir, "deployment.json")

	t.Run("preflight against the real node", func(t *testing.T) {
		h0 := c.Height()
		out, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--dry-run")
		if err != nil || !strings.Contains(out, "dry run complete") || !strings.Contains(out, "code upload:   ") {
			t.Fatalf("dry run: %v\n%s", err, out)
		}
		t.Logf("real preflight output:\n%s", out)
		if _, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", "some-other-chain-1", "--yes"); err == nil {
			t.Fatal("deploy accepted a wrong --expect-chain-id")
		}
		// a fee below 0.02 umec/gas is refused before anything is signed
		low := map[string]any{}
		b, _ := json.Marshal(cfg)
		json.Unmarshal(b, &low)
		low["gas"].(map[string]any)["instantiate"].(map[string]any)["fee"] = "1000"
		if _, err := e.ctl("deploy", "--config", writeJSON("low.json", low), "--out", depPath, "--expect-chain-id", HubChainID, "--yes"); err == nil || !strings.Contains(err.Error(), "minimum gas price") {
			t.Fatalf("low fee: %v", err)
		}
		if c.Height() != h0 {
			t.Fatalf("a block was produced (%d -> %d): something was sent", h0, c.Height())
		}
	})

	var dep chainctl.Deployment
	t.Run("deploy the three contracts with chainctl", func(t *testing.T) {
		out, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--yes")
		if err != nil {
			t.Fatalf("deploy: %v\n%s", err, out)
		}
		raw, _ := os.ReadFile(depPath)
		if err := json.Unmarshal(raw, &dep); err != nil || !dep.Complete {
			t.Fatalf("deployment.json: %v %s", err, raw)
		}
		for _, n := range []string{"anchor", "delegations", "treasury"} {
			d := dep.Contracts[n]
			if d.Address == "" || d.CodeID == 0 {
				t.Fatalf("%s: %+v", n, d)
			}
			// the chain's own store_code checksum equals the artifact's (StoreCode verified it); and the
			// real chain reports the contract under the code id we were told
			gs, gi := c.GasUsed(d.StoreTx), c.GasUsed(d.InstantiateTx)
			if gs == 0 || gi == 0 || uint64(gs) > storeGas || uint64(gi) > instGas {
				t.Fatalf("%s gas store=%d instantiate=%d", n, gs, gi)
			}
			// the read-only verification commands in docs/me-testnet.md, against the real gateway
			var ci struct {
				CodeInfo struct {
					DataHash string `json:"data_hash"`
				} `json:"code_info"`
			}
			getJSON(t, c.URL+fmt.Sprintf("/cosmwasm/wasm/v1/code/%d", d.CodeID), &ci)
			if !strings.EqualFold(ci.CodeInfo.DataHash, d.WasmSHA256) {
				t.Fatalf("%s: chain data_hash %s != deployment.json wasm_sha256 %s", n, ci.CodeInfo.DataHash, d.WasmSHA256)
			}
			var inf struct {
				ContractInfo struct {
					CodeID  string `json:"code_id"`
					Creator string `json:"creator"`
					Admin   string `json:"admin"`
					Label   string `json:"label"`
				} `json:"contract_info"`
			}
			getJSON(t, c.URL+"/cosmwasm/wasm/v1/contract/"+d.Address, &inf)
			if inf.ContractInfo.CodeID != fmt.Sprint(d.CodeID) || inf.ContractInfo.Creator != acc["deployer"].Addr || inf.ContractInfo.Admin != acc["deployer"].Addr || inf.ContractInfo.Label != d.Label {
				t.Fatalf("%s: contract info %+v", n, inf.ContractInfo)
			}
			gas.add("store-code "+n, gs, storeGas)
			gas.add("instantiate "+n, gi, instGas)
		}
		if dep.Env["ME_TREASURY_CONTRACT"] != dep.Contracts["treasury"].Address {
			t.Fatal("env block")
		}
		// the treasury was instantiated pointing at the real delegations address
		cl := clientFor(t, c, "stranger", execGas)
		if _, err := cl.SmartQuery(ctx(t), dep.Contracts["treasury"].Address, []byte(`{"balance":{}}`)); err != nil {
			t.Fatalf("treasury balance query: %v", err)
		}
	})
	if dep.Env == nil {
		t.Fatal("deployment failed; nothing further can run")
	}
	anchorAddr, delAddr, treasury := dep.Contracts["anchor"].Address, dep.Contracts["delegations"].Address, dep.Contracts["treasury"].Address

	e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
	e.env["ME_FEE_AMOUNT"] = feeFor(execGas)
	e.env["ME_GAS_LIMIT"] = fmt.Sprint(execGas)
	e.env["ME_DELEGATIONS_CONTRACT"] = delAddr

	tokenHash := "sha256:" + strings.Repeat("ab", 32)
	t.Run("register a delegation with chainctl", func(t *testing.T) {
		exp := c.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
		out, err := e.ctl("register-delegation", "--id", "dlg_1", "--agent-address", acc["agent"].Addr, "--token-hash", tokenHash,
			"--per-tx-cents", "50000", "--per-period-cents", "100000", "--period-secs", "86400", "--expires", exp)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		gas.add("register delegation (chainctl)", c.GasUsed(strings.TrimSpace(out)), execGas)
		raw, err := clientFor(t, c, "stranger", execGas).SmartQuery(ctx(t), delAddr, []byte(`{"get":{"id":"dlg_1"}}`))
		if err != nil || !strings.Contains(string(raw), acc["agent"].Addr) {
			t.Fatalf("delegation query: %s %v", raw, err)
		}
	})

	t.Run("deposit into the treasury", func(t *testing.T) {
		cl := clientFor(t, c, "funder", execGas)
		res, err := cl.ExecuteTx(ctx(t), treasury, []byte(`{"deposit":{"donation_ref":"don_1","program":"flood"}}`), []chain.Coin{{Denom: HubFeeDenom, Amount: "2000000000"}})
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := res.Attr("wasm-glassbox_deposit", "amount"); v != "2000000000" {
			t.Fatalf("deposit event: %+v", res.Events)
		}
		gas.add("treasury deposit", int64(res.GasUsed), execGas)
		if got := c.Balance(treasury, HubFeeDenom); got != "2000000000" {
			t.Fatalf("treasury balance %s", got)
		}
	})

	t.Run("anchor a Go-signed checkpoint and look it up", func(t *testing.T) {
		op := clientFor(t, c, "operator", execGas)
		root := sha256.Sum256([]byte("root 13"))
		cp := lib.SignCheckpoint(lib.DevSigner(lib.RoleLog), "glassbox", 13, root[:], c.Now().UTC().Format(time.RFC3339))
		msg, err := chain.AnchorMsg(cp)
		if err != nil {
			t.Fatal(err)
		}
		res, err := op.ExecuteTx(ctx(t), anchorAddr, msg, nil)
		if err != nil {
			t.Fatalf("anchor: %v", err)
		}
		gas.add("anchor checkpoint", int64(res.GasUsed), execGas)
		for k, want := range map[string]string{"log_id": "glassbox", "size": "13", "root": cp.Root, "_contract_address": anchorAddr} {
			if got, _ := res.Attr("wasm-glassbox_anchor", k); got != want {
				t.Fatalf("event %s = %q, want %q (events %+v)", k, got, want, res.Events)
			}
		}
		// the same event, as the anchor service's Lookup reads it: save the REAL REST responses
		recordFixture(t, c, "real-anchor-tx.json", res.Hash)

		// non-operator, size not increasing, and a bad signature are real chain errors
		strangerCl := clientFor(t, c, "stranger", execGas)
		sres, err := strangerCl.ExecuteTx(ctx(t), anchorAddr, msg, nil)
		wantFail(t, c, sres, err, "unauthorized: sender is not an operator")
		recordFixture(t, c, "real-failed-anchor-tx.json", sres.Hash)

		cp2 := lib.SignCheckpoint(lib.DevSigner(lib.RoleRules), "glassbox", 14, root[:], c.Now().UTC().Format(time.RFC3339)) // wrong key
		bad, _ := chain.AnchorMsg(cp2)
		bres, err := op.ExecuteTx(ctx(t), anchorAddr, bad, nil)
		wantFail(t, c, bres, err, "log signature is not valid")
		bres, err = op.ExecuteTx(ctx(t), anchorAddr, msg, nil)
		wantFail(t, c, bres, err, "must be greater than the last anchored size")

		// and the contract's own state agrees
		raw, err := op.SmartQuery(ctx(t), anchorAddr, []byte(`{"latest":{"log_id":"glassbox"}}`))
		if err != nil || !strings.Contains(string(raw), cp.Root) {
			t.Fatalf("latest: %s %v", raw, err)
		}
	})

	recipient := func() string {
		k := sha256.Sum256([]byte("chainsim/recipient"))
		a, _ := chain.AddressFromPubKey(HubPrefix, pubOf(k[:]))
		return a
	}()
	otherRecipient := func() string {
		k := sha256.Sum256([]byte("chainsim/recipient2"))
		a, _ := chain.AddressFromPubKey(HubPrefix, pubOf(k[:]))
		return a
	}()
	salt := bytes.Repeat([]byte{7}, 32)
	mkApproval := func(caseID string, usd float64, rcpt string, valid time.Duration) lib.Approval {
		ap := lib.Approval{ChainID: c.ChainID, Treasury: treasury, CaseID: caseID, AmountUSD: usd, RecipientCommitment: chain.RecipientCommitment(salt, rcpt, caseID),
			DecisionLeaf: "sha256:" + strings.Repeat("01", 32), Expires: c.Now().Add(valid).UTC().Format(time.RFC3339)}
		if err := ap.Sign(rulesSigner); err != nil {
			t.Fatal(err)
		}
		return ap
	}
	agent := clientFor(t, c, "agent", execGas)

	t.Run("pay through the gateway's message path", func(t *testing.T) {
		ap := mkApproval("case_e2e", 180.5, recipient, 24*time.Hour)
		before := c.Balance(treasury, HubFeeDenom)
		res, err := chain.PayCase(ctx(t), agent, treasury, ap, recipient, salt, "dlg_1")
		if err != nil || res.Adopted || len(res.TxRef) != 64 {
			t.Fatalf("pay: %+v %v", res, err)
		}
		// The real REST tx search refuses a custom wasm event type (SDK 0.47's regexp has no hyphen),
		// so the lookup scans the treasury's executions instead.
		resp, err := http.Get(c.URL + "/cosmos/tx/v1beta1/txs?events=" + url.QueryEscape(chain.PayoutEvent+".case_id=case_e2e"))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 || !strings.Contains(string(body), "should be of the format") {
			t.Fatalf("expected the real gateway to refuse the hyphenated event type, got %d %s", resp.StatusCode, body)
		}
		if _, _, err := agent.FindTxsByEvent(ctx(t), chain.PayoutEvent, "case_id", "case_e2e", 1, 100); !errors.Is(err, chain.ErrEventSearchUnsupported) {
			t.Fatalf("FindTxsByEvent: %v", err)
		}
		txs, err := agent.FindContractTxs(ctx(t), treasury, chain.PayoutEvent, "case_id", "case_e2e")
		if err != nil || len(txs) != 1 || txs[0].Hash != res.TxRef {
			t.Fatalf("search by event: %v %v", txs, err)
		}
		tx := txs[0]
		gas.add("treasury pay (ed25519 verify + bank send)", int64(tx.GasUsed), execGas)
		if tx.GasUsed == 0 || tx.GasUsed > execGas {
			t.Fatalf("gas used %d vs limit %d", tx.GasUsed, execGas)
		}
		for k, want := range map[string]string{"case_id": "case_e2e", "amount": "180500000", "denom": HubFeeDenom, "recipient": recipient, "_contract_address": treasury} {
			if got, _ := tx.Attr(chain.PayoutEvent, k); got != want {
				t.Fatalf("payout event %s = %q want %q", k, got, want)
			}
		}
		if got := c.Balance(recipient, HubFeeDenom); got != "180500000" {
			t.Fatalf("recipient balance %s", got)
		}
		wantTreasury := "1819500000"
		if got := c.Balance(treasury, HubFeeDenom); got != wantTreasury {
			t.Fatalf("treasury balance %s (before %s), want %s", got, before, wantTreasury)
		}
		p, err := chain.QueryPayout(ctx(t), agent, treasury, "case_e2e")
		if err != nil || p == nil || p.AmountCents != 18050 || p.Recipient != recipient || p.DelegationID != "dlg_1" {
			t.Fatalf("payout query: %+v %v", p, err)
		}
		// asking again adopts the original transaction and sends nothing
		seqBefore := accountSeq(t, agent)
		res2, err := chain.PayCase(ctx(t), agent, treasury, ap, recipient, salt, "dlg_1")
		if err != nil || !res2.Adopted || res2.TxRef != res.TxRef || accountSeq(t, agent) != seqBefore {
			t.Fatalf("second PayCase: %+v %v", res2, err)
		}
		// a different recipient for the same case is a distinct error, still nothing sent
		ap2 := mkApproval("case_e2e", 180.5, otherRecipient, 24*time.Hour)
		if _, err := chain.PayCase(ctx(t), agent, treasury, ap2, otherRecipient, salt, "dlg_1"); !errors.Is(err, chain.ErrPayoutMismatch) || accountSeq(t, agent) != seqBefore {
			t.Fatalf("mismatch: %v", err)
		}
	})

	t.Run("slow confirmation: forced timeout, then the retry adopts the original payout", func(t *testing.T) {
		a := c.Accounts["agent"]
		slow, err := chain.NewClient(chain.Config{RESTURL: c.URL, ChainID: c.ChainID, Bech32Prefix: HubPrefix, FeeDenom: HubFeeDenom,
			FeeAmount: feeFor(execGas), GasLimit: execGas, PrivateKey: a.Key, PollInterval: 20 * time.Millisecond, PollTimeout: 400 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		ap := mkApproval("case_slow", 99.99, recipient, 24*time.Hour)
		rcptBefore := c.Balance(recipient, HubFeeDenom)
		seq := accountSeq(t, slow)

		c.Pause() // the node accepts the transaction but produces no block
		_, err = chain.PayCase(ctx(t), slow, treasury, ap, recipient, salt, "dlg_1")
		var ni *chain.NotIncludedError
		if !errors.As(err, &ni) {
			t.Fatalf("expected a not-included error, got: %v", err)
		}
		if p, err := chain.QueryPayout(ctx(t), slow, treasury, "case_slow"); err != nil || p != nil {
			t.Fatalf("payout visible while paused: %+v %v", p, err)
		}
		c.Resume()
		deadline := time.Now().Add(15 * time.Second)
		for {
			p, err := chain.QueryPayout(ctx(t), slow, treasury, "case_slow")
			if err != nil {
				t.Fatal(err)
			}
			if p != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the transaction never landed after Resume")
			}
			time.Sleep(30 * time.Millisecond)
		}
		// the retry must not submit again, and returns the original transaction
		res, err := chain.PayCase(ctx(t), slow, treasury, ap, recipient, salt, "dlg_1")
		if err != nil || !res.Adopted || res.TxRef != ni.Hash {
			t.Fatalf("retry: %+v %v (original %s)", res, err, ni.Hash)
		}
		if got := accountSeq(t, slow); got != seq+1 {
			t.Fatalf("sequence %d, want %d: the retry sent a second transaction", got, seq+1)
		}
		txs, _ := slow.FindContractTxs(ctx(t), treasury, chain.PayoutEvent, "case_id", "case_slow")
		if len(txs) != 1 {
			t.Fatalf("%d payout transactions for the case", len(txs))
		}
		if got := c.Balance(recipient, HubFeeDenom); got == rcptBefore {
			t.Fatal("recipient was not paid")
		}
		gas.add("treasury pay (slow-confirmation case)", int64(txs[0].GasUsed), execGas)
	})

	t.Run("the contract's own rejections arrive as real chain errors", func(t *testing.T) {
		payRaw := func(cl *chain.Client, ap lib.Approval, rcpt, caseID string) (*chain.TxResult, error) {
			msg, err := chain.PayMsg(ap, rcpt, salt, caseID, "dlg_1")
			if err != nil {
				t.Fatal(err)
			}
			return cl.ExecuteTx(ctx(t), treasury, msg, nil)
		}
		treasuryBefore, rcptBefore := c.Balance(treasury, HubFeeDenom), c.Balance(recipient, HubFeeDenom)
		seq := accountSeq(t, agent)

		// double pay: bypass PayCase, send the same case again
		res, err := payRaw(agent, mkApproval("case_e2e", 180.5, recipient, time.Hour), recipient, "case_e2e")
		wantFail(t, c, res, err, "case case_e2e has already been paid")
		// wrong recipient: the approval commits to `recipient`, the message reveals another
		ap := mkApproval("case_wr", 50, recipient, time.Hour)
		res, err = payRaw(agent, ap, otherRecipient, "case_wr")
		wantFail(t, c, res, err, "recipient is not the one the approval commits to")
		// over the per-transaction cap ($500)
		res, err = payRaw(agent, mkApproval("case_cap", 600, recipient, time.Hour), recipient, "case_cap")
		wantFail(t, c, res, err, "amount exceeds the per-transaction cap")
		// bad signature: approval signed by another key
		forged := mkApproval("case_sig", 50, recipient, time.Hour)
		forged.AmountUSD = 50
		other := lib.DevSigner(lib.RoleLog)
		if err := forged.Sign(other); err != nil {
			t.Fatal(err)
		}
		res, err = payRaw(agent, forged, recipient, "case_sig")
		wantFail(t, c, res, err, "approval signature is not valid for the rules key")
		// not the delegated agent
		res, err = payRaw(clientFor(t, c, "stranger", execGas), mkApproval("case_ag", 50, recipient, time.Hour), recipient, "case_ag")
		wantFail(t, c, res, err, "sender is not the delegated agent")
		// funds attached
		msg, _ := chain.PayMsg(mkApproval("case_funds", 50, recipient, time.Hour), recipient, salt, "case_funds", "dlg_1")
		res, err = agent.ExecuteTx(ctx(t), treasury, msg, []chain.Coin{{Denom: HubFeeDenom, Amount: "1"}})
		wantFail(t, c, res, err, "this message takes no funds")

		if got := c.Balance(treasury, HubFeeDenom); got != treasuryBefore {
			t.Fatalf("treasury moved: %s -> %s", treasuryBefore, got)
		}
		if got := c.Balance(recipient, HubFeeDenom); got != rcptBefore {
			t.Fatalf("recipient moved: %s -> %s", rcptBefore, got)
		}
		// each failed transaction still consumed a sequence number and paid a fee, so the next works
		if got := accountSeq(t, agent); got != seq+5 {
			t.Fatalf("sequence %d, want %d", got, seq+5)
		}
		if p, _ := chain.QueryPayout(ctx(t), agent, treasury, "case_wr"); p != nil {
			t.Fatal("a rejected case shows as paid")
		}
	})

	t.Run("fees, gas and sequence numbers under the real ante handler", func(t *testing.T) {
		// 0.02 umec/gas: gas 150001 needs ceil(3000.02) = 3001
		const g = uint64(150_001)
		dep := []byte(`{"deposit":{"donation_ref":"fee_probe","program":"p"}}`)
		coin := []chain.Coin{{Denom: HubFeeDenom, Amount: "1000"}}
		okCl := clientWithFee(t, c, "funder", g, "3001")
		res, err := okCl.ExecuteTx(ctx(t), treasury, dep, coin)
		if err != nil {
			t.Fatalf("exactly the minimum fee refused: %v", err)
		}
		gas.add("deposit with exactly the minimum fee (gas 150001)", int64(res.GasUsed), g)
		h := c.Height()
		seq := accountSeq(t, okCl)
		for _, fee := range []string{"3000", "0", "1"} {
			cl := clientWithFee(t, c, "funder", g, fee)
			_, err := cl.ExecuteTx(ctx(t), treasury, dep, coin)
			if err == nil || !strings.Contains(err.Error(), "insufficient fee") || !strings.Contains(err.Error(), "broadcast rejected") {
				t.Fatalf("fee %s: %v", fee, err)
			}
		}
		if c.Height() != h || accountSeq(t, okCl) != seq {
			t.Fatal("a refused transaction was included or consumed a sequence number")
		}
		t.Logf("real insufficient-fee error: %v", func() error {
			_, err := clientWithFee(t, c, "funder", g, "3000").ExecuteTx(ctx(t), treasury, dep, coin)
			return err
		}())
		// out of gas: included, failed, fee still paid
		tiny := clientFor(t, c, "funder", 60_000)
		res, err = tiny.ExecuteTx(ctx(t), treasury, dep, coin)
		if err == nil {
			t.Fatalf("60k gas sufficed? used %d", res.GasUsed)
		}
		t.Logf("real out-of-gas error: %v", err)
	})

	t.Run("smart query: which base64 alphabet the real REST gateway accepts", func(t *testing.T) {
		q := []byte(`{"payout":{"case_id":"???>>>~~~"}}`) // encodes with both '+' and '/' (std) / '-' and '_' (url)
		get := func(enc string) (int, string) {
			resp, err := http.Get(c.URL + "/cosmwasm/wasm/v1/contract/" + treasury + "/smart/" + enc)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return resp.StatusCode, strings.TrimSpace(string(b))
		}
		std, urlp := base64.StdEncoding.EncodeToString(q), base64.URLEncoding.EncodeToString(q)
		if std == urlp {
			t.Fatal("test query does not distinguish the alphabets")
		}
		for name, enc := range map[string]string{"url-safe padded": urlp, "url-safe unpadded": base64.RawURLEncoding.EncodeToString(q),
			"std padded, escaped": url.PathEscape(std), "std padded, raw": std} {
			code, body := get(enc)
			t.Logf("  %-22s -> HTTP %d %.80s", name, code, body)
		}
		if code, body := get(urlp); code != 200 || !strings.Contains(body, `"data":null`) {
			t.Fatalf("the client's encoding (url-safe, padded) was not accepted: %d %s", code, body)
		}
	})

	t.Run("expired approval and revoked delegation", func(t *testing.T) {
		ap := mkApproval("case_exp", 50, recipient, time.Hour)
		c.Advance(2 * time.Hour)
		c.Mine() // move the clock into a block
		msg, _ := chain.PayMsg(ap, recipient, salt, "case_exp", "dlg_1")
		res, err := agent.ExecuteTx(ctx(t), treasury, msg, nil)
		wantFail(t, c, res, err, "approval has expired")

		if out, err := e.ctl("revoke-delegation", "--id", "dlg_1"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		ap = mkApproval("case_rev", 50, recipient, 24*time.Hour)
		msg, _ = chain.PayMsg(ap, recipient, salt, "case_rev", "dlg_1")
		res, err = agent.ExecuteTx(ctx(t), treasury, msg, nil)
		wantFail(t, c, res, err, "delegation is revoked")
	})
}

func getJSON(t *testing.T, u string, v any) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || json.Unmarshal(b, v) != nil {
		t.Fatalf("GET %s: %d %.300s", u, resp.StatusCode, b)
	}
}

func pubOf(priv []byte) []byte {
	s, _ := chain.LocalSigner(priv)
	return s.PubKey()
}

func accountSeq(t *testing.T, cl *chain.Client) uint64 {
	t.Helper()
	_, s, err := cl.Account(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// wantFail asserts a transaction was included, failed in its block with the contract's own message,
// and that the chain recorded it with a non-zero code.
func wantFail(t *testing.T, c *Chain, res *chain.TxResult, err error, msg string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "failed in block") || !strings.Contains(err.Error(), msg) {
		t.Fatalf("want a chain error containing %q, got: %v", msg, err)
	}
	if res == nil || res.Hash == "" {
		t.Fatalf("no tx result for %q", msg)
	}
	c.storeMu.Lock()
	s, ok := c.txs[res.Hash]
	c.storeMu.Unlock()
	if !ok || s.res.Code == 0 {
		t.Fatalf("chain did not record %s as failed", res.Hash)
	}
	t.Logf("real chain error for %q: code=%d codespace=%s log=%.200s", msg, s.res.Code, s.res.Codespace, s.res.Log)
}

// recordFixture fetches the real REST response for a transaction and, when CHAINSIM_WRITE_FIXTURES=1,
// saves it under testdata/ for services/anchor's Lookup test. Otherwise it checks the saved file has
// the same shape (event types and attribute keys) as what this chain produces now.
func recordFixture(t *testing.T, c *Chain, name, hash string) {
	t.Helper()
	resp, err := http.Get(c.URL + "/cosmos/tx/v1beta1/txs/" + hash)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET tx: %d %s", resp.StatusCode, body)
	}
	path := filepath.Join("testdata", name)
	if os.Getenv("CHAINSIM_WRITE_FIXTURES") == "1" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, body, "", " "); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(path, append(pretty.Bytes(), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Logf("no fixture %s (run with CHAINSIM_WRITE_FIXTURES=1 to create it)", path)
		return
	}
	if shape(t, old) != shape(t, body) {
		t.Fatalf("fixture %s has a different shape than the chain now produces:\n%s\nvs\n%s", name, shape(t, old), shape(t, body))
	}
}

func shape(t *testing.T, raw []byte) string {
	var r struct {
		TxResponse struct {
			Code   int `json:"code"`
			Events []struct {
				Type       string `json:"type"`
				Attributes []struct{ Key string }
			} `json:"events"`
		} `json:"tx_response"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, ev := range r.TxResponse.Events {
		var ks []string
		for _, a := range ev.Attributes {
			ks = append(ks, a.Key)
		}
		sort.Strings(ks)
		parts = append(parts, ev.Type+"("+strings.Join(ks, ",")+")")
	}
	return fmt.Sprintf("code=%d %s", r.TxResponse.Code, strings.Join(parts, " "))
}

// ---- real VM behaviour: wasm the Hub's VM must refuse ----

func TestBulkMemoryWasmIsRejectedByTheRealVM(t *testing.T) {
	c := New(t, Options{Accounts: []string{"deployer"}})
	cl := clientFor(t, c, "deployer", storeGas)

	// control: our pinned-toolchain artifact is accepted (and the chain reports its checksum)
	good := workingArtifact(t, "glassbox_anchor.wasm")
	if _, _, err := cl.StoreCode(ctx(t), good); err != nil {
		t.Fatalf("control: %v", err)
	}

	path := os.Getenv("GLASSBOX_STABLE_WASM")
	if path == "" {
		if _, err := exec.LookPath("cargo"); err != nil {
			t.Skip("cargo is not installed: cannot build the bulk-memory wasm")
		}
		target := t.TempDir()
		cmd := exec.Command("cargo", "+stable", "build", "--release", "--locked", "--offline", "--target", "wasm32-unknown-unknown", "-p", "glassbox-anchor")
		cmd.Dir = filepath.Join("..", "..", "..", "contracts")
		cmd.Env = append(os.Environ(), "CARGO_TARGET_DIR="+target)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("could not build with `cargo +stable` (needs the stable toolchain with the wasm32 target and cached crates): %v\n%.600s", err, out)
		}
		path = filepath.Join(target, "wasm32-unknown-unknown", "release", "glassbox_anchor.wasm")
	}
	bad, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(bad, good) {
		t.Fatal("stable build is identical to the pinned build")
	}
	h := c.Height()
	_, hash, err := cl.StoreCode(ctx(t), bad)
	if err == nil {
		t.Fatalf("the real VM accepted a wasm built by current stable Rust (%d bytes)", len(bad))
	}
	t.Logf("real VM error for the stable-built wasm (%d bytes): %v", len(bad), err)
	// Which stage refused it: the tx was included and failed in its block (the VM ran inside DeliverTx).
	if hash == "" || c.Height() <= h {
		t.Fatalf("expected an included, failed transaction; hash=%q", hash)
	}
	if !strings.Contains(err.Error(), "failed in block") {
		t.Fatalf("unexpected failure stage: %v", err)
	}
}

// The committed artifacts (contracts/artifacts, built by contracts/build.sh) must pass the VM's static
// validation and then actually instantiate. An earlier build on cosmwasm-std 1.4.5 passed store-code
// but aborted on every instantiate under wasmvm 1.4.1 (release_buffer reported length as capacity, which
// the allocator in Rust 1.78 and later asserts on). cosmwasm-std 1.5.x fixes it, and this test is the
// guard that keeps it fixed: only the real VM can see that failure.
func TestCommittedArtifactsInstantiateOnTheRealVM(t *testing.T) {
	c := New(t, Options{Accounts: []string{"deployer"}})
	st := clientFor(t, c, "deployer", storeGas)
	ic := clientFor(t, c, "deployer", instGas)
	me := c.Accounts["deployer"].Addr
	pub := "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	msgs := map[string]string{
		"glassbox_anchor.wasm":      `{"operators":["` + me + `"],"log_pubkey":"` + pub + `"}`,
		"glassbox_delegations.wasm": `{"admins":["` + me + `"]}`,
		"glassbox_treasury.wasm":    `{"denom":"umec","rules_pubkey":"` + pub + `","delegations":"` + me + `","units_per_cent":"1"}`,
	}
	for _, n := range []string{"glassbox_anchor.wasm", "glassbox_delegations.wasm", "glassbox_treasury.wasm"} {
		id, _, err := st.StoreCode(ctx(t), artifact(t, n))
		if err != nil {
			t.Errorf("%s: store-code refused by the real VM: %v", n, err)
			continue
		}
		if _, _, err := ic.Instantiate(ctx(t), id, "probe", []byte(msgs[n]), "", nil); err != nil {
			t.Errorf("%s: committed artifact cannot be instantiated on wasmvm 1.4.1: %v", n, err)
		}
	}
}
