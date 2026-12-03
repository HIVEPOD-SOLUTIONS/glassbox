package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"glassbox/lib/secrets"
)

// MPesa is Safaricom Daraja B2C (BusinessPayment). Built against the Daraja documentation as
// recorded in docs/payout-rails.md. Daraja is callback-driven and its callbacks carry no signature:
//
//   - the B2C result and timeout URLs are only a prompt. They carry an unguessable path secret and
//     can be limited to Safaricom's source addresses (MPESA_CALLBACK_IPS), and whatever they say we
//     ask Daraja's Transaction Status API, whose answer is delivered to a third URL that carries the
//     secret and our own reference;
//   - settlement uses only that status answer, and only after its amount matches what we sent.
type MPesa struct {
	Base           string // https://sandbox.safaricom.co.ke or https://api.safaricom.co.ke
	Env            string
	ConsumerKey    *secrets.Source
	ConsumerSecret *secrets.Source
	Shortcode      string
	InitiatorName  string
	InitiatorPass  *secrets.Source
	Cert           *rsa.PublicKey
	// PresetCredential, sandbox only (MPESA_SECURITY_CREDENTIAL): the encrypted initiator password that
	// the Daraja portal's "Generate Security Credential" tool made, used as it is. Then InitiatorPass and
	// Cert are not needed. Production always encrypts the password with the production certificate.
	PresetCredential *secrets.Source
	CallbackBase     string // public base URL of this gateway, for ResultURL and QueueTimeOutURL
	CallbackSecret   *secrets.Source
	AllowedNets      []*net.IPNet
	HTTP             *http.Client
	Now              func() time.Time

	mu      sync.Mutex
	token   string
	tokenAt time.Time
	lastQ   map[string]time.Time
}

func (*MPesa) Name() string { return "mpesa" }

func (*MPesa) WireRef(payoutID string, attempt int) string {
	return "gb-" + hex32(canonRef(payoutID, attempt))
}

func (*MPesa) Supports(route Route, phone string) error {
	if route.Currency != "KES" {
		return errors.New("M-Pesa pays Kenyan shillings (KES) only")
	}
	if !strings.HasPrefix(phone, "+254") || len(phone) != 13 {
		return errors.New("M-Pesa pays Kenyan numbers (+254) only")
	}
	return nil
}

// Step: Daraja's Amount is a whole number of shillings.
func (*MPesa) Step(cur string) int64 { return 100 }

// NotFoundIsFinal is false: Daraja's status query is itself asynchronous and says nothing definite
// about a reference it does not know, so an M-Pesa request that may not have been sent stays
// unknown until Daraja answers or a person resolves it.
func (*MPesa) NotFoundIsFinal() bool { return false }

func (p *MPesa) httpc() *http.Client {
	if p.HTTP == nil {
		p.HTTP = newHTTP()
	}
	return p.HTTP
}

func (p *MPesa) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// accessToken returns the cached OAuth token, refreshing it a minute before it expires.
func (p *MPesa) accessToken(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.token != "" && p.now().Before(p.tokenAt) {
		return p.token, nil
	}
	basic := base64.StdEncoding.EncodeToString([]byte(p.ConsumerKey.Value() + ":" + p.ConsumerSecret.Value()))
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodGet, p.Base+"/oauth/v1/generate?grant_type=client_credentials", map[string]string{"Authorization": "Basic " + basic}, nil)
	if err != nil {
		return "", fmt.Errorf("M-Pesa authentication failed: %v", err)
	}
	var out struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if code != 200 || json.Unmarshal(body, &out) != nil || out.AccessToken == "" {
		return "", fmt.Errorf("M-Pesa authentication failed (HTTP %d)", code)
	}
	secs, _ := strconv.Atoi(strings.Trim(string(out.ExpiresIn), `" `))
	if secs <= 60 {
		secs = 120
	}
	p.token, p.tokenAt = out.AccessToken, p.now().Add(time.Duration(secs-60)*time.Second)
	return p.token, nil
}

func (p *MPesa) dropToken() { p.mu.Lock(); p.token = ""; p.mu.Unlock() }

