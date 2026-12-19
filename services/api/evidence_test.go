package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
)

var testPDF = []byte("%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF\n")
var testPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 32)...)

func evB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestAnApplicantAttachesProofAndOnlyReviewersCanOpenIt(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(500)
	caseID, hdr, _ := e.apply(facts(100, 1, 120))

	code, out := e.call("POST", "/v1/applications/"+caseID+"/evidence", hdr, map[string]any{"name": `C:\Users\ada\lease.pdf`, "data": evB64(testPDF)})
	e.expect(201, code, out, "attach")
	id := out["id"].(string)
	if out["name"] != "lease.pdf" || out["content_type"] != "application/pdf" {
		t.Fatalf("the name or type: %v", out)
	}

	// It is stored sealed: neither the PDF's text nor the name appears in the database.
	var enc []byte
	e.queryRow(`SELECT data_enc FROM case_evidence WHERE id='`+id+`'`, &enc)
	if bytes.Contains(enc, []byte("%PDF-")) || len(enc) <= len(testPDF) {
		t.Fatal("the document is stored in the clear")
	}

	// The applicant sees what they attached, not the contents.
	code, out = e.call("GET", "/v1/applications/"+caseID+"/evidence", hdr, nil)
	e.expect(200, code, out, "list")
	items := out["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["size"] != float64(len(testPDF)) || items[0].(map[string]any)["data"] != nil {
		t.Fatalf("list %v", items)
	}
	if code, _ := e.call("GET", "/v1/applications/"+caseID+"/evidence", map[string]string{"X-Access-Token": "wrong"}, nil); code != 401 {
		t.Fatalf("someone else's list: %d", code)
	}

	// Staff who review cases can open it; the opening is audited. No credentials, no access.
	if code, _ := e.call("GET", "/v1/cases/"+caseID+"/evidence/"+id, nil, nil); code != 401 {
		t.Fatalf("the document with no sign-in: %d", code)
	}
	code, out = e.call("GET", "/v1/cases/"+caseID+"/evidence/"+id, staffH("stf_rev"), nil)
	e.expect(200, code, out, "staff get")
	got, _ := base64.StdEncoding.DecodeString(out["data"].(string))
	if !bytes.Equal(got, testPDF) || len(out["sha256"].(string)) != 64 {
		t.Fatalf("the file did not come back intact: %v", out["sha256"])
	}
	if n := e.count(`SELECT count(*) FROM staff_auth_events WHERE kind='evidence_viewed' AND detail LIKE '%` + id + `%'`); n != 1 {
		t.Fatalf("%d audit events for opening it", n)
	}
	// A document from another case is not found through this one.
	other, _, _ := e.apply(facts(100, 1, 80))
	if code, _ := e.call("GET", "/v1/cases/"+other+"/evidence/"+id, staffH("stf_rev"), nil); code != 404 {
		t.Fatalf("a document through the wrong case: %d", code)
	}
	// The case list tells staff how many there are.
	for _, c := range e.list("/v1/cases", staffH("stf_rev")) {
		if c["case_id"] == caseID && c["evidence"] != float64(1) {
			t.Fatalf("the case list evidence count: %v", c["evidence"])
		}
	}
}

func TestOnlyPlainDocumentsOfAReasonableSizeAreAccepted(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr, _ := e.apply(facts(100, 1, 120))
	path := "/v1/applications/" + caseID + "/evidence"

	// What a file says it is does not matter: what it starts with does.
	if code, _ := e.call("POST", path, hdr, map[string]any{"name": "invoice.pdf", "data": evB64([]byte("MZ\x90\x00 this is a program"))}); code != 415 {
		t.Fatalf("a program named .pdf: %d", code)
	}
	if code, _ := e.call("POST", path, hdr, map[string]any{"name": "x.png", "data": evB64([]byte("<html><script>alert(1)</script>"))}); code != 415 {
		t.Fatalf("html named .png: %d", code)
	}
	if code, _ := e.call("POST", path, hdr, map[string]any{"name": "x.pdf", "data": "not base64!!"}); code != 400 {
		t.Fatalf("bad base64: %d", code)
	}
	big := append([]byte("%PDF-"), bytes.Repeat([]byte("a"), evidenceMaxBytes)...)
	if code, _ := e.call("POST", path, hdr, map[string]any{"name": "big.pdf", "data": evB64(big)}); code != 413 {
		t.Fatalf("a file over the limit: %d", code)
	}
	if code, _ := e.call("POST", path, map[string]string{"X-Access-Token": "wrong"}, map[string]any{"name": "a.pdf", "data": evB64(testPDF)}); code != 401 {
		t.Fatalf("a wrong access code: %d", code)
	}
	// A name is only a label: no path, no control characters.
	code, out := e.call("POST", path, hdr, map[string]any{"name": "../../etc/pass\x00wd\n.png", "data": evB64(testPNG)})
	e.expect(201, code, out, "png")
	if out["name"] != "passwd.png" || out["content_type"] != "image/png" {
		t.Fatalf("name %q", out["name"])
	}
	// Five at most.
	for i := 0; i < evidenceMaxFiles-1; i++ {
		code, out = e.call("POST", path, hdr, map[string]any{"name": "d.pdf", "data": evB64(testPDF)})
		e.expect(201, code, out, "fill up")
	}
	if code, _ := e.call("POST", path, hdr, map[string]any{"name": "one-too-many.pdf", "data": evB64(testPDF)}); code != 409 {
		t.Fatalf("a sixth document: %d", code)
	}
}

