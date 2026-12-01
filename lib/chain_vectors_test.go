package lib_test

// Vectors for the Go -> CosmWasm wire format. contracts/ loads testdata/chain-vectors.json,
// instantiates the contracts with the keys listed here and executes the messages byte for byte.
//
//	GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestChainVectors   # (re)generate testdata/chain-vectors.json
//	go test ./ -run TestChainVectors                            # assert Go still reproduces the file
//
// Everything is deterministic: ed25519 signatures are, and the dev keys are fixed.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"glassbox/lib"
	"glassbox/lib/chain"
)

const chainVectorsPath = "testdata/chain-vectors.json"

type cvConfig struct {
	Bech32Prefix  string `json:"bech32_prefix"`
	Denom         string `json:"denom"`
	UnitsPerCent  uint64 `json:"units_per_cent"`
	BlockTimeUnix int64  `json:"block_time_unix"` // what the contracts' tests set the chain clock to
}

type cvKeys struct {
	LogPubkeyHex   string `json:"log_pubkey_hex"`
	RulesPubkeyHex string `json:"rules_pubkey_hex"`
}

type cvAddresses struct {
	Operator  string `json:"operator"`  // anchor operator, delegations admin, treasury depositor
	Agent     string `json:"agent"`     // the delegated agent; sender of Pay
	Recipient string `json:"recipient"` // beneficiary
	Attacker  string `json:"attacker"`
}

type cvAnchor struct {
	Checkpoint lib.Checkpoint `json:"checkpoint"`
	Msg        string         `json:"msg"` // exact bytes of the ExecuteMsg
}

type cvDelegation struct {
	ID        string `json:"id"`
	TokenHash string `json:"token_hash"`
	Register  string `json:"register_msg"`
	Revoke    string `json:"revoke_msg"`
}

type cvPay struct {
	CaseID       string       `json:"case_id"`
	AmountLexeme string       `json:"amount_usd"`
	SaltHex      string       `json:"salt_hex"`
	Approval     lib.Approval `json:"approval"`
	SigningBytes string       `json:"approval_signing_bytes"` // JCS(approval without sig), for debugging drift
	Msg          string       `json:"msg"`
	ExpectCents  uint64       `json:"expect_cents"`
	ExpectUnits  string       `json:"expect_units"`
	Recipient    string       `json:"recipient"`
}

// cvAdmin carries the admin-control messages and the configuration the contracts are instantiated
// with for them. Addresses are deterministic dev addresses; the contracts' tests instantiate with
// exactly this configuration and execute every message verbatim.
type cvAdmin struct {
	Config struct {
		DelaySecs        uint64 `json:"delay_secs"`
		SweepDelaySecs   uint64 `json:"sweep_delay_secs"`
		GlobalCapCents   uint64 `json:"global_cap_cents"`
		GlobalWindowSecs uint64 `json:"global_window_secs"`
		MaxRateBps       uint32 `json:"max_rate_change_bps"`
	} `json:"config"`
	Addresses struct {
		Admin       string `json:"admin"`
		Pauser      string `json:"pauser"`
		Reserve     string `json:"reserve"`
		NewAdmin    string `json:"new_admin"`
		NewOperator string `json:"new_operator"`
	} `json:"addresses"`
	NewRulesPubkeyHex string            `json:"new_rules_pubkey_hex"`
	NewLogPubkeyHex   string            `json:"new_log_pubkey_hex"`
	Treasury          map[string]string `json:"treasury"`       // name -> exact ExecuteMsg bytes
	Anchor            map[string]string `json:"anchor"`         // name -> exact ExecuteMsg bytes
	Delegations       map[string]string `json:"delegations"`    // name -> exact ExecuteMsg bytes
	RotatedPay        cvPay             `json:"rotated_pay"`    // approved by the NEW rules key
	RotatedAnchor     cvAnchor          `json:"rotated_anchor"` // signed by the NEW log key
}

