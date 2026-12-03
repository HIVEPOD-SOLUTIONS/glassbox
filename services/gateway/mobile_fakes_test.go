package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib/secrets"
)

// The fakes below implement the request and response shapes recorded in docs/payout-rails.md, and
// deliver callbacks the way each provider does (Daraja: unsigned, to the URLs in the request;
// Flutterwave: verif-hash; Paystack: x-paystack-signature HMAC-SHA512; MTN: to X-Callback-Url).

type forder struct {
	wire   string
	minor  int64
	cur    string
	phone  string
	status string // pending | success | failed
	id     string
}

type fbase struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	mode      string // ok | reject | insufficient | timeout | timeout-lost
	orders    []*forder
	submitted int
	reported  int64 // when set, status answers report this amount instead of the real one
}

func (f *fbase) setMode(m string)    { f.mu.Lock(); f.mode = m; f.mu.Unlock() }
func (f *fbase) submits() int        { f.mu.Lock(); defer f.mu.Unlock(); return f.submitted }
func (f *fbase) setReported(m int64) { f.mu.Lock(); f.reported = m; f.mu.Unlock() }
func (f *fbase) last() *forder {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.orders) == 0 {
		return nil
	}
	return f.orders[len(f.orders)-1]
}
func (f *fbase) find(wire string) *forder {
	for _, o := range f.orders {
		if o.wire == wire {
			return o
		}
	}
	return nil
}
func (f *fbase) finish(ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.orders {
		if ok {
			o.status = "success"
		} else {
			o.status = "failed"
		}
	}
}
func (f *fbase) amount(o *forder) int64 {
	if f.reported != 0 {
		return f.reported
	}
	return o.minor
}
func (f *fbase) record(wire string, minor int64, cur, phone string) *forder {
	o := &forder{wire: wire, minor: minor, cur: cur, phone: phone, status: "pending", id: strconv.Itoa(1000 + len(f.orders))}
	f.orders = append(f.orders, o)
	return o
}
func drop(w http.ResponseWriter) {
	if h, ok := w.(http.Hijacker); ok {
		if c, _, err := h.Hijack(); err == nil {
			c.Close()
		}
	}
}
func readJSON(r *http.Request) map[string]any {
	var m map[string]any
	b, _ := io.ReadAll(r.Body)
	json.Unmarshal(b, &m)
	return m
}
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

type fakeProv interface {
	base() *fbase
	newProvider(gwURL string, now func() time.Time) Provider
	route() Route
	limits() map[string]Limit
	// callback builds a webhook request for o that claims a status and amount. valid=false breaks
	// the authentication (wrong path secret, hash or signature).
	callback(o *forder, success bool, claimMinor int64, valid bool) (path string, hdr map[string]string, body []byte)
	name() string
}

func src(v string) *secrets.Source { return secrets.Static(v) }

// ---- M-Pesa ----

type fakeMpesa struct {
	fbase
	key     *rsa.PrivateKey
	cert    string
	badCred int
	tokens  int
	gw      string
}

const mpesaSecret = "path-secret-0123456789abcdef"

// mpesaURLSecret is what the gateway puts in a callback URL for mpesaSecret: never the secret itself.
func mpesaURLSecret(kind, ref string) string {
	mac := hmac.New(sha256.New, []byte(mpesaSecret))
	mac.Write([]byte(kind + "/" + ref))
	return hex.EncodeToString(mac.Sum(nil))
}

const mpesaPassword = "initiator-pass"

func newFakeMpesa(t *testing.T) *fakeMpesa {
	f := &fakeMpesa{fbase: fbase{t: t, mode: "ok"}}
	f.key, _ = rsa.GenerateKey(rand.Reader, 2048)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake-safaricom"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &f.key.PublicKey, f.key)
	f.cert = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}