func TestAnApplicantCanTakeADocumentBackUntilTheyHaveBeenPaid(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(500)
	caseID, hdr, _ := e.apply(facts(100, 1, 120))
	code, out := e.call("POST", "/v1/applications/"+caseID+"/evidence", hdr, map[string]any{"name": "a.pdf", "data": evB64(testPDF)})
	e.expect(201, code, out, "attach")
	first := out["id"].(string)
	code, out = e.call("POST", "/v1/applications/"+caseID+"/evidence", hdr, map[string]any{"name": "b.pdf", "data": evB64(testPDF)})
	e.expect(201, code, out, "attach again")
	second := out["id"].(string)

	code, out = e.call("POST", "/v1/applications/"+caseID+"/evidence/"+first+"/remove", hdr, nil)
	e.expect(200, code, out, "remove")
	if e.count(`SELECT count(*) FROM case_evidence WHERE application_id='`+caseID+`'`) != 1 {
		t.Fatal("the document was not deleted")
	}
	if code, _ := e.call("POST", "/v1/applications/"+caseID+"/evidence/"+first+"/remove", hdr, nil); code != 404 {
		t.Fatalf("removing it twice: %d", code)
	}
	e.verifyAndPay(caseID, "k1")
	if code, _ := e.call("POST", "/v1/applications/"+caseID+"/evidence/"+second+"/remove", hdr, nil); code != 409 {
		t.Fatalf("removing proof after payment: %d", code)
	}
}

func TestAReviewerCannotApproveWithoutProofWhenThatIsRequired(t *testing.T) {
	e := setup(t)
	e.publishRent()
	t.Setenv("EVIDENCE_REQUIRED_TO_APPROVE", "1")
	caseID, hdr, d := e.apply(facts(100, 1, 240)) // above $200: held for a person
	if d["needs_human"] != true {
		t.Fatalf("setup: %v", d)
	}
	dec := d["id"].(string)
	code, out := e.call("POST", "/v1/decisions/"+dec+"/review", staffH("stf_rev"), map[string]any{"approve": true})
	if code != 409 || !strings.Contains(out["error"].(string), "no supporting document") {
		t.Fatalf("approving with no proof: %d %v", code, out)
	}
	// Declining never needs proof.
	// Attaching one opens the way.
	code, out = e.call("POST", "/v1/applications/"+caseID+"/evidence", hdr, map[string]any{"name": "letter.pdf", "data": evB64(testPDF)})
	e.expect(201, code, out, "attach")
	code, out = e.call("POST", "/v1/decisions/"+dec+"/review", staffH("stf_rev"), map[string]any{"approve": true})
	e.expect(200, code, out, "approve with proof")
}

func TestReviewersAreToldWhenProofArrivesForACaseWaitingOnThem(t *testing.T) {
	e, mail, _, _ := notifyEnv(t)
	code, out := e.notifySet(staffH("stf_rev"), "/v1/me/notify", map[string]any{"email": "rev@example.org", "channels": map[string]any{"email": true}})
	e.expect(200, code, out, "set")
	caseID, hdr, _ := e.apply(facts(100, 1, 240))
	e.app.sendDeliveries(ctxBG())
	before := mail.count() // the "needs review" notice
	code, out = e.call("POST", "/v1/applications/"+caseID+"/evidence", hdr, map[string]any{"name": "letter.pdf", "data": evB64(testPDF)})
	e.expect(201, code, out, "attach")
	e.call("POST", "/v1/applications/"+caseID+"/evidence", hdr, map[string]any{"name": "second.pdf", "data": evB64(testPDF)})
	e.app.sendDeliveries(ctxBG())
	if mail.count() != before+1 || mail.last().Subject != "Proof was added to a case" || strings.Contains(mail.last().Body, caseID) {
		t.Fatalf("%d new mails, last %+v", mail.count()-before, mail.last())
	}
}

// memObjects is an object store in memory, for tests.
type memObjects struct {
	mu      sync.Mutex
	m       map[string][]byte
	failPut bool
}