type chainVectorFile struct {
	Note       string       `json:"_note"`
	Config     cvConfig     `json:"config"`
	Keys       cvKeys       `json:"keys"`
	Addresses  cvAddresses  `json:"addresses"`
	Anchors    []cvAnchor   `json:"anchors"`
	Delegation cvDelegation `json:"delegation"`
	Pays       []cvPay      `json:"pays"`
	Admin      cvAdmin      `json:"admin"`
	// Added later; new top-level sections keep every section above byte-identical.
	Settings cvSettings `json:"settings"`
	MeID     cvMeID     `json:"me_id"`
}

// devChainAddress is the bech32 address of a deterministic dev secp256k1 key for role.
func devChainAddress(t *testing.T, prefix, role string) string {
	t.Helper()
	seed := sha256.Sum256([]byte("glassbox-dev-chain-key/" + role))
	pub := secp256k1.PrivKeyFromBytes(seed[:]).PubKey().SerializeCompressed()
	addr, err := chain.AddressFromPubKey(prefix, pub)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func mustB[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func buildChainVectors(t *testing.T) chainVectorFile {
	t.Helper()
	const prefix = "cosmwasm" // cw-multi-test's MockApi uses this prefix
	blockTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	logS, rulesS := lib.DevSigner(lib.RoleLog), lib.DevSigner(lib.RoleRules)
	addrs := cvAddresses{
		Operator: devChainAddress(t, prefix, "operator"), Agent: devChainAddress(t, prefix, "agent"),
		Recipient: devChainAddress(t, prefix, "recipient"), Attacker: devChainAddress(t, prefix, "attacker"),
	}
	f := chainVectorFile{
		Note:   "Generated by lib/chain_vectors_test.go. Messages are the exact bytes lib/chain builds; contracts/*/tests load them verbatim.",
		Config: cvConfig{Bech32Prefix: prefix, Denom: "ucc", UnitsPerCent: 10000, BlockTimeUnix: blockTime.Unix()},
		Keys: cvKeys{
			LogPubkeyHex:   hex.EncodeToString(logS.Priv.Public().(ed25519.PublicKey)),
			RulesPubkeyHex: hex.EncodeToString(rulesS.Priv.Public().(ed25519.PublicKey)),
		},
		Addresses: addrs,
	}

	for _, a := range []struct {
		size uint64
		seed string
		ts   string
	}{{13, "glassbox-chain-vector-root-13", "2026-12-01T09:59:00Z"}, {20, "glassbox-chain-vector-root-20", "2026-12-01T09:59:30Z"}} {
		root := sha256.Sum256([]byte(a.seed))
		cp := lib.SignCheckpoint(logS, "glassbox", a.size, root[:], a.ts)
		f.Anchors = append(f.Anchors, cvAnchor{Checkpoint: cp, Msg: string(mustB[[]byte](t)(chain.AnchorMsg(cp)))})
	}

	tokenHash := lib.SHA256Hex([]byte("glassbox-chain-vector-biscuit-token"))
	expires := blockTime.Add(30 * 24 * time.Hour)
	caps := chain.Caps{PerTxCents: 50000, PerPeriodCents: 100000, PeriodSecs: 86400}
	f.Delegation = cvDelegation{ID: "del_1", TokenHash: tokenHash,
		Register: string(mustB[[]byte](t)(chain.RegisterMsg("del_1", addrs.Agent, tokenHash, caps, expires))),
		Revoke:   string(mustB[[]byte](t)(chain.RevokeMsg("del_1")))}

	for _, p := range []struct {
		caseID string
		usd    float64
	}{{"case_42", 180.5}, {"case_43", 249.99},
		// small, awkward and boundary amounts: the Go and Rust parsers must agree on each, to the cent
		{"case_44", 0.01}, {"case_45", 0.05}, {"case_46", 0.1}, {"case_47", 0.29}, {"case_48", 4.35}, {"case_49", 19.99}, {"case_50", 499.99}} {
		salt := sha256.Sum256([]byte("glassbox-chain-vector-salt/" + p.caseID))
		salt16 := salt[:16]
		leaf := sha256.Sum256([]byte("glassbox-chain-vector-leaf/" + p.caseID))
		ap := lib.Approval{ChainID: cvChainID, Treasury: cvTreasury, CaseID: p.caseID, AmountUSD: p.usd,
			RecipientCommitment: chain.RecipientCommitment(salt16, addrs.Recipient, p.caseID),
			DecisionLeaf:        lib.HashString(leaf[:]), Expires: "2026-12-01T12:00:00Z"}
		if err := ap.Sign(rulesS); err != nil {
			t.Fatal(err)
		}
		lex := mustB[string](t)(chain.AmountLexeme(p.usd))
		sb := mustB[[]byte](t)(ap.SigningBytes())
		cents := uint64(lib.Cents(p.usd))
		f.Pays = append(f.Pays, cvPay{CaseID: p.caseID, AmountLexeme: lex, SaltHex: hex.EncodeToString(salt16), Approval: ap,
			SigningBytes: string(sb), Msg: string(mustB[[]byte](t)(chain.PayMsg(ap, addrs.Recipient, salt16, p.caseID, "del_1"))),
			ExpectCents: cents, ExpectUnits: itoa(cents * f.Config.UnitsPerCent), Recipient: addrs.Recipient})
	}
	f.Admin = buildAdminVectors(t, f)
	f.Settings = buildSettingsVectors(t, devChainAddress(t, prefix, "new-pauser"), devChainAddress(t, prefix, "new-reserve"))
	f.MeID = buildMeIDVectors(t, addrs.Recipient, addrs.Attacker)
	return f
}

// The signing domain of the vectors: the chain id cw-multi-test runs under and the address it gives the
// third contract the Rust test instantiates (anchor, delegations, treasury). contracts/treasury/tests/
// go_chain_vectors.rs asserts both, so a change to either shows up there, not as a signature failure.
const (
	cvChainID  = "cosmos-testnet-14002"
	cvTreasury = "contract2"
)

func buildAdminVectors(t *testing.T, f chainVectorFile) cvAdmin {
	t.Helper()
	const prefix = "cosmwasm"
	var a cvAdmin
	a.Config.DelaySecs, a.Config.SweepDelaySecs = 86400, 7*86400
	a.Config.GlobalCapCents, a.Config.GlobalWindowSecs, a.Config.MaxRateBps = 120000, 86400, 500
	a.Addresses.Admin = devChainAddress(t, prefix, "treasury-admin")
	a.Addresses.Pauser = devChainAddress(t, prefix, "pauser")
	a.Addresses.Reserve = devChainAddress(t, prefix, "reserve")
	a.Addresses.NewAdmin = devChainAddress(t, prefix, "new-admin")
	a.Addresses.NewOperator = devChainAddress(t, prefix, "new-operator")

	newRules := lib.NewSignerFromSeed(bytes32("glassbox-chain-vector-new-rules-key"))
	newLog := lib.NewSignerFromSeed(bytes32("glassbox-chain-vector-new-log-key"))
	newRulesPub := newRules.Priv.Public().(ed25519.PublicKey)
	newLogPub := newLog.Priv.Public().(ed25519.PublicKey)
	a.NewRulesPubkeyHex, a.NewLogPubkeyHex = hex.EncodeToString(newRulesPub), hex.EncodeToString(newLogPub)

	m := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	a.Treasury = map[string]string{
		"pause":              m(chain.TreasuryPauseMsg()),
		"unpause":            m(chain.TreasuryUnpauseMsg()),
		"propose_rules_key":  m(chain.ProposeRulesKeyMsg(newRulesPub)),
		"cancel_rules_key":   m(chain.CancelRulesKeyMsg()),
		"apply_rules_key":    m(chain.ApplyRulesKeyMsg()),
		"propose_sweep":      m(chain.ProposeSweepMsg("1000000")),
		"cancel_sweep":       m(chain.CancelSweepMsg()),
		"execute_sweep":      m(chain.ExecuteSweepMsg()),
		"set_global_cap":     m(chain.SetGlobalCapMsg(60000, 86400)),
		"propose_global_cap": m(chain.ProposeGlobalCapMsg(500000, 172800)),
		"apply_global_cap":   m(chain.ApplyGlobalCapMsg()),
		"cancel_global_cap":  m(chain.CancelGlobalCapMsg()),
		"propose_rate":       m(chain.ProposeRateMsg("10500")),
		"apply_rate":         m(chain.ApplyRateMsg()),
		"cancel_rate":        m(chain.CancelRateMsg()),
		"propose_admin":      m(chain.ProposeAdminMsg(a.Addresses.NewAdmin)),
		"accept_admin":       m(chain.AcceptAdminMsg()),
	}
	a.Anchor = map[string]string{
		"update_operators": m(chain.UpdateOperatorsMsg([]string{a.Addresses.NewOperator}, nil)),
		"propose_log_key":  m(chain.ProposeLogKeyMsg(newLogPub)),
		"apply_log_key":    m(chain.ApplyLogKeyMsg()),
		"cancel_log_key":   m(chain.CancelLogKeyMsg()),
	}
	a.Delegations = map[string]string{
		"update_admins": m(chain.UpdateAdminsMsg([]string{a.Addresses.NewAdmin}, nil)),
	}

	// A payment approved by the new rules key, valid long after the rotation delay.
	salt := sha256.Sum256([]byte("glassbox-chain-vector-salt/case_44"))
	leaf := sha256.Sum256([]byte("glassbox-chain-vector-leaf/case_44"))
	recipient := f.Addresses.Recipient
	ap := lib.Approval{ChainID: cvChainID, Treasury: cvTreasury, CaseID: "case_44", AmountUSD: 100, RecipientCommitment: chain.RecipientCommitment(salt[:16], recipient, "case_44"),
		DecisionLeaf: lib.HashString(leaf[:]), Expires: "2026-12-05T00:00:00Z"}
	if err := ap.Sign(newRules); err != nil {
		t.Fatal(err)
	}
	sb := mustB[[]byte](t)(ap.SigningBytes())
	a.RotatedPay = cvPay{CaseID: "case_44", AmountLexeme: mustB[string](t)(chain.AmountLexeme(100)), SaltHex: hex.EncodeToString(salt[:16]), Approval: ap,
		SigningBytes: string(sb), Msg: m(chain.PayMsg(ap, recipient, salt[:16], "case_44", "del_1")),
		ExpectCents: 10000, ExpectUnits: itoa(10000 * f.Config.UnitsPerCent), Recipient: recipient}

	root := sha256.Sum256([]byte("glassbox-chain-vector-root-30"))
	cp := lib.SignCheckpoint(newLog, "glassbox", 30, root[:], "2026-12-02T09:59:00Z")
	a.RotatedAnchor = cvAnchor{Checkpoint: cp, Msg: m(chain.AnchorMsg(cp))}
	return a
}

func bytes32(seed string) []byte {
	h := sha256.Sum256([]byte(seed))
	return h[:]
}

func itoa(v uint64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestChainVectors(t *testing.T) {
	fresh := buildChainVectors(t)
	freshJSON, err := json.MarshalIndent(fresh, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	freshJSON = append(freshJSON, '\n')

	if os.Getenv("GLASSBOX_WRITE_VECTORS") == "1" {
		if err := os.WriteFile(chainVectorsPath, freshJSON, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s (%d bytes)", chainVectorsPath, len(freshJSON))
		return
	}
	stored, err := os.ReadFile(chainVectorsPath)
	if err != nil {
		t.Fatalf("%v (run with GLASSBOX_WRITE_VECTORS=1 to generate)", err)
	}
	if !bytes.Equal(stored, freshJSON) {
		t.Fatalf("%s drifted: regenerate with GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestChainVectors if the change is intended", chainVectorsPath)
	}
}

// The vectors must be internally consistent, so a contract instantiated with their keys has to
// accept them: this re-derives every relationship the contracts check.
func TestChainVectorsAreConsistent(t *testing.T) {
	f := buildChainVectors(t)
	logDID := lib.DevSigner(lib.RoleLog).DID
	rulesDID := lib.DevSigner(lib.RoleRules).DID
	now := time.Unix(f.Config.BlockTimeUnix, 0).UTC()

	var last uint64
	for _, a := range f.Anchors {
		if err := a.Checkpoint.Verify(); err != nil || a.Checkpoint.Signer != logDID {
			t.Fatalf("checkpoint: %v", err)
		}
		if a.Checkpoint.Size <= last {
			t.Fatal("anchor sizes must increase")
		}
		last = a.Checkpoint.Size
	}
	for _, p := range f.Pays {
		if err := p.Approval.Verify(rulesDID, p.CaseID, now); err != nil {
			t.Fatal(err)
		}
		salt, _ := hex.DecodeString(p.SaltHex)
		if chain.RecipientCommitment(salt, p.Recipient, p.CaseID) != p.Approval.RecipientCommitment {
			t.Fatal("commitment")
		}
		if !strings.Contains(p.SigningBytes, `"amount_usd":`+p.AmountLexeme+`,`) || !strings.Contains(p.Msg, `"amount_usd":"`+p.AmountLexeme+`"`) {
			t.Fatal("amount lexeme differs between the signed bytes and the message")
		}
	}
	if f.Delegation.ID == "" || f.Addresses.Agent == f.Addresses.Recipient {
		t.Fatal("bad fixture")
	}
}

// The admin vectors must be internally consistent as well: the rotated approval and checkpoint
// verify under the NEW keys and not the old, and every message is one JSON object with the
// variant name the contract expects.
func TestChainAdminVectorsAreConsistent(t *testing.T) {
	f := buildChainVectors(t)
	a := f.Admin
	newRules := lib.NewSignerFromSeed(bytes32("glassbox-chain-vector-new-rules-key"))
	newLog := lib.NewSignerFromSeed(bytes32("glassbox-chain-vector-new-log-key"))
	now := time.Unix(f.Config.BlockTimeUnix, 0).UTC().Add(48 * time.Hour)
	if err := a.RotatedPay.Approval.Verify(newRules.DID, "case_44", now); err != nil {
		t.Fatal(err)
	}
	if err := a.RotatedPay.Approval.Verify(lib.DevSigner(lib.RoleRules).DID, "case_44", now); err == nil {
		t.Fatal("the rotated approval verifies under the old rules key")
	}
	if err := a.RotatedAnchor.Checkpoint.Verify(); err != nil || a.RotatedAnchor.Checkpoint.Signer != newLog.DID {
		t.Fatalf("rotated checkpoint: %v", err)
	}
	if a.RotatedAnchor.Checkpoint.Signer == lib.DevSigner(lib.RoleLog).DID {
		t.Fatal("rotated checkpoint is signed by the old log key")
	}
	want := map[string][]string{}
	for _, name := range []string{"pause", "unpause", "propose_rules_key", "cancel_rules_key", "apply_rules_key", "propose_sweep", "cancel_sweep",
		"execute_sweep", "set_global_cap", "propose_global_cap", "apply_global_cap", "cancel_global_cap", "propose_rate", "apply_rate", "cancel_rate",
		"propose_admin", "accept_admin"} {
		want["treasury"] = append(want["treasury"], name)
	}
	want["anchor"] = []string{"update_operators", "propose_log_key", "apply_log_key", "cancel_log_key"}
	want["delegations"] = []string{"update_admins"}
	got := map[string]map[string]string{"treasury": a.Treasury, "anchor": a.Anchor, "delegations": a.Delegations}
	for contract, names := range want {
		for _, n := range names {
			var m map[string]json.RawMessage
			if err := json.Unmarshal([]byte(got[contract][n]), &m); err != nil || len(m) != 1 {
				t.Fatalf("%s/%s: %q is not a single-variant object", contract, n, got[contract][n])
			}
			if _, ok := m[n]; !ok {
				t.Fatalf("%s/%s: variant name differs: %q", contract, n, got[contract][n])
			}
		}
	}
}