// securityCredential is the initiator password encrypted with the Safaricom public certificate
// (RSA, PKCS#1 v1.5), base64 encoded.
func (p *MPesa) securityCredential() (string, error) {
	if p.PresetCredential != nil && p.PresetCredential.Value() != "" {
		return p.PresetCredential.Value(), nil
	}
	ct, err := rsa.EncryptPKCS1v15(rand.Reader, p.Cert, []byte(p.InitiatorPass.Value()))
	if err != nil {
		return "", errors.New("could not encrypt the M-Pesa security credential")
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

// urlSecret is the path secret of one callback URL: an HMAC, under MPESA_CALLBACK_SECRET, of the kind of
// callback and (for the status callback) the payout reference. The raw secret itself appears in NO URL: the
// result and timeout URLs go to Safaricom in every request and sit in proxy logs, and if they carried the raw
// secret, anyone who had seen one could compute the status secret of any payout. The status callback is the one
// webhook whose body is believed (it is the answer to our own Transaction Status query), so its URL must not be
// derivable from any other URL, nor valid for any other reference: a derived token is one-way, so knowing the
// result URL, or one status URL, lets nobody confirm a different payout.
func (p *MPesa) urlSecret(kind, ref string) string {
	mac := hmac.New(sha256.New, []byte(p.CallbackSecret.Value()))
	mac.Write([]byte(kind + "/" + ref))
	return hex.EncodeToString(mac.Sum(nil))
}

func (p *MPesa) statusSecret(ref string) string { return p.urlSecret("status", ref) }

func (p *MPesa) url(kind, ref string) string {
	u := strings.TrimRight(p.CallbackBase, "/") + "/webhooks/mpesa/" + kind + "/" + p.urlSecret(kind, ref)
	if ref != "" {
		u += "/" + ref
	}
	return u
}

func (p *MPesa) call(ctx context.Context, path string, body map[string]any) (int, []byte, error) {
	tok, err := p.accessToken(ctx)
	if err != nil {
		return 0, nil, err
	}
	b, _ := json.Marshal(body)
	code, resp, err := httpJSON(ctx, p.httpc(), http.MethodPost, p.Base+path, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}, bytes.NewReader(b))
	if code == http.StatusUnauthorized {
		p.dropToken()
	}
	return code, resp, err
}

type darajaAck struct {
	ResponseCode string `json:"ResponseCode"`
	ResponseDesc string `json:"ResponseDescription"`
	ErrorCode    string `json:"errorCode"`
	ErrorMessage string `json:"errorMessage"`
}

// Submit sends the B2C request. OriginatorConversationID is our deterministic reference: Daraja
// documents it as the field that prevents a double disbursement, and rejects a repeat.
func (p *MPesa) Submit(ctx context.Context, o Order) SubmitResult {
	if _, err := p.accessToken(ctx); err != nil {
		// Nothing was sent to the payment API, so no money can have moved.
		return SubmitResult{State: StFailed, Reason: err.Error()}
	}
	cred, err := p.securityCredential()
	if err != nil {
		return SubmitResult{State: StFailed, Reason: err.Error()}
	}
	code, body, err := p.call(ctx, "/mpesa/b2c/v3/paymentrequest", map[string]any{
		"OriginatorConversationID": o.WireRef,
		"InitiatorName":            p.InitiatorName,
		"SecurityCredential":       cred,
		"CommandID":                "BusinessPayment",
		"Amount":                   o.AmountMinor / 100,
		"PartyA":                   p.Shortcode,
		"PartyB":                   digitsOnly(o.Phone),
		"Remarks":                  "Glassbox grant",
		"QueueTimeOutURL":          p.url("timeout", ""),
		"ResultURL":                p.url("result", ""),
	})
	if err != nil {
		return SubmitResult{State: StUnknown, Reason: "no answer from M-Pesa: " + err.Error()}
	}
	var ack darajaAck
	_ = json.Unmarshal(body, &ack)
	switch {
	case code == 200 && ack.ResponseCode == "0":
		return SubmitResult{State: StPending, RawStatus: "accepted"}
	case code == 200 && ack.ResponseCode != "":
		return SubmitResult{State: StFailed, RawStatus: "response_" + scrub(ack.ResponseCode), Reason: "M-Pesa refused the request: " + scrub(ack.ResponseDesc)}
	case ack.ErrorCode == "500.002.1001":
		// Duplicate OriginatorConversationID: a request with this reference exists. Resolve, do not resend.
		return SubmitResult{State: StUnknown, RawStatus: "duplicate_reference"}
	case code >= 400 && code < 500:
		return SubmitResult{State: StFailed, RawStatus: "http_" + strconv.Itoa(code), Reason: "M-Pesa rejected the request: " + scrub(firstNonEmpty(ack.ErrorMessage, ack.ResponseDesc))}
	}
	return SubmitResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code), Reason: "M-Pesa answered with an error: its outcome is not known"}
}

// Status asks Daraja's Transaction Status API about the request. The answer arrives later on the
// status URL, so this returns pending; the settlement worker asks again if it never arrives. Asked
// at most once a minute per request.
func (p *MPesa) Status(ctx context.Context, q StatusQuery) StatusResult {
	p.mu.Lock()
	if p.lastQ == nil {
		p.lastQ = map[string]time.Time{}
	}
	if t, ok := p.lastQ[q.WireRef]; ok && p.now().Sub(t) < 5*time.Second {
		p.mu.Unlock()
		return StatusResult{State: StPending, RawStatus: "status_query_recent"}
	}
	p.lastQ[q.WireRef] = p.now()
	p.mu.Unlock()
	cred, err := p.securityCredential()
	if err != nil {
		return StatusResult{State: StUnknown}
	}
	req := map[string]any{
		"CommandID": "TransactionStatusQuery", "PartyA": p.Shortcode, "IdentifierType": "4",
		"Initiator": p.InitiatorName, "SecurityCredential": cred, "OriginalConversationID": q.WireRef,
		"ResultURL": p.url("status", q.WireRef), "QueueTimeOutURL": p.url("timeout", ""), "Remarks": "Glassbox status",
	}
	if q.ProviderRef != "" {
		req["TransactionID"] = q.ProviderRef
	}
	code, body, err := p.call(ctx, "/mpesa/transactionstatus/v1/query", req)
	if err != nil {
		return StatusResult{State: StUnknown}
	}
	var ack darajaAck
	_ = json.Unmarshal(body, &ack)
	if code == 200 && ack.ResponseCode == "0" {
		return StatusResult{State: StPending, RawStatus: "status_query_sent"}
	}
	return StatusResult{State: StUnknown, RawStatus: "status_query_http_" + strconv.Itoa(code)}
}