func (o *memObjects) Put(_ context.Context, key string, data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failPut {
		return errors.New("the bucket is down")
	}
	o.m[key] = append([]byte(nil), data...)
	return nil
}
func (o *memObjects) Get(_ context.Context, key string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, ok := o.m[key]
	if !ok {
		return nil, errors.New("no such object")
	}
	return b, nil
}
func (o *memObjects) Delete(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.m, key)
	return nil
}
func (o *memObjects) count() int { o.mu.Lock(); defer o.mu.Unlock(); return len(o.m) }

func TestProofCanLiveInObjectStorageAndStillOpensOnlyForReviewers(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr, _ := e.apply(facts(100, 1, 120))
	path := "/v1/applications/" + caseID + "/evidence"

	// A document made while the database was the store.
	code, out := e.call("POST", path, hdr, map[string]any{"name": "old.pdf", "data": evB64(testPDF)})
	e.expect(201, code, out, "attach to the database")
	inDB := out["id"].(string)

	objs := &memObjects{m: map[string][]byte{}}
	e.app.evidence, e.app.evidencePrefix = objs, "evidence/"
	code, out = e.call("POST", path, hdr, map[string]any{"name": "new.pdf", "data": evB64(testPDF)})
	e.expect(201, code, out, "attach to the bucket")
	inS3 := out["id"].(string)

	var storage string
	var key *string
	var hasBytes bool
	e.queryRow(`SELECT storage, storage_key, data_enc IS NOT NULL FROM case_evidence WHERE id='`+inS3+`'`, &storage, &key, &hasBytes)
	if storage != "s3" || key == nil || *key != "evidence/charity_demo/"+inS3 || hasBytes {
		t.Fatalf("the row for the bucket copy: %s %v %v", storage, key, hasBytes)
	}
	obj, ok := objs.m[*key]
	if !ok || bytes.Contains(obj, []byte("%PDF-")) || len(obj) <= len(testPDF) {
		t.Fatal("the object in the bucket is missing or not sealed")
	}

	// Both open for a reviewer, whichever store they are in, and only for one.
	for _, id := range []string{inDB, inS3} {
		code, out = e.call("GET", "/v1/cases/"+caseID+"/evidence/"+id, staffH("stf_rev"), nil)
		e.expect(200, code, out, "staff get "+id)
		got, _ := base64.StdEncoding.DecodeString(out["data"].(string))
		if !bytes.Equal(got, testPDF) {
			t.Fatalf("%s did not come back intact", id)
		}
	}
	if code, _ := e.call("GET", "/v1/cases/"+caseID+"/evidence/"+inS3, nil, nil); code != 401 {
		t.Fatalf("the bucket copy with no sign-in: %d", code)
	}

	// A bucket that is down stores nothing and says so; no row is left pointing at nothing.
	objs.failPut = true
	if code, _ := e.call("POST", path, hdr, map[string]any{"name": "x.pdf", "data": evB64(testPDF)}); code != 502 {
		t.Fatalf("an upload while the bucket is down: %d", code)
	}
	objs.failPut = false
	if n := e.count(`SELECT count(*) FROM case_evidence WHERE application_id='` + caseID + `'`); n != 2 || objs.count() != 1 {
		t.Fatalf("%d rows, %d objects", n, objs.count())
	}

	// Removing a document removes its object.
	code, out = e.call("POST", path+"/"+inS3+"/remove", hdr, nil)
	e.expect(200, code, out, "remove")
	if objs.count() != 0 || e.count(`SELECT count(*) FROM case_evidence WHERE id='`+inS3+`'`) != 0 {
		t.Fatal("the object or the row is still there")
	}
}

func TestObjectStorageSettingsFromTheEnvironment(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	if o, _, err := evidenceObjectsFromEnv(env(nil)); err != nil || o != nil {
		t.Fatalf("unset should mean the database: %v %v", o, err)
	}
	if o, _, err := evidenceObjectsFromEnv(env(map[string]string{"EVIDENCE_STORE": "db"})); err != nil || o != nil {
		t.Fatalf("db: %v %v", o, err)
	}
	for _, bad := range []map[string]string{
		{"EVIDENCE_STORE": "ftp"},
		{"EVIDENCE_STORE": "s3"},
		{"EVIDENCE_STORE": "s3", "EVIDENCE_S3_BUCKET": "b", "EVIDENCE_S3_PREFIX": "/evidence/"},
		{"EVIDENCE_STORE": "s3", "EVIDENCE_S3_BUCKET": "b", "EVIDENCE_S3_PREFIX": "a/../b/"},
		{"EVIDENCE_STORE": "s3", "EVIDENCE_S3_BUCKET": "b", "EVIDENCE_S3_PREFIX": "evidence"},
	} {
		if _, _, err := evidenceObjectsFromEnv(env(bad)); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}
