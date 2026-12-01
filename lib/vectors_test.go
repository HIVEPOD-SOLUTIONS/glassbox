package lib

// Cross-language test vectors. The Rust crates (crates/verifier, crates/delegation) load
// testdata/vectors.json and must agree with this Go code on every case.
//
//	GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestVectors   # (re)generate testdata/vectors.json
//	go test ./ -run TestVectors                            # assert Go still reproduces the file
//
// Everything is deterministic (DevSigner keys, fixed timestamps) except Biscuit tokens, whose
// ephemeral block keys come from crypto/rand. Those tokens are stored as bytes; Go only asserts that
// it still verifies the stored bytes and reaches the stored verdicts.

import (
	"bytes"
	"crypto/ed25519"
	cryptorand "crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/biscuit-auth/biscuit-go/v2"
	"github.com/biscuit-auth/biscuit-go/v2/parser"

	"glassbox/lib/delegation"
)

const vectorsPath = "testdata/vectors.json"

type jcsVector struct {
	Name   string `json:"name"`
	Input  string `json:"input"`
	Output string `json:"output"`
}

type recordVector struct {
	Name     string `json:"name"`
	Record   Record `json:"record"`
	LeafHash string `json:"leaf_hash"`
	SigValid bool   `json:"sig_valid"`
}

type inclusionVector struct {
	Size     uint64   `json:"size"`
	Index    uint64   `json:"index"`
	LeafHash string   `json:"leaf_hash"`
	Proof    []string `json:"proof"`
	Root     string   `json:"root"`
}

type consistencyVector struct {
	First  uint64   `json:"first"`
	Second uint64   `json:"second"`
	Root1  string   `json:"root1"`
	Root2  string   `json:"root2"`
	Proof  []string `json:"proof"`
}

type treeVector struct {
	Leaves      []string            `json:"leaves"` // leaf hashes of the first 13 records
	Roots       map[string]string   `json:"roots"`  // size -> root, for every size 1..13
	Inclusion   []inclusionVector   `json:"inclusion"`
	Consistency []consistencyVector `json:"consistency"`
}

type checkpointVector struct {
	Name       string     `json:"name"`
	Checkpoint Checkpoint `json:"checkpoint"`
	Valid      bool       `json:"valid"`
}

type approvalCase struct {
	Name   string `json:"name"`
	CaseID string `json:"case_id"`
	Now    string `json:"now"`
	Rules  string `json:"rules_did"`
	OK     bool   `json:"ok"`
}

type approvalVector struct {
	Name     string         `json:"name"`
	Approval Approval       `json:"approval"`
	Cases    []approvalCase `json:"cases"`
}

type vecReq struct {
	Tool              string `json:"tool"`
	Now               string `json:"now"`
	AmountCents       *int64 `json:"amount_cents"`
	PeriodTotalCents  *int64 `json:"period_total_cents"`
	ApprovalValid     bool   `json:"approval_valid"`
	RecipientVerified bool   `json:"recipient_verified"`
}

type vecVerdict struct {
	Allowed     bool   `json:"allowed"`
	Agent       string `json:"agent"`
	FailedCheck string `json:"failed_check"`
}

type tokenCase struct {
	Name    string     `json:"name"`
	RootPub string     `json:"root_pub"` // hex; the key the authorizer trusts
	Request vecReq     `json:"request"`
	Expect  vecVerdict `json:"expect"`
}

type tokenVector struct {
	Name      string      `json:"name"`
	TokenB64  string      `json:"token_b64"`
	TokenHash string      `json:"token_hash"`
	Cases     []tokenCase `json:"cases"`
}

type biscuitVectors struct {
	RootPub  string        `json:"root_pub"` // hex ed25519 public key of the charity root
	RootSeed string        `json:"root_seed"`
	Tokens   []tokenVector `json:"tokens"`
}

