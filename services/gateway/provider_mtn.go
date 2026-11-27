package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"glassbox/lib/secrets"
)

// MTNMoMo is the MTN MoMo Disbursements API (transfer). See docs/payout-rails.md for what it was
// built against. X-Reference-Id is MTN's idempotency key: a UUID we derive from the payout id and
// attempt, and a repeat of it is answered 409 and never moves money twice.
type MTNMoMo struct {
	Base            string // https://sandbox.momodeveloper.mtn.com or https://proxy.momoapi.mtn.com
	Env             string // sandbox | production
	TargetEnv       string // X-Target-Environment
	SubscriptionKey *secrets.Source
	APIUser         *secrets.Source
	APIKey          *secrets.Source
	CallbackBase    string // public base URL of this gateway; empty means rely on polling alone
	CallbackKey     *secrets.Source
	HTTP            *http.Client
	Now             func() time.Time

	mu      sync.Mutex
	token   string
	tokenAt time.Time
}

func (*MTNMoMo) Name() string { return "mtn-momo" }
func (*MTNMoMo) WireRef(payoutID string, attempt int) string {
	return uuidFrom(canonRef(payoutID, attempt))
}
func (*MTNMoMo) Supports(route Route, phone string) error {
	if len(route.Currency) != 3 {
		return errors.New("MTN MoMo needs a currency")
	}
	return nil
}
func (*MTNMoMo) Step(string) int64     { return 1 }
func (*MTNMoMo) NotFoundIsFinal() bool { return true }
func (p *MTNMoMo) httpc() *http.Client {
	if p.HTTP == nil {
		p.HTTP = newHTTP()
	}
	return p.HTTP
}
func (p *MTNMoMo) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *MTNMoMo) accessToken(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.token != "" && p.now().Before(p.tokenAt) {
		return p.token, nil
	}
	basic := base64.StdEncoding.EncodeToString([]byte(p.APIUser.Value() + ":" + p.APIKey.Value()))
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodPost, p.Base+"/disbursement/token/", map[string]string{
		"Authorization": "Basic " + basic, "Ocp-Apim-Subscription-Key": p.SubscriptionKey.Value(), "X-Target-Environment": p.TargetEnv}, nil)
	if err != nil {
		return "", errors.New("MTN MoMo authentication failed: " + err.Error())
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if (code != 200 && code != 201) || json.Unmarshal(body, &out) != nil || out.AccessToken == "" {
		return "", errors.New("MTN MoMo authentication failed (HTTP " + strconv.Itoa(code) + ")")
	}
	if out.ExpiresIn <= 60 {
		out.ExpiresIn = 120
	}
	p.token, p.tokenAt = out.AccessToken, p.now().Add(time.Duration(out.ExpiresIn-60)*time.Second)
	return p.token, nil
}

func (p *MTNMoMo) dropToken() { p.mu.Lock(); p.token = ""; p.mu.Unlock() }

func (p *MTNMoMo) headers(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok, "Ocp-Apim-Subscription-Key": p.SubscriptionKey.Value(), "X-Target-Environment": p.TargetEnv, "Content-Type": "application/json"}
}

func (p *MTNMoMo) Submit(ctx context.Context, o Order) SubmitResult {
	tok, err := p.accessToken(ctx)
	if err != nil {
		return SubmitResult{State: StFailed, Reason: err.Error()}
	}
	b, _ := json.Marshal(map[string]any{
		"amount": major(o.AmountMinor, o.Currency), "currency": o.Currency, "externalId": o.WireRef,
		"payee":        map[string]string{"partyIdType": "MSISDN", "partyId": digitsOnly(o.Phone)},
		"payerMessage": "Glassbox grant", "payeeNote": "Glassbox grant",
	})
	h := p.headers(tok)
	h["X-Reference-Id"] = o.WireRef
	if p.CallbackBase != "" && p.CallbackKey.Value() != "" {
		h["X-Callback-Url"] = strings.TrimRight(p.CallbackBase, "/") + "/webhooks/mtn-momo/" + p.CallbackKey.Value()
	}
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodPost, p.Base+"/disbursement/v1_0/transfer", h, bytes.NewReader(b))
	if err != nil {
		return SubmitResult{State: StUnknown, Reason: "no answer from MTN MoMo: " + err.Error()}
	}
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	switch {
	case code == 202:
		return SubmitResult{State: StPending, ProviderRef: o.WireRef, RawStatus: "accepted"}
	case code == 409:
		return SubmitResult{State: StUnknown, RawStatus: "duplicate_reference"} // our reference exists: resolve, never resend
	case code == 401:
		p.dropToken()
		return SubmitResult{State: StFailed, RawStatus: "http_401", Reason: "MTN MoMo rejected the credentials"}
	case code >= 400 && code < 500:
		return SubmitResult{State: StFailed, RawStatus: "http_" + strconv.Itoa(code), Reason: "MTN MoMo rejected the request: " + scrub(firstNonEmpty(e.Code, e.Message))}
	}
	return SubmitResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code), Reason: "MTN MoMo answered with an error: its outcome is not known"}
}