func (f *fakeMpesa) base() *fbase { return &f.fbase }
func (f *fakeMpesa) name() string { return "mpesa" }
func (f *fakeMpesa) route() Route {
	return Route{Prefix: "+254", Provider: "mpesa", Currency: "KES", Network: "MPESA"}
}
func (f *fakeMpesa) limits() map[string]Limit { return limitsFor("mpesa", "KES", "10", "150000") }
func (f *fakeMpesa) newProvider(gw string, now func() time.Time) Provider {
	f.gw = gw
	cert, err := ParseCert(f.cert)
	if err != nil {
		f.t.Fatal(err)
	}
	return &MPesa{Base: f.srv.URL, Env: "sandbox", ConsumerKey: src("ck"), ConsumerSecret: src("cs"), Shortcode: "600123", InitiatorName: "apiop",
		InitiatorPass: src(mpesaPassword), Cert: cert, CallbackBase: gw, CallbackSecret: src(mpesaSecret), Now: now}
}

func (f *fakeMpesa) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/oauth/v1/generate":
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("ck:cs"))
		if r.Header.Get("Authorization") != want || r.URL.Query().Get("grant_type") != "client_credentials" {
			writeJSON(w, 400, map[string]string{"errorCode": "400.008.01", "errorMessage": "Invalid Authentication passed"})
			return
		}
		f.mu.Lock()
		f.tokens++
		f.mu.Unlock()
		writeJSON(w, 200, map[string]string{"access_token": "tok-1", "expires_in": "3599"})
	case "/mpesa/b2c/v3/paymentrequest":
		in := readJSON(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.submitted++
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			writeJSON(w, 401, map[string]string{"errorCode": "404.001.03", "errorMessage": "Invalid Access Token"})
			return
		}
		// The security credential must be the initiator password encrypted to the certificate.
		ct, _ := base64.StdEncoding.DecodeString(fmt.Sprint(in["SecurityCredential"]))
		if pw, err := rsa.DecryptPKCS1v15(rand.Reader, f.key, ct); err != nil || string(pw) != mpesaPassword || in["CommandID"] != "BusinessPayment" {
			f.badCred++
			writeJSON(w, 200, map[string]any{"ResponseCode": "2001", "ResponseDescription": "The initiator information is invalid."})
			return
		}
		wire := fmt.Sprint(in["OriginatorConversationID"])
		if f.find(wire) != nil {
			writeJSON(w, 400, map[string]string{"requestId": "r1", "errorCode": "500.002.1001", "errorMessage": "Duplicate OriginatorConversationID."})
			return
		}
		switch f.mode {
		case "reject":
			writeJSON(w, 400, map[string]string{"requestId": "r1", "errorCode": "400.002.02", "errorMessage": "Bad Request - Invalid Amount"})
			return
		case "timeout-lost":
			drop(w)
			return
		}
		amt, _ := in["Amount"].(float64)
		f.record(wire, int64(amt)*100, "KES", fmt.Sprint(in["PartyB"]))
		if f.mode == "timeout" {
			drop(w)
			return
		}
		writeJSON(w, 200, map[string]string{"ConversationID": "AG_1", "OriginatorConversationID": wire, "ResponseCode": "0", "ResponseDescription": "Accept the service request successfully."})
	case "/mpesa/transactionstatus/v1/query":
		in := readJSON(r)
		f.mu.Lock()
		o := f.find(fmt.Sprint(in["OriginalConversationID"]))
		reported := f.amount(o0(o))
		f.mu.Unlock()
		// Daraja answers the query asynchronously, on the ResultURL it was given.
		resultURL := fmt.Sprint(in["ResultURL"])
		body := f.statusResult(o, reported)
		resp, err := http.Post(resultURL, "application/json", strings.NewReader(string(body)))
		if err == nil {
			resp.Body.Close()
		}
		writeJSON(w, 200, map[string]string{"OriginatorConversationID": "q1", "ConversationID": "AG_q", "ResponseCode": "0", "ResponseDescription": "Accept the service request successfully."})
	default:
		http.NotFound(w, r)
	}
}