type vectorFile struct {
	Note       string             `json:"note"`
	Keys       map[string]string  `json:"keys"` // role -> did:key
	JCS        []jcsVector        `json:"jcs"`
	Records    []recordVector     `json:"records"`
	Tree       treeVector         `json:"tree"`
	Checkpoint []checkpointVector `json:"checkpoints"`
	Approvals  []approvalVector   `json:"approvals"`
	Biscuit    biscuitVectors     `json:"biscuit"`
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func buildJCS(t *testing.T) []jcsVector {
	inputs := []struct{ name, in string }{
		{"empty object", `{}`},
		{"key ordering", `{"b":1,"a":[true,null,"x<y"],"n":4.5,"big":1e21,"small":0.000001,"e":1e-7}`},
		{"1e21", `1e21`},
		{"1e20", `1e20`},
		{"1e-7", `1e-7`},
		{"0.000001", `0.000001`},
		{"1e-6 exponent form", `1e-6`},
		{"negative zero", `-0`},
		{"negative zero float", `-0.0`},
		{"4.5", `4.5`},
		{"integer", `100`},
		{"trailing zeros", `1.50`},
		{"exponent plus", `1E+2`},
		{"large int", `123456789012345678901234567890`},
		{"2^53+1", `9007199254740993`},
		{"max double", `1.7976931348623157e308`},
		{"min subnormal", `5e-324`},
		{"point one plus", `0.30000000000000004`},
		{"negative", `-1.5e-9`},
		{"nested numbers", `[1e21,1e-7,0.1,-0,1.0,2.5e3]`},
		{"unicode text", `{"s":"café ☕ 日本語"}`},
		{"escapes", `{"s":"quote\" backslash\\ slash\/ nl\n tab\t cr\r bs\b ff\f"}`},
		{"control chars", `{"s":"\u0000\u0001\u001f\u007f\u0080"}`},
		{"escaped unicode", `{"s":"é  😀"}`},
		{"html chars", `{"s":"<script>&amp;</script>"}`},
		{"non-BMP key order", "{\"～\":1,\"\U0001F600\":2,\"a\":3,\"\U00010000\":4,\"\":5}"},
		{"key ordering by code unit", `{"b":1,"B":2,"a":3,"A":4,"_":5,"1":6,"10":7,"2":8}`},
		{"empty key", `{"":1,"a":2}`},
		{"nested", `{"z":{"y":[{"b":2,"a":1}],"x":null},"a":false}`},
		{"literals", `[true,false,null]`},
		{"whitespace", " { \"a\" : [ 1 , 2 ] } "},
	}
	var out []jcsVector
	for _, in := range inputs {
		got, err := JCSRaw([]byte(in.in))
		if err != nil {
			t.Fatalf("%s: %v", in.name, err)
		}
		out = append(out, jcsVector{Name: in.name, Input: in.in, Output: string(got)})
	}
	return out
}

func vecRecord(t *testing.T, s *Signer, i int, typ, subject string, body map[string]any, prev string) Record {
	r := Record{V: 1, Type: typ, TS: fmt.Sprintf("2026-12-01T00:%02d:00Z", i), Charity: DevSigner(RoleCharity).DID, Subject: subject, Body: body, Prev: prev}
	if err := r.Sign(s); err != nil {
		t.Fatal(err)
	}
	return r
}

func buildRecords(t *testing.T) ([]recordVector, []string) {
	api, rules := DevSigner(RoleAPI), DevSigner(RoleRules)
	var recs []recordVector
	var leaves []string
	prev := ""
	for i := 0; i < 13; i++ {
		var r Record
		switch {
		case i == 3:
			r = vecRecord(t, api, i, "donation.received", "don_café_☕", map[string]any{"amount": 12.5, "note": "café   <tag> & \"q\" \\ \n", "neg": -0.0, "big": 1e21, "small": 1e-7, "list": []any{1, 2.5, nil, true}}, prev)
		case i%2 == 0:
			r = vecRecord(t, api, i, "donation.received", fmt.Sprintf("don_%d", i), map[string]any{"amount": 500 + i, "currency": "USD", "nested": map[string]any{"z": 1, "a": []any{"x", i}}}, prev)
		default:
			r = vecRecord(t, rules, i, "case.decision", fmt.Sprintf("case_%d", i), map[string]any{"outcome": "approve", "amount_usd": 180.25, "rule": "emergency-rent-v3"}, prev)
		}
		h, err := r.LeafHash()
		if err != nil {
			t.Fatal(err)
		}
		hs := HashString(h)
		leaves = append(leaves, hs)
		prev = hs
		recs = append(recs, recordVector{Name: fmt.Sprintf("record %d", i), Record: r, LeafHash: hs, SigValid: r.VerifySignature() == nil})
	}
	// A tampered body, a swapped signer, a bad signature encoding and a missing-prev variant.
	base := recs[0].Record
	tam := base
	tam.Body = map[string]any{"amount": 9999, "currency": "USD", "nested": map[string]any{"z": 1, "a": []any{"x", 0}}}
	swap := base
	swap.Signer = DevSigner(RoleRules).DID
	badEnc := base
	badEnc.Sig = "ed25519:!!!notbase64"
	noPrefix := base
	noPrefix.Sig = base.Sig[len("ed25519:"):]
	for name, r := range map[string]Record{"tampered body": tam, "swapped signer": swap, "bad signature encoding": badEnc, "signature without prefix": noPrefix} {
		h, err := r.LeafHash()
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, recordVector{Name: name, Record: r, LeafHash: HashString(h), SigValid: r.VerifySignature() == nil})
	}
	// stable order for the map above
	sortRecords(recs[13:])
	return recs, leaves
}

