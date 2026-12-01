package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"glassbox/lib/secrets"
)

// Paystack is Paystack Transfers to a mobile_money recipient. See docs/payout-rails.md. The
// reference we send is the idempotency key (Paystack refuses a reference it has seen). Transfer
// OTP confirmation must be off for API transfers; a transfer that waits for an OTP is read back as
// pending and never failed or retried. x-paystack-signature (HMAC-SHA512 of the raw body, keyed
// with the secret key) is checked in constant time and then used only to find the transfer, whose
// state is read back with Verify Transfer.
type Paystack struct {
	Base      string // https://api.paystack.co
	Env       string
	SecretKey *secrets.Source
	HTTP      *http.Client
}

func (*Paystack) Name() string { return "paystack" }
func (*Paystack) WireRef(payoutID string, attempt int) string {
	return canonRef(payoutID, attempt) // lowercase letters, digits, "_" and "-"
}

var paystackCurrencies = map[string]bool{"GHS": true, "KES": true}

func (*Paystack) Supports(route Route, phone string) error {
	if !paystackCurrencies[route.Currency] {
		return errors.New("Paystack mobile-money transfers are configured for GHS and KES only")
	}
	if route.Network == "" {
		return errors.New("the route has no Paystack mobile-money bank code")
	}
	return nil
}
func (*Paystack) Step(string) int64     { return 1 }
func (*Paystack) NotFoundIsFinal() bool { return true }
func (p *Paystack) httpc() *http.Client {
	if p.HTTP == nil {
		p.HTTP = newHTTP()
	}
	return p.HTTP
}
func (p *Paystack) hdr() map[string]string {
	return map[string]string{"Authorization": "Bearer " + p.SecretKey.Value(), "Content-Type": "application/json"}
}

// national turns +233551234987 into 0551234987 for a route prefix +233.
func national(phone, prefix string) string {
	return "0" + strings.TrimPrefix(phone, prefix)
}

func (p *Paystack) Submit(ctx context.Context, o Order) SubmitResult {
	// 1. The recipient. Creating a recipient moves no money and is safe to repeat.
	rb, _ := json.Marshal(map[string]any{"type": "mobile_money", "name": firstNonEmpty(o.Name, "Recipient"),
		"account_number": national(o.Phone, o.Prefix), "bank_code": o.Network, "currency": o.Currency})
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodPost, p.Base+"/transferrecipient", p.hdr(), bytes.NewReader(rb))
	var rec struct {
		Status  bool   `json:"status"`
		Message string `json:"message"`
		Data    struct {
			RecipientCode string `json:"recipient_code"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &rec)
	if err != nil || (code != 200 && code != 201) || rec.Data.RecipientCode == "" {
		// No transfer was requested, so no money can have moved.
		return SubmitResult{State: StFailed, RawStatus: "recipient_http_" + strconv.Itoa(code), Reason: "Paystack could not register the recipient: " + scrub(rec.Message)}
	}
	// 2. The transfer.
	tb, _ := json.Marshal(map[string]any{"source": "balance", "amount": o.AmountMinor, "recipient": rec.Data.RecipientCode,
		"reason": "Glassbox grant", "reference": o.WireRef, "currency": o.Currency})
	code, body, err = httpJSON(ctx, p.httpc(), http.MethodPost, p.Base+"/transfer", p.hdr(), bytes.NewReader(tb))
	if err != nil {
		return SubmitResult{State: StUnknown, Reason: "no answer from Paystack: " + err.Error()}
	}
	var out struct {
		Status  bool   `json:"status"`
		Message string `json:"message"`
		Data    struct {
			TransferCode string `json:"transfer_code"`
			Status       string `json:"status"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &out)
	msg := strings.ToLower(out.Message)
	switch {
	case (code == 200 || code == 201) && out.Status:
		return SubmitResult{State: StPending, ProviderRef: out.Data.TransferCode, RawStatus: strings.ToLower(scrub(out.Data.Status))}
	case code >= 400 && code < 500 && strings.Contains(msg, "reference") && (strings.Contains(msg, "exist") || strings.Contains(msg, "duplicate") || strings.Contains(msg, "already") || strings.Contains(msg, "used")):
		return SubmitResult{State: StUnknown, RawStatus: "duplicate_reference"}
	case code >= 400 && code < 500 && (strings.Contains(msg, "balance") || strings.Contains(msg, "insufficient")):
		return SubmitResult{State: StFailed, RawStatus: "insufficient_funds", Reason: "insufficient funds in the Paystack balance"}
	case code >= 400 && code < 500:
		return SubmitResult{State: StFailed, RawStatus: "http_" + strconv.Itoa(code), Reason: "Paystack rejected the transfer: " + scrub(out.Message)}
	}
	return SubmitResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code), Reason: "Paystack answered with an error: its outcome is not known"}
}