func o0(o *forder) *forder {
	if o == nil {
		return &forder{}
	}
	return o
}

func (f *fakeMpesa) statusResult(o *forder, reported int64) []byte {
	params := []map[string]any{}
	code := 0
	if o == nil {
		code = 2001 // unknown reference
	} else {
		st := map[string]string{"pending": "Processing", "success": "Completed", "failed": "Failed"}[o.status]
		params = []map[string]any{{"Key": "TransactionStatus", "Value": st}, {"Key": "Amount", "Value": float64(reported) / 100}, {"Key": "ReceiptNo", "Value": "RCP" + o.id}}
	}
	return jsonBody(map[string]any{"Result": map[string]any{"ResultType": 0, "ResultCode": code, "ResultDesc": "x", "OriginatorConversationID": "q1", "ConversationID": "AG_q", "TransactionID": "TXQ",
		"ResultParameters": map[string]any{"ResultParameter": params}}})
}

func (f *fakeMpesa) callback(o *forder, success bool, claim int64, valid bool) (string, map[string]string, []byte) {
	sec := mpesaURLSecret("result", "")
	if !valid {
		sec = "guessed-secret-0000000000000"
	}
	code := 0
	if !success {
		code = 1
	}
	body := jsonBody(map[string]any{"Result": map[string]any{"ResultType": 0, "ResultCode": code, "ResultDesc": "x", "OriginatorConversationID": o.wire, "ConversationID": "AG_1", "TransactionID": "RCP" + o.id,
		"ResultParameters": map[string]any{"ResultParameter": []map[string]any{{"Key": "TransactionAmount", "Value": float64(claim) / 100}, {"Key": "TransactionReceipt", "Value": "RCP" + o.id}}}}})
	return "/webhooks/mpesa/result/" + sec, nil, body
}

// ---- MTN MoMo ----

type fakeMTN struct{ fbase }

const mtnKey = "mtn-callback-key-0123456789"