func sortRecords(r []recordVector) {
	for i := 1; i < len(r); i++ {
		for j := i; j > 0 && r[j].Name < r[j-1].Name; j-- {
			r[j], r[j-1] = r[j-1], r[j]
		}
	}
}

func strs(p [][]byte) []string {
	out := make([]string, len(p))
	for i, h := range p {
		out[i] = HashString(h)
	}
	return out
}

func buildTree(t *testing.T, leaves []string) treeVector {
	tr := NewTree()
	for _, l := range leaves {
		b, err := ParseHash(l)
		if err != nil {
			t.Fatal(err)
		}
		tr.Append(b)
	}
	tv := treeVector{Leaves: leaves, Roots: map[string]string{}}
	for n := uint64(1); n <= tr.Size(); n++ {
		tv.Roots[fmt.Sprint(n)] = HashString(tr.Root(n))
	}
	for _, n := range []uint64{13, 8} {
		for m := uint64(0); m < n; m++ {
			p := must(tr.InclusionProof(m, n))
			tv.Inclusion = append(tv.Inclusion, inclusionVector{Size: n, Index: m, LeafHash: HashString(tr.Leaf(m)), Proof: strs(p), Root: HashString(tr.Root(n))})
		}
	}
	for _, mn := range [][2]uint64{{1, 2}, {1, 13}, {2, 5}, {3, 7}, {4, 8}, {5, 13}, {6, 13}, {7, 8}, {8, 13}, {12, 13}, {13, 13}} {
		p := must(tr.ConsistencyProof(mn[0], mn[1]))
		tv.Consistency = append(tv.Consistency, consistencyVector{First: mn[0], Second: mn[1], Root1: HashString(tr.Root(mn[0])), Root2: HashString(tr.Root(mn[1])), Proof: strs(p)})
	}
	return tv
}

func buildCheckpoints(t *testing.T, tv treeVector) []checkpointVector {
	s := DevSigner(RoleLog)
	r13, _ := ParseHash(tv.Roots["13"])
	cp := SignCheckpoint(s, "glassbox", 13, r13, "2026-12-01T01:00:00Z")
	size := cp
	size.Size = 14
	rootT := cp
	rootT.Root = tv.Roots["8"]
	noteT := cp
	noteT.Note = checkpointNote("glassbox", 13, cp.Root, "2026-12-01T01:00:01Z")
	signer := cp
	signer.Signer = DevSigner(RoleAPI).DID
	empty := SignCheckpoint(s, "glassbox", 0, EmptyRoot(), "2026-12-01T00:00:00Z")
	return []checkpointVector{
		{"valid", cp, cp.Verify() == nil},
		{"empty log", empty, empty.Verify() == nil},
		{"size changed", size, size.Verify() == nil},
		{"root changed", rootT, rootT.Verify() == nil},
		{"note changed", noteT, noteT.Verify() == nil},
		{"wrong signer", signer, signer.Verify() == nil},
	}
}

