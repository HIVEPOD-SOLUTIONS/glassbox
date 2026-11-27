package syncer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
	"glassbox/services/chainsync/syncer"
)

func (r *rig) adminTx(contract, msg string) *chain.TxResult {
	r.t.Helper()
	res, err := r.admin.ExecuteTx(context.Background(), contract, []byte(msg), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func TestAdminEventsAreMirroredExactlyOnce(t *testing.T) {
	r := newRig(t, rigOpts{})
	pause := r.adminTx(r.treasury, `{"pause":{}}`)
	r.adminTx(r.delAddr, `{"update_admins":{"add":["x"],"remove":[]}}`)
	r.adminTx(r.treasury, `{"deposit":{"donation_ref":"d"}}`) // emits no admin event
	st := r.mustRun()
	recs := r.log.ofType("treasury.admin")
	if len(recs) != 2 || st.Counts.Mirrored != 2 {
		t.Fatalf("%d records, %+v", len(recs), st.Counts)
	}
	var found bool
	for _, e := range recs {
		rec := e.Record
		if err := rec.VerifySignature(); err != nil || rec.Signer != r.recSign.DID || rec.Charity != r.charity.DID {
			t.Fatalf("signature/signer: %v %s", err, rec.Signer)
		}
		if size, _ := rec.SigningSize(); size > 4096 {
			t.Fatalf("record is %d bytes", size)
		}
		if rec.Body["contract"] != "treasury" {
			continue
		}
		found = true
		if rec.Subject != syncer.SubjectFor(pause.Hash, 2) || rec.Body["contract_address"] != r.treasury || rec.Body["action"] != "pause" ||
			rec.Body["tx_hash"] != strings.ToUpper(pause.Hash) || rec.Body["height"] != 12.0 || rec.Body["event_index"] != 2.0 || rec.TS != "2026-12-01T01:02:03Z" {
			t.Fatalf("record: %+v", rec)
		}
		if _, trunc := rec.Body["truncated"]; trunc {
			t.Fatal("a small event was marked truncated")
		}
		attrs := rec.Body["attributes"].([]any)
		var keys []string
		for _, a := range attrs {
			keys = append(keys, a.(map[string]any)["key"].(string))
		}
		if strings.Join(keys, ",") != "contract,action,by" { // in order, without the contract address
			t.Fatalf("attributes: %v", keys)
		}
	}
	if !found {
		t.Fatal("no treasury record")
	}

	// run again, restart, a second instance with its own data directory, and a lost cursor: no duplicates
	r.mustRun()
	r.build()
	r.mustRun()
	other := newRig(t, rigOpts{})
	other.log, other.node = r.log, r.node
	other.cfg.DataDir = t.TempDir()
	other.cfg.Contracts = r.cfg.Contracts
	other.admin, other.funderC = r.admin, r.funderC
	other.cfg.Funding = r.cfg.Funding
	other.dir = other.cfg.DataDir
	other.build()
	if st := other.mustRun(); st.Counts.Mirrored != 0 {
		t.Fatalf("a second instance duplicated: %+v", st.Counts)
	}
	_ = os.Remove(filepath.Join(r.dir, "events-cursor.json"))
	r.build()
	if st := r.mustRun(); st.Counts.Mirrored != 0 {
		t.Fatalf("a lost cursor duplicated: %+v", st.Counts)
	}
	if n := len(r.log.ofType("treasury.admin")); n != 2 {
		t.Fatalf("%d records after all that", n)
	}
	// a new event is picked up
	r.adminTx(r.anchor, `{"pause":{}}`)
	if st := r.mustRun(); st.Counts.Mirrored != 1 {
		t.Fatalf("%+v", st.Counts)
	}
}

func TestAnotherSignerCannotSuppressAMirrorBySquattingOnTheSubject(t *testing.T) {
	r := newRig(t, rigOpts{})
	res := r.adminTx(r.treasury, `{"pause":{}}`)
	subject := syncer.SubjectFor(res.Hash, 2)
	r.log.add(t, lib.NewRecord("treasury.admin", r.charity.DID, subject, map[string]any{"contract": "treasury", "action": "unpause", "tx_hash": res.Hash, "event_index": 2}), r.other)
	st := r.mustRun()
	if st.Counts.Mirrored != 1 {
		t.Fatalf("%+v", st.Counts)
	}
	var ours int
	for _, e := range r.log.ofType("treasury.admin") {
		if e.Record.Signer == r.recSign.DID {
			ours++
		}
	}
	if ours != 1 {
		t.Fatalf("our record count: %d", ours)
	}
}

func TestMirroringContinuesWhilePausedAndWaitsForTheLog(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.adminTx(r.treasury, `{"pause":{}}`)
	r.pause()
	r.log.appendErr = errors.New("log is down")
	if err := r.run(); err == nil {
		t.Fatal("a failed append must be an error")
	}
	if len(r.log.ofType("treasury.admin")) != 0 {
		t.Fatal("appended through a failing log")
	}
	r.log.appendErr = nil
	if st := r.mustRun(); st.Counts.Mirrored != 1 || !st.Paused {
		t.Fatalf("%+v", st.Counts) // the kill switch stops transactions, not the audit trail
	}
}

func TestMirrorsMoreThanOnePageOfTransactions(t *testing.T) {
	if testing.Short() {
		t.Skip("sends 205 transactions")
	}
	r := newRig(t, rigOpts{})
	for i := 0; i < 205; i++ {
		r.adminTx(r.treasury, `{"pause":{}}`)
	}
	st := r.mustRun()
	if st.Counts.Mirrored != 205 || len(r.log.ofType("treasury.admin")) != 205 {
		t.Fatalf("%+v", st.Counts)
	}
	b, _ := os.ReadFile(filepath.Join(r.dir, "events-cursor.json"))
	var f struct {
		Pages map[string]int `json:"pages_consumed"`
	}
	_ = json.Unmarshal(b, &f)
	if f.Pages[r.treasury] != 2 { // two full pages consumed; the partial third is read again
		t.Fatalf("cursor: %s", b)
	}
	before := r.log.reads
	r.build()
	if st := r.mustRun(); st.Counts.Mirrored != 0 || len(r.log.ofType("treasury.admin")) != 205 {
		t.Fatalf("%+v", st.Counts)
	}
	// a restart reads only the last page's 5 events from the log (plus the final listing above), not all 205
	if reads := r.log.reads - before; reads > 5+10 {
		t.Fatalf("a restart re-checked %d log subjects: the cursor is not used", reads)
	}
}

func TestAdminRecordSizeIsBoundedForKMS(t *testing.T) {
	huge := strings.Repeat(`é"\`+"\x01", 40000) // unicode, quotes, backslashes and control characters expand when escaped
	var attrs []chain.Attribute
	attrs = append(attrs, chain.Attribute{Key: "_contract_address", Value: fakeContract("treasury")}, chain.Attribute{Key: "action", Value: strings.Repeat("a", 5000)})
	for i := 0; i < 300; i++ {
		attrs = append(attrs, chain.Attribute{Key: fmt.Sprintf("k%d%s", i, strings.Repeat("é", 100)), Value: huge})
	}
	ev := chain.Event{Type: syncer.AdminEvent, Attributes: attrs}
	tx := &chain.TxResult{Hash: strings.Repeat("AB", 32), Height: 9007199254740991, Timestamp: "2026-12-01T01:02:03Z"}
	signer := lib.DevSigner(lib.RoleChainSync)
	rec, err := syncer.BuildAdminRecord(lib.DevSigner(lib.RoleCharity).DID, signer.DID, "delegations", fakeContract("delegations"), tx, 99999, ev)
	if err != nil {
		t.Fatal(err)
	}
	size, _ := rec.SigningSize()
	if size > kms.MaxRawMessage {
		t.Fatalf("record is %d bytes, KMS signs at most %d", size, kms.MaxRawMessage)
	}
	if rec.Body["truncated"] != true {
		t.Fatal("truncation is not marked")
	}
	if n, _ := rec.Body["attributes_omitted"].(int); n == 0 {
		t.Fatal("dropped attributes are not counted")
	}
	// the marker is in the data, not silent
	raw, _ := json.Marshal(rec.Body["attributes"])
	if !strings.Contains(string(raw), "...[truncated") {
		t.Fatal("no truncation marker in a cut value")
	}
	// and it really signs through a KMS-backed signer
	f := kmstest.New()
	f.AddEd25519("rec-key")
	ks, err := lib.NewKMSSigner(context.Background(), f, "rec-key")
	if err != nil {
		t.Fatal(err)
	}
	rec.Signer = ""
	if err := rec.Sign(ks); err != nil {
		t.Fatalf("KMS refused the maximum record: %v", err)
	}
	if err := rec.VerifySignature(); err != nil {
		t.Fatal(err)
	}
	// a normal event is neither cut nor marked
	small := chain.Event{Type: syncer.AdminEvent, Attributes: []chain.Attribute{{Key: "_contract_address", Value: "x"}, {Key: "action", Value: "pause"}, {Key: "by", Value: "me1abc"}}}
	rec, err = syncer.BuildAdminRecord("did:key:zc", "did:key:zs", "treasury", "me1t", tx, 0, small)
	if err != nil {
		t.Fatal(err)
	}
	if _, cut := rec.Body["truncated"]; cut {
		t.Fatal("small event marked truncated")
	}
	// an event without a block time is refused rather than given an invented one
	if _, err := syncer.BuildAdminRecord("did:key:zc", "did:key:zs", "treasury", "me1t", &chain.TxResult{Hash: "AB"}, 0, small); err == nil {
		t.Fatal("no block time accepted")
	}
}