func newFakeMTN(t *testing.T) *fakeMTN {
	f := &fakeMTN{fbase{t: t, mode: "ok"}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}
func (f *fakeMTN) base() *fbase { return &f.fbase }
func (f *fakeMTN) name() string { return "mtn-momo" }
func (f *fakeMTN) route() Route {
	return Route{Prefix: "+256", Provider: "mtn-momo", Currency: "UGX", Network: ""}
}
func (f *fakeMTN) limits() map[string]Limit { return limitsFor("mtn-momo", "UGX", "500", "5000000") }
func (f *fakeMTN) newProvider(gw string, now func() time.Time) Provider {
	return &MTNMoMo{Base: f.srv.URL, Env: "sandbox", TargetEnv: "sandbox", SubscriptionKey: src("subkey"), APIUser: src("user-1"), APIKey: src("key-1"), CallbackBase: gw, CallbackKey: src(mtnKey), Now: now}
}
func (f *fakeMTN) statusBody(o *forder) map[string]any {
	st := map[string]string{"pending": "PENDING", "success": "SUCCESSFUL", "failed": "FAILED"}[o.status]
	b := map[string]any{"amount": major(f.amount(o), o.cur), "currency": o.cur, "externalId": o.wire, "payee": map[string]string{"partyIdType": "MSISDN", "partyId": o.phone}, "payerMessage": "m", "payeeNote": "n", "status": st}
	if st == "SUCCESSFUL" {
		b["financialTransactionId"] = "FIN" + o.id
	}
	if st == "FAILED" {
		b["reason"] = map[string]string{"code": "NOT_ENOUGH_FUNDS", "message": "x"}
	}
	return b
}
func (f *fakeMTN) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Ocp-Apim-Subscription-Key") != "subkey" {
		writeJSON(w, 401, map[string]string{"message": "Access denied due to invalid subscription key"})
		return
	}
	switch {
	case r.URL.Path == "/disbursement/token/":
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("user-1:key-1")) {
			writeJSON(w, 401, map[string]string{"error": "x"})
			return
		}
		writeJSON(w, 200, map[string]any{"access_token": "mtn-tok", "token_type": "access_token", "expires_in": 3600})
	case r.URL.Path == "/disbursement/v1_0/transfer" && r.Method == "POST":
		in := readJSON(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.submitted++
		wire := r.Header.Get("X-Reference-Id")
		if r.Header.Get("Authorization") != "Bearer mtn-tok" || r.Header.Get("X-Target-Environment") != "sandbox" || wire == "" || r.Header.Get("X-Callback-Url") == "" {
			writeJSON(w, 400, map[string]string{"code": "BAD_REQUEST"})
			return
		}
		if f.find(wire) != nil {
			writeJSON(w, 409, map[string]string{"code": "RESOURCE_ALREADY_EXIST"})
			return
		}
		switch f.mode {
		case "reject":
			writeJSON(w, 400, map[string]string{"code": "INVALID_CURRENCY", "message": "bad"})
			return
		case "timeout-lost":
			drop(w)
			return
		}
		payee, _ := in["payee"].(map[string]any)
		amt, _ := minorFromDecimal(fmt.Sprint(in["amount"]), fmt.Sprint(in["currency"]))
		f.record(wire, amt, fmt.Sprint(in["currency"]), fmt.Sprint(payee["partyId"]))
		if in["externalId"] != wire {
			f.t.Errorf("externalId should be our reference")
		}
		if f.mode == "timeout" {
			drop(w)
			return
		}
		w.WriteHeader(202)
	case strings.HasPrefix(r.URL.Path, "/disbursement/v1_0/transfer/"):
		f.mu.Lock()
		defer f.mu.Unlock()
		o := f.find(strings.TrimPrefix(r.URL.Path, "/disbursement/v1_0/transfer/"))
		if o == nil {
			writeJSON(w, 404, map[string]string{"code": "RESOURCE_NOT_FOUND"})
			return
		}
		writeJSON(w, 200, f.statusBody(o))
	default:
		http.NotFound(w, r)
	}
}
func (f *fakeMTN) callback(o *forder, success bool, claim int64, valid bool) (string, map[string]string, []byte) {
	k := mtnKey
	if !valid {
		k = "wrong-key-0000000000000000"
	}
	st := "SUCCESSFUL"
	if !success {
		st = "FAILED"
	}
	return "/webhooks/mtn-momo/" + k, nil, jsonBody(map[string]any{"amount": major(claim, o.cur), "currency": o.cur, "externalId": o.wire, "status": st, "financialTransactionId": "FIN"})
}

// ---- Flutterwave ----

type fakeFLW struct{ fbase }

const flwHash = "flw-secret-hash"