func buildApprovals(t *testing.T) []approvalVector {
	rules := DevSigner(RoleRules)
	ap := Approval{ChainID: "vector-chain-1", Treasury: "vector-treasury", CaseID: "case_42", AmountUSD: 180, RecipientCommitment: "sha256:" + string(bytes.Repeat([]byte("ab"), 32)), DecisionLeaf: "sha256:" + string(bytes.Repeat([]byte("01"), 32)), Expires: "2026-12-01T12:00:00Z"}
	if err := ap.Sign(rules); err != nil {
		t.Fatal(err)
	}
	frac := Approval{ChainID: "vector-chain-1", Treasury: "vector-treasury", CaseID: "case_43", AmountUSD: 249.99, RecipientCommitment: ap.RecipientCommitment, DecisionLeaf: ap.DecisionLeaf, Expires: "2026-12-01T12:00:00.5+02:00"}
	if err := frac.Sign(rules); err != nil {
		t.Fatal(err)
	}
	tam := ap
	tam.AmountUSD = 250
	chk := func(a Approval, rd, caseID, now string) bool {
		nt, err := time.Parse(time.RFC3339, now)
		if err != nil {
			t.Fatal(err)
		}
		return a.Verify(rd, caseID, nt) == nil
	}
	mk := func(a Approval, name, rd, caseID, now string) approvalCase {
		return approvalCase{Name: name, CaseID: caseID, Now: now, Rules: rd, OK: chk(a, rd, caseID, now)}
	}
	r := rules.DID
	return []approvalVector{
		{Name: "approval", Approval: ap, Cases: []approvalCase{
			mk(ap, "valid", r, "case_42", "2026-12-01T11:00:00Z"),
			mk(ap, "valid, no case filter", r, "", "2026-12-01T11:00:00Z"),
			mk(ap, "valid at the expiry instant", r, "case_42", "2026-12-01T12:00:00Z"),
			mk(ap, "expired by one second", r, "case_42", "2026-12-01T12:00:01Z"),
			mk(ap, "different case", r, "case_43", "2026-12-01T11:00:00Z"),
			mk(ap, "wrong rules key", DevSigner(RoleAPI).DID, "case_42", "2026-12-01T11:00:00Z"),
			mk(ap, "not a did:key", "did:web:example.com", "case_42", "2026-12-01T11:00:00Z"),
		}},
		{Name: "fractional seconds and offset", Approval: frac, Cases: []approvalCase{
			mk(frac, "valid", r, "case_43", "2026-12-01T09:00:00Z"),
			mk(frac, "expired (offset respected)", r, "case_43", "2026-12-01T10:00:01Z"),
		}},
		{Name: "tampered amount", Approval: tam, Cases: []approvalCase{
			mk(tam, "signature fails", r, "case_42", "2026-12-01T11:00:00Z"),
		}},
	}
}

func hexPub(k ed25519.PrivateKey) string { return hex.EncodeToString(k.Public().(ed25519.PublicKey)) }

func goVerdict(pub ed25519.PublicKey, tok []byte, rq vecReq) vecVerdict {
	now, err := time.Parse(time.RFC3339, rq.Now)
	if err != nil {
		panic(err)
	}
	req := delegation.Request{Tool: rq.Tool, Now: now, AmountCents: rq.AmountCents, PeriodTotalCents: rq.PeriodTotalCents, ApprovalValid: rq.ApprovalValid, RecipientVerified: rq.RecipientVerified}
	// biscuit-go v2.2.0 hard-codes a 2ms limit on running the Datalog world. On a loaded machine that
	// limit fires spuriously (fail-closed: a deny with "world runtime limit: timeout", or an allow whose
	// agent lookup timed out). Retry those; a genuine verdict is stable.
	var v delegation.Verdict
	for attempt := 0; attempt < 200; attempt++ {
		v = delegation.Authorize(pub, tok, req)
		timedOut := v.Err != nil && strings.Contains(v.Err.Error(), "runtime limit")
		if !timedOut && !(v.Err == nil && v.Agent == "") {
			break
		}
	}
	return vecVerdict{Allowed: v.Err == nil, Agent: v.Agent, FailedCheck: v.FailedCheck}
}