func (p *Paystack) Status(ctx context.Context, q StatusQuery) StatusResult {
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodGet, p.Base+"/transfer/verify/"+url.PathEscape(q.WireRef), p.hdr(), nil)
	switch {
	case err != nil:
		return StatusResult{State: StUnknown}
	case code == 404:
		return StatusResult{State: StNotFound}
	case code != 200:
		return StatusResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code)}
	}
	var out struct {
		Data struct {
			Status       string      `json:"status"`
			Reference    string      `json:"reference"`
			TransferCode string      `json:"transfer_code"`
			Amount       json.Number `json:"amount"`
			Currency     string      `json:"currency"`
			Reason       string      `json:"reason"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &out) != nil {
		return StatusResult{State: StUnknown, RawStatus: "unreadable"}
	}
	d := out.Data
	if d.Reference != "" && d.Reference != q.WireRef {
		return StatusResult{State: StUnknown, RawStatus: "reference_mismatch"}
	}
	res := StatusResult{ProviderRef: d.TransferCode, RawStatus: strings.ToLower(scrub(d.Status)), Currency: d.Currency}
	switch strings.ToLower(d.Status) {
	case "success":
		res.State = StConfirmed
		if n, err := strconv.ParseInt(d.Amount.String(), 10, 64); err == nil && d.Currency != "" {
			res.HasAmount, res.AmountMinor = true, n
		} else {
			// an amount with no currency says nothing about what was paid (the gateway compares the
			// currency only when the provider names one), and an unreadable amount says nothing either
			res.State = StUnknown
		}
	case "failed", "reversed", "rejected", "blocked":
		res.State, res.Reason = StFailed, "Paystack reports the transfer "+strings.ToLower(scrub(d.Status))
	case "pending", "otp", "processing", "received", "queued":
		res.State = StPending // "otp" is a transfer waiting for a person: never failed, never retried
	default:
		res.State = StUnknown
	}
	return res
}

func (*Paystack) WebhookPaths() map[string]string {
	return map[string]string{"POST /webhooks/paystack": "transfer"}
}

func (p *Paystack) Webhook(_ string, r *http.Request, body []byte) (Hint, error) {
	got, err := hex.DecodeString(strings.TrimSpace(r.Header.Get("x-paystack-signature")))
	if err != nil || len(got) != sha512.Size || p.SecretKey.Value() == "" {
		return Hint{}, errForged
	}
	m := hmac.New(sha512.New, []byte(p.SecretKey.Value()))
	m.Write(body)
	if !hmac.Equal(got, m.Sum(nil)) {
		return Hint{}, errForged
	}
	var ev struct {
		Event string `json:"event"`
		Data  struct {
			Reference    string `json:"reference"`
			TransferCode string `json:"transfer_code"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &ev) != nil || !strings.HasPrefix(ev.Event, "transfer.") {
		return Hint{}, nil
	}
	return Hint{WireRef: ev.Data.Reference, ProviderRef: ev.Data.TransferCode}, nil
}