type mtnStatus struct {
	Amount     string          `json:"amount"`
	Currency   string          `json:"currency"`
	ExternalID string          `json:"externalId"`
	Status     string          `json:"status"`
	FinID      json.RawMessage `json:"financialTransactionId"`
	Reason     json.RawMessage `json:"reason"`
}

func rawText(r json.RawMessage) string {
	var s string
	if json.Unmarshal(r, &s) == nil {
		return s
	}
	var o struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(r, &o) == nil {
		return firstNonEmpty(o.Code, o.Message)
	}
	return ""
}

func (p *MTNMoMo) Status(ctx context.Context, q StatusQuery) StatusResult {
	tok, err := p.accessToken(ctx)
	if err != nil {
		return StatusResult{State: StUnknown}
	}
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodGet, p.Base+"/disbursement/v1_0/transfer/"+q.WireRef, p.headers(tok), nil)
	switch {
	case err != nil:
		return StatusResult{State: StUnknown}
	case code == 404:
		return StatusResult{State: StNotFound}
	case code == 401:
		p.dropToken()
		return StatusResult{State: StUnknown}
	case code != 200:
		return StatusResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code)}
	}
	var s mtnStatus
	if json.Unmarshal(body, &s) != nil {
		return StatusResult{State: StUnknown, RawStatus: "unreadable"}
	}
	res := StatusResult{RawStatus: strings.ToLower(scrub(s.Status)), ProviderRef: scrub(strings.Trim(string(s.FinID), `"`)), Currency: s.Currency}
	if res.ProviderRef == "null" {
		res.ProviderRef = ""
	}
	switch strings.ToUpper(s.Status) {
	case "SUCCESSFUL":
		res.State = StConfirmed
		if amt, ok := minorFromDecimal(s.Amount, s.Currency); ok {
			res.HasAmount, res.AmountMinor = true, amt
		} else {
			res.State = StUnknown // cannot compare the amount: not a confirmation
		}
	case "FAILED":
		res.State, res.Reason = StFailed, "MTN MoMo reports the transfer failed: "+scrub(rawText(s.Reason))
	case "PENDING":
		res.State = StPending
	default:
		res.State = StUnknown
	}
	return res
}

func (p *MTNMoMo) WebhookPaths() map[string]string {
	if p.CallbackBase == "" {
		return nil
	}
	return map[string]string{"PUT /webhooks/mtn-momo/{key}": "callback", "POST /webhooks/mtn-momo/{key}": "callback"}
}

// Webhook: MTN cannot add a header to its callback, so the secret is a route parameter (MTN's own
// guidance). The body is used for one thing, the externalId, which is our reference.
func (p *MTNMoMo) Webhook(_ string, r *http.Request, body []byte) (Hint, error) {
	k := p.CallbackKey.Value()
	if k == "" || subtle.ConstantTimeCompare([]byte(r.PathValue("key")), []byte(k)) != 1 {
		return Hint{}, errForged
	}
	var s mtnStatus
	if json.Unmarshal(body, &s) != nil {
		return Hint{}, nil
	}
	return Hint{WireRef: s.ExternalID}, nil
}