func i64p(v int64) *int64 { return &v }

func buildBiscuit(t *testing.T) biscuitVectors {
	root := DevSigner(RoleCharity)
	rootPub := root.Priv.Public().(ed25519.PublicKey)
	other := DevSigner("other-root")
	expiry := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
	const agent = "did:key:z6MkPayoutAgentVector"
	const now = "2026-12-01T12:00:00Z"
	pay := delegation.Caps{Tools: []string{"treasury.pay"}, PerTxCents: 25000, PerPeriodCents: 500000, PeriodSecs: 604800}
	moneyTok := must(delegation.Issue(root.Priv, agent, pay, expiry))
	multiTok := must(delegation.Issue(root.Priv, agent, delegation.Caps{Tools: []string{"treasury.pay", "sms.send"}, PerTxCents: 1000, PerPeriodCents: 3000, PeriodSecs: 86400}, expiry))
	plainTok := must(delegation.Issue(root.Priv, "did:key:z6MkIntakeVector", delegation.Caps{Tools: []string{"sms.send", "application.read"}}, expiry))

	// Attenuation done with biscuit-go directly: add a block capping the amount at $100.
	parsed := must(biscuit.Unmarshal(moneyTok))
	bb := parsed.CreateBlock()
	if err := bb.AddCheck(parser.New().Must().Check(`check if amount_cents($a), $a <= {c}`, map[string]biscuit.Term{"c": biscuit.Integer(10000)})); err != nil {
		t.Fatal(err)
	}
	att := must(parsed.Append(randReader{}, bb.Build()))
	attTok := must(att.Serialize())

	allOK := func(tool string, amt, per int64) vecReq {
		return vecReq{Tool: tool, Now: now, AmountCents: i64p(amt), PeriodTotalCents: i64p(per), ApprovalValid: true, RecipientVerified: true}
	}
	rootHex := hexPub(root.Priv)
	mkCases := func(tok []byte, specs []struct {
		name string
		root string
		rq   vecReq
	}) []tokenCase {
		var cs []tokenCase
		for _, s := range specs {
			pub := rootPub
			if s.root != rootHex {
				b, _ := hex.DecodeString(s.root)
				pub = b
			}
			cs = append(cs, tokenCase{Name: s.name, RootPub: s.root, Request: s.rq, Expect: goVerdict(pub, tok, s.rq)})
		}
		return cs
	}
	type spec = struct {
		name string
		root string
		rq   vecReq
	}
	mod := func(f func(r *vecReq)) vecReq { r := allOK("treasury.pay", 18000, 18000); f(&r); return r }
	moneySpecs := []spec{
		{"allow", rootHex, allOK("treasury.pay", 18000, 18000)},
		{"allow at both caps", rootHex, allOK("treasury.pay", 25000, 500000)},
		{"allow at the expiry instant", rootHex, mod(func(r *vecReq) { r.Now = "2999-01-01T00:00:00Z" })},
		{"amount over cap", rootHex, allOK("treasury.pay", 25001, 25001)},
		{"period total over cap", rootHex, allOK("treasury.pay", 18000, 500001)},
		{"no approval", rootHex, mod(func(r *vecReq) { r.ApprovalValid = false })},
		{"recipient not verified", rootHex, mod(func(r *vecReq) { r.RecipientVerified = false })},
		{"expired", rootHex, mod(func(r *vecReq) { r.Now = "2999-01-01T00:00:01Z" })},
		{"tool without a right", rootHex, allOK("sms.send", 100, 100)},
		{"malformed tool name", rootHex, allOK("pay", 100, 100)},
		{"missing amount fact", rootHex, mod(func(r *vecReq) { r.AmountCents = nil })},
		{"missing period fact", rootHex, mod(func(r *vecReq) { r.PeriodTotalCents = nil })},
		{"amount and approval both fail", rootHex, mod(func(r *vecReq) { r.AmountCents = i64p(30000); r.ApprovalValid = false })},
		{"approval and recipient both fail", rootHex, mod(func(r *vecReq) { r.ApprovalValid = false; r.RecipientVerified = false })},
		{"wrong tool and failing check", rootHex, mod(func(r *vecReq) { r.Tool = "sms.send"; r.AmountCents = i64p(30000) })},
		{"foreign root key", hexPub(other.Priv), allOK("treasury.pay", 100, 100)},
	}
	multiSpecs := []spec{
		{"pay within caps", rootHex, allOK("treasury.pay", 1000, 3000)},
		{"pay over per-tx cap", rootHex, allOK("treasury.pay", 1001, 1001)},
		{"second tool right", rootHex, allOK("sms.send", 500, 500)},
		{"unlisted tool", rootHex, allOK("application.read", 1, 1)},
	}
	plainSpecs := []spec{
		{"sms.send without money facts", rootHex, vecReq{Tool: "sms.send", Now: now}},
		{"application.read", rootHex, vecReq{Tool: "application.read", Now: now}},
		{"cannot pay", rootHex, allOK("treasury.pay", 1, 1)},
		{"expired", rootHex, vecReq{Tool: "sms.send", Now: "3000-01-01T00:00:00Z"}},
	}
	attSpecs := []spec{
		{"allow under the attenuated cap", rootHex, allOK("treasury.pay", 9000, 9000)},
		{"allow at the attenuated cap", rootHex, allOK("treasury.pay", 10000, 10000)},
		{"over the attenuated cap but under the authority cap", rootHex, allOK("treasury.pay", 12000, 12000)},
		{"over the authority cap", rootHex, allOK("treasury.pay", 26000, 26000)},
		{"attenuated token with a foreign root", hexPub(other.Priv), allOK("treasury.pay", 100, 100)},
	}
	garbage := []byte("garbage")
	truncated := moneyTok[:len(moneyTok)/2]
	flipped := append([]byte(nil), moneyTok...)
	flipped[len(flipped)-5] ^= 0xff
	bad := []struct {
		name string
		tok  []byte
	}{{"garbage bytes", garbage}, {"truncated token", truncated}, {"flipped signature byte", flipped}}

	tv := func(name string, tok []byte, specs []spec) tokenVector {
		return tokenVector{Name: name, TokenB64: base64.StdEncoding.EncodeToString(tok), TokenHash: SHA256Hex(tok), Cases: mkCases(tok, specs)}
	}
	out := biscuitVectors{RootPub: rootHex, RootSeed: hex.EncodeToString(root.Priv.Seed())}
	out.Tokens = append(out.Tokens,
		tv("money token", moneyTok, moneySpecs),
		tv("money token with two tools", multiTok, multiSpecs),
		tv("non-money token", plainTok, plainSpecs),
		tv("money token attenuated with an amount block", attTok, attSpecs),
	)
	for _, b := range bad {
		out.Tokens = append(out.Tokens, tv(b.name, b.tok, []spec{{"authorize", rootHex, allOK("treasury.pay", 100, 100)}}))
	}
	return out
}