func newFakeFLW(t *testing.T) *fakeFLW {
	f := &fakeFLW{fbase{t: t, mode: "ok"}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}
func (f *fakeFLW) base() *fbase { return &f.fbase }
func (f *fakeFLW) name() string { return "flutterwave" }
func (f *fakeFLW) route() Route {
	return Route{Prefix: "+233", Provider: "flutterwave", Currency: "GHS", Network: "MTN"}
}
func (f *fakeFLW) limits() map[string]Limit { return limitsFor("flutterwave", "GHS", "1", "5000") }
func (f *fakeFLW) newProvider(string, func() time.Time) Provider {
	return &Flutterwave{Base: f.srv.URL + "/v3", Env: "sandbox", SecretKey: src("FLWSECK_TEST-abc"), WebhookHash: src(flwHash)}
}
func (f *fakeFLW) obj(o *forder) map[string]any {
	st := map[string]string{"pending": "PENDING", "success": "SUCCESSFUL", "failed": "FAILED"}[o.status]
	id, _ := strconv.Atoi(o.id)
	return map[string]any{"id": id, "reference": o.wire, "status": st, "amount": json.Number(major(f.amount(o), o.cur)), "currency": o.cur, "complete_message": "done"}
}
func (f *fakeFLW) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer FLWSECK_TEST-abc" {
		writeJSON(w, 401, map[string]string{"status": "error", "message": "Invalid authorization"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/v3/transfers" && r.Method == "POST":
		in := readJSON(r)
		f.submitted++
		wire := fmt.Sprint(in["reference"])
		if f.find(wire) != nil {
			writeJSON(w, 400, map[string]string{"status": "error", "message": "Transfer reference already exists"})
			return
		}
		switch f.mode {
		case "reject":
			writeJSON(w, 400, map[string]string{"status": "error", "message": "Invalid account_bank"})
			return
		case "insufficient":
			writeJSON(w, 400, map[string]string{"status": "error", "message": "Insufficient balance in wallet"})
			return
		case "timeout-lost":
			drop(w)
			return
		}
		amt := fmt.Sprint(in["amount"])
		minor, _ := minorFromDecimal(amt, fmt.Sprint(in["currency"]))
		o := f.record(wire, minor, fmt.Sprint(in["currency"]), fmt.Sprint(in["account_number"]))
		if f.mode == "timeout" {
			drop(w)
			return
		}
		d := f.obj(o)
		d["status"] = "NEW"
		writeJSON(w, 200, map[string]any{"status": "success", "message": "Transfer Queued Successfully", "data": d})
	case r.URL.Path == "/v3/transfers" && r.Method == "GET":
		out := []any{}
		for _, o := range f.orders {
			if o.wire == r.URL.Query().Get("reference") {
				out = append(out, f.obj(o))
			}
		}
		writeJSON(w, 200, map[string]any{"status": "success", "data": out})
	case strings.HasPrefix(r.URL.Path, "/v3/transfers/"):
		for _, o := range f.orders {
			if o.id == strings.TrimPrefix(r.URL.Path, "/v3/transfers/") {
				writeJSON(w, 200, map[string]any{"status": "success", "data": f.obj(o)})
				return
			}
		}
		writeJSON(w, 404, map[string]string{"status": "error", "message": "Transfer not found"})
	default:
		http.NotFound(w, r)
	}
}
func (f *fakeFLW) callback(o *forder, success bool, claim int64, valid bool) (string, map[string]string, []byte) {
	h := flwHash
	if !valid {
		h = "nope"
	}
	st := "SUCCESSFUL"
	if !success {
		st = "FAILED"
	}
	id, _ := strconv.Atoi(o.id)
	return "/webhooks/flutterwave", map[string]string{"verif-hash": h}, jsonBody(map[string]any{"event": "transfer.completed", "data": map[string]any{"id": id, "reference": o.wire, "status": st, "amount": json.Number(major(claim, o.cur)), "currency": o.cur}})
}

// ---- Paystack ----

type fakePaystack struct{ fbase }

const paystackKey = "sk_test_abcdef"

func newFakePaystack(t *testing.T) *fakePaystack {
	f := &fakePaystack{fbase{t: t, mode: "ok"}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}
func (f *fakePaystack) base() *fbase { return &f.fbase }
func (f *fakePaystack) name() string { return "paystack" }
func (f *fakePaystack) route() Route {
	return Route{Prefix: "+233", Provider: "paystack", Currency: "GHS", Network: "MTN"}
}
func (f *fakePaystack) limits() map[string]Limit { return limitsFor("paystack", "GHS", "1", "5000") }
func (f *fakePaystack) newProvider(string, func() time.Time) Provider {
	return &Paystack{Base: f.srv.URL, Env: "sandbox", SecretKey: src(paystackKey)}
}
func (f *fakePaystack) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+paystackKey {
		writeJSON(w, 401, map[string]any{"status": false, "message": "Invalid key"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/transferrecipient":
		in := readJSON(r)
		if in["type"] != "mobile_money" || in["bank_code"] == nil || in["currency"] == nil {
			writeJSON(w, 400, map[string]any{"status": false, "message": "bad recipient"})
			return
		}
		f.t.Logf("recipient registered") // never the number
		writeJSON(w, 201, map[string]any{"status": true, "message": "Recipient created", "data": map[string]any{"recipient_code": "RCP_" + hex.EncodeToString([]byte(fmt.Sprint(in["account_number"])))}})
	case r.URL.Path == "/transfer" && r.Method == "POST":
		in := readJSON(r)
		f.submitted++
		wire := fmt.Sprint(in["reference"])
		if f.find(wire) != nil {
			writeJSON(w, 400, map[string]any{"status": false, "message": "Transfer reference already used"})
			return
		}
		switch f.mode {
		case "reject":
			writeJSON(w, 400, map[string]any{"status": false, "message": "Recipient specified is invalid"})
			return
		case "insufficient":
			writeJSON(w, 400, map[string]any{"status": false, "message": "Your balance is not enough to fulfil this request"})
			return
		case "timeout-lost":
			drop(w)
			return
		}
		amt, _ := in["amount"].(float64)
		rc := fmt.Sprint(in["recipient"])
		phoneHex := strings.TrimPrefix(rc, "RCP_")
		ph, _ := hex.DecodeString(phoneHex)
		o := f.record(wire, int64(amt), fmt.Sprint(in["currency"]), string(ph))
		if f.mode == "timeout" {
			drop(w)
			return
		}
		writeJSON(w, 200, map[string]any{"status": true, "message": "Transfer has been queued", "data": map[string]any{"transfer_code": "TRF_" + o.id, "status": "pending", "reference": wire}})
	case strings.HasPrefix(r.URL.Path, "/transfer/verify/"):
		o := f.find(strings.TrimPrefix(r.URL.Path, "/transfer/verify/"))
		if o == nil {
			writeJSON(w, 404, map[string]any{"status": false, "message": "Transfer not found"})
			return
		}
		st := map[string]string{"pending": "pending", "success": "success", "failed": "failed"}[o.status]
		writeJSON(w, 200, map[string]any{"status": true, "message": "Transfer retrieved", "data": map[string]any{"reference": o.wire, "transfer_code": "TRF_" + o.id, "status": st, "amount": f.amount(o), "currency": o.cur}})
	default:
		http.NotFound(w, r)
	}
}
func (f *fakePaystack) callback(o *forder, success bool, claim int64, valid bool) (string, map[string]string, []byte) {
	ev := "transfer.success"
	if !success {
		ev = "transfer.failed"
	}
	body := jsonBody(map[string]any{"event": ev, "data": map[string]any{"reference": o.wire, "transfer_code": "TRF_" + o.id, "amount": claim, "currency": o.cur, "status": "success"}})
	m := hmac.New(sha512.New, []byte(paystackKey))
	m.Write(body)
	sig := hex.EncodeToString(m.Sum(nil))
	if !valid {
		sig = strings.Repeat("0", 128)
	}
	return "/webhooks/paystack", map[string]string{"x-paystack-signature": sig}, body
}

func allFakes(t *testing.T) []fakeProv {
	return []fakeProv{newFakeMpesa(t), newFakeMTN(t), newFakeFLW(t), newFakePaystack(t)}
}

func phoneFor(f fakeProv) string {
	return map[string]string{"mpesa": "+254712345678", "mtn-momo": "+256771234567", "flutterwave": "+233551234987", "paystack": "+233241234567"}[f.name()]
}

func newFake(t *testing.T, name string) fakeProv {
	switch name {
	case "mpesa":
		return newFakeMpesa(t)
	case "mtn-momo":
		return newFakeMTN(t)
	case "flutterwave":
		return newFakeFLW(t)
	}
	return newFakePaystack(t)
}

var fakeNames = []string{"mpesa", "mtn-momo", "flutterwave", "paystack"}