func (p *MPesa) WebhookPaths() map[string]string {
	return map[string]string{
		"POST /webhooks/mpesa/result/{secret}":       "result",
		"POST /webhooks/mpesa/timeout/{secret}":      "timeout",
		"POST /webhooks/mpesa/status/{secret}/{ref}": "status",
	}
}

type darajaResult struct {
	Result struct {
		ResultCode               json.Number `json:"ResultCode"`
		ResultDesc               string      `json:"ResultDesc"`
		OriginatorConversationID string      `json:"OriginatorConversationID"`
		TransactionID            string      `json:"TransactionID"`
		ResultParameters         struct {
			ResultParameter json.RawMessage `json:"ResultParameter"`
		} `json:"ResultParameters"`
	} `json:"Result"`
}

// params flattens ResultParameter, which Daraja sends as a list (and as one object when there is a
// single entry).
func (d darajaResult) params() map[string]string {
	out := map[string]string{}
	raw := d.Result.ResultParameters.ResultParameter
	var list []struct {
		Key   string          `json:"Key"`
		Value json.RawMessage `json:"Value"`
	}
	if json.Unmarshal(raw, &list) != nil {
		var one struct {
			Key   string          `json:"Key"`
			Value json.RawMessage `json:"Value"`
		}
		if json.Unmarshal(raw, &one) == nil {
			list = append(list, one)
		}
	}
	for _, kv := range list {
		out[kv.Key] = strings.Trim(string(kv.Value), `"`)
	}
	return out
}

func (p *MPesa) sourceAllowed(r *http.Request) bool {
	if len(p.AllowedNets) == 0 {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	for _, n := range p.AllowedNets {
		if ip != nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

func (p *MPesa) Webhook(kind string, r *http.Request, body []byte) (Hint, error) {
	sec := p.urlSecret(kind, r.PathValue("ref"))
	if p.CallbackSecret.Value() == "" || subtle.ConstantTimeCompare([]byte(r.PathValue("secret")), []byte(sec)) != 1 || !p.sourceAllowed(r) {
		return Hint{}, errForged
	}
	var d darajaResult
	if json.Unmarshal(body, &d) != nil {
		return Hint{}, nil // authenticated but unreadable: ignore
	}
	switch kind {
	case "result":
		// Only a prompt to ask Daraja: nothing in the body is believed.
		return Hint{WireRef: d.Result.OriginatorConversationID}, nil
	case "timeout":
		return Hint{WireRef: d.Result.OriginatorConversationID}, nil
	case "status":
		ref := r.PathValue("ref")
		code := d.Result.ResultCode.String()
		pr := d.params()
		if code != "0" {
			// The status query itself failed: it says nothing about the payment.
			return Hint{WireRef: ref, Result: &StatusResult{State: StUnknown, RawStatus: "status_result_" + scrub(code)}}, nil
		}
		res := StatusResult{ProviderRef: firstNonEmpty(pr["ReceiptNo"], d.Result.TransactionID), RawStatus: "status_" + scrub(pr["TransactionStatus"]), Currency: "KES"}
		if amt, ok := minorFromDecimal(pr["Amount"], "KES"); ok {
			res.HasAmount, res.AmountMinor = true, amt
		}
		switch strings.ToLower(pr["TransactionStatus"]) {
		case "completed", "success", "successful":
			res.State = StConfirmed
			if !res.HasAmount {
				res.State = StUnknown // a confirmation we cannot compare is not a confirmation
			}
		case "failed", "declined", "cancelled", "rejected":
			res.State, res.Reason = StFailed, "M-Pesa reports the transaction "+strings.ToLower(scrub(pr["TransactionStatus"]))
		default:
			res.State = StPending
		}
		return Hint{WireRef: ref, Result: &res}, nil
	}
	return Hint{}, nil
}

// ParseCert reads a PEM certificate (the Safaricom public certificate) and returns its RSA key.
func ParseCert(pemText string) (*rsa.PublicKey, error) {
	blk, _ := pem.Decode([]byte(pemText))
	if blk == nil {
		return nil, errors.New("not a PEM certificate")
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, errors.New("not a valid X.509 certificate")
	}
	k, ok := c.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the certificate does not hold an RSA key")
	}
	return k, nil
}

func parseCIDRs(list string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			if ip := net.ParseIP(s); ip != nil && ip.To4() != nil {
				s += "/32"
			} else if ip != nil {
				s += "/128"
			}
		}
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("MPESA_CALLBACK_IPS: %q is not an address or CIDR", s)
		}
		out = append(out, n)
	}
	return out, nil
}

var _ = url.QueryEscape