// randReader adapts crypto/rand for biscuit-go's Append.
type randReader struct{}

func (randReader) Read(p []byte) (int, error) { return cryptoRead(p) }

func buildVectors(t *testing.T, withBiscuit bool) vectorFile {
	recs, leaves := buildRecords(t)
	tree := buildTree(t, leaves)
	f := vectorFile{
		Note: "Generated by lib/vectors_test.go (GLASSBOX_WRITE_VECTORS=1). Do not edit by hand.",
		Keys: map[string]string{},
		JCS:  buildJCS(t), Records: recs, Tree: tree,
		Checkpoint: buildCheckpoints(t, tree), Approvals: buildApprovals(t),
	}
	for _, r := range []string{RoleLog, RoleAPI, RoleRules, RoleGateway, RoleCharity} {
		f.Keys[r] = DevSigner(r).DID
	}
	if withBiscuit {
		f.Biscuit = buildBiscuit(t)
	}
	return f
}

func compactJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestVectors(t *testing.T) {
	if os.Getenv("GLASSBOX_WRITE_VECTORS") == "1" {
		f := buildVectors(t, true)
		b, err := json.MarshalIndent(f, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(vectorsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vectorsPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s (%d bytes)", vectorsPath, len(b))
		return
	}

	raw, err := os.ReadFile(vectorsPath)
	if err != nil {
		t.Fatalf("%v (run with GLASSBOX_WRITE_VECTORS=1 to generate)", err)
	}
	var stored vectorFile
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	fresh := buildVectors(t, false)

	// Deterministic sections must be reproduced byte for byte.
	for _, s := range []struct {
		name      string
		got, want any
	}{
		{"keys", fresh.Keys, stored.Keys}, {"jcs", fresh.JCS, stored.JCS}, {"records", fresh.Records, stored.Records},
		{"tree", fresh.Tree, stored.Tree}, {"checkpoints", fresh.Checkpoint, stored.Checkpoint}, {"approvals", fresh.Approvals, stored.Approvals},
	} {
		if g, w := compactJSON(t, s.got), compactJSON(t, s.want); !bytes.Equal(g, w) {
			t.Errorf("%s drifted from %s: regenerate with GLASSBOX_WRITE_VECTORS=1 if the change is intended", s.name, vectorsPath)
		}
	}

	// Biscuit tokens are not deterministic: assert Go still reaches the stored verdicts on the stored bytes.
	root := DevSigner(RoleCharity)
	if stored.Biscuit.RootPub != hexPub(root.Priv) {
		t.Errorf("biscuit root key drifted")
	}
	if len(stored.Biscuit.Tokens) == 0 {
		t.Fatal("no biscuit tokens stored")
	}
	for _, tk := range stored.Biscuit.Tokens {
		tok, err := base64.StdEncoding.DecodeString(tk.TokenB64)
		if err != nil {
			t.Fatal(err)
		}
		if SHA256Hex(tok) != tk.TokenHash {
			t.Errorf("%s: token hash drifted", tk.Name)
		}
		for _, c := range tk.Cases {
			pub, err := hex.DecodeString(c.RootPub)
			if err != nil {
				t.Fatal(err)
			}
			if got := goVerdict(pub, tok, c.Request); !reflect.DeepEqual(got, c.Expect) {
				t.Errorf("%s / %s: got %+v want %+v", tk.Name, c.Name, got, c.Expect)
			}
		}
	}
}

func cryptoRead(p []byte) (int, error) { return cryptorand.Read(p) }

// TestRustIssuedTokens checks the reverse interop direction: tokens issued and attenuated by the
// Rust crate (testdata/rust_tokens.json, written by crates/delegation/tests/vectors.rs) must verify in
// Go and reach the verdicts Rust recorded.
func TestRustIssuedTokens(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust_tokens.json")
	if os.IsNotExist(err) {
		t.Skip("no testdata/rust_tokens.json (GLASSBOX_WRITE_RUST_TOKENS=1 cargo test -p glassbox-delegation)")
	}
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		RootPub string        `json:"root_pub"`
		Tokens  []tokenVector `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	pub, err := hex.DecodeString(f.RootPub)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Tokens) == 0 {
		t.Fatal("no tokens")
	}
	for _, tk := range f.Tokens {
		tok, err := base64.StdEncoding.DecodeString(tk.TokenB64)
		if err != nil {
			t.Fatal(err)
		}
		if SHA256Hex(tok) != tk.TokenHash {
			t.Errorf("%s: token hash differs from Rust's", tk.Name)
		}
		if err := delegation.VerifySignature(pub, tok); err != nil {
			t.Errorf("%s: Go cannot verify the Rust-issued token: %v", tk.Name, err)
		}
		for _, c := range tk.Cases {
			if got := goVerdict(pub, tok, c.Request); !reflect.DeepEqual(got, c.Expect) {
				t.Errorf("%s / %s: Go %+v, Rust %+v", tk.Name, c.Name, got, c.Expect)
			}
		}
	}
}
