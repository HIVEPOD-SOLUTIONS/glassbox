package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"glassbox/lib/secrets"
)

// Flutterwave is Flutterwave v3 Transfers to mobile money. See docs/payout-rails.md. The create
// call carries our reference, which Flutterwave requires to be unique; the verif-hash webhook is
// checked in constant time and then only used to find the transfer, whose state is read back with
// a fetch.
type Flutterwave struct {
	Base        string // https://api.flutterwave.com/v3
	Env         string // sandbox | production
	SecretKey   *secrets.Source
	WebhookHash *secrets.Source
	HTTP        *http.Client
}

func (*Flutterwave) Name() string { return "flutterwave" }
func (*Flutterwave) WireRef(payoutID string, attempt int) string {
	return canonRef(payoutID, attempt)
}

var flwCurrencies = map[string]bool{"KES": true, "GHS": true, "UGX": true, "TZS": true, "RWF": true, "ZMW": true, "XOF": true, "XAF": true}

func (*Flutterwave) Supports(route Route, phone string) error {
	if !flwCurrencies[route.Currency] {
		return errors.New("Flutterwave mobile-money transfers are not configured for " + route.Currency)
	}
	if route.Network == "" {
		return errors.New("the route has no Flutterwave network code (account_bank)")
	}
	return nil
}
func (*Flutterwave) Step(string) int64 { return 1 }

// NotFoundIsFinal is false: Flutterwave's lookup by our reference has not been confirmed against the live API, and a
// lookup that misses a transfer that DID go through would let the gateway fail the payout and send it again. Until it is
// confirmed in production, a miss never proves that no money moved: the payout stays open for a person (or the
// provider's own confirmation) instead of being retried.
func (*Flutterwave) NotFoundIsFinal() bool { return false }
func (p *Flutterwave) httpc() *http.Client {
	if p.HTTP == nil {
		p.HTTP = newHTTP()
	}
	return p.HTTP
}
func (p *Flutterwave) hdr() map[string]string {
	return map[string]string{"Authorization": "Bearer " + p.SecretKey.Value(), "Content-Type": "application/json"}
}

type flwTransfer struct {
	ID        json.Number `json:"id"`
	Reference string      `json:"reference"`
	Status    string      `json:"status"`
	Amount    json.Number `json:"amount"`
	Currency  string      `json:"currency"`
	Message   string      `json:"complete_message"`
}

func (p *Flutterwave) Submit(ctx context.Context, o Order) SubmitResult {
	b, _ := json.Marshal(map[string]any{
		"account_bank": o.Network, "account_number": digitsOnly(o.Phone),
		"amount": json.Number(major(o.AmountMinor, o.Currency)), "currency": o.Currency, "debit_currency": o.Currency,
		"reference": o.WireRef, "narration": "Glassbox grant", "beneficiary_name": firstNonEmpty(o.Name, "Recipient"),
	})
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodPost, p.Base+"/transfers", p.hdr(), bytes.NewReader(b))
	if err != nil {
		return SubmitResult{State: StUnknown, Reason: "no answer from Flutterwave: " + err.Error()}
	}
	var out struct {
		Status  string      `json:"status"`
		Message string      `json:"message"`
		Data    flwTransfer `json:"data"`
	}
	_ = json.Unmarshal(body, &out)
	msg := strings.ToLower(out.Message)
	switch {
	case code == 200 && out.Status == "success":
		return SubmitResult{State: StPending, ProviderRef: out.Data.ID.String(), RawStatus: strings.ToLower(scrub(out.Data.Status))}
	case code == 400 && strings.Contains(msg, "reference") && (strings.Contains(msg, "exist") || strings.Contains(msg, "duplicate") || strings.Contains(msg, "already")):
		return SubmitResult{State: StUnknown, RawStatus: "duplicate_reference"}
	case code == 400 && strings.Contains(msg, "balance"):
		return SubmitResult{State: StFailed, RawStatus: "insufficient_funds", Reason: "insufficient funds in the Flutterwave balance"}
	case code >= 400 && code < 500:
		return SubmitResult{State: StFailed, RawStatus: "http_" + strconv.Itoa(code), Reason: "Flutterwave rejected the request: " + scrub(out.Message)}
	}
	return SubmitResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code), Reason: "Flutterwave answered with an error: its outcome is not known"}
}

func (p *Flutterwave) Status(ctx context.Context, q StatusQuery) StatusResult {
	u := p.Base + "/transfers?reference=" + url.QueryEscape(q.WireRef)
	byID := q.ProviderRef != ""
	if byID {
		u = p.Base + "/transfers/" + url.PathEscape(q.ProviderRef)
	}
	code, body, err := httpJSON(ctx, p.httpc(), http.MethodGet, u, p.hdr(), nil)
	switch {
	case err != nil:
		return StatusResult{State: StUnknown}
	case code == 404:
		return StatusResult{State: StNotFound}
	case code != 200:
		return StatusResult{State: StUnknown, RawStatus: "http_" + strconv.Itoa(code)}
	}
	var t flwTransfer
	if byID {
		var one struct {
			Data flwTransfer `json:"data"`
		}
		if json.Unmarshal(body, &one) != nil {
			return StatusResult{State: StUnknown, RawStatus: "unreadable"}
		}
		t = one.Data
	} else {
		var list struct {
			Data []flwTransfer `json:"data"`
		}
		if json.Unmarshal(body, &list) != nil {
			return StatusResult{State: StUnknown, RawStatus: "unreadable"}
		}
		for _, c := range list.Data {
			if c.Reference == q.WireRef {
				t = c
			}
		}
		if t.Reference == "" {
			return StatusResult{State: StNotFound}
		}
	}
	if t.Reference != "" && t.Reference != q.WireRef {
		return StatusResult{State: StUnknown, RawStatus: "reference_mismatch"}
	}
	res := StatusResult{ProviderRef: t.ID.String(), RawStatus: strings.ToLower(scrub(t.Status)), Currency: t.Currency}
	switch strings.ToUpper(t.Status) {
	case "SUCCESSFUL":
		res.State = StConfirmed
		if amt, ok := minorFromDecimal(t.Amount.String(), t.Currency); ok {
			res.HasAmount, res.AmountMinor = true, amt
		} else {
			res.State = StUnknown
		}
	case "FAILED":
		res.State, res.Reason = StFailed, "Flutterwave reports the transfer failed: "+scrub(t.Message)
	case "NEW", "PENDING":
		res.State = StPending
	default:
		res.State = StUnknown
	}
	return res
}

func (*Flutterwave) WebhookPaths() map[string]string {
	return map[string]string{"POST /webhooks/flutterwave": "transfer"}
}

func (p *Flutterwave) Webhook(_ string, r *http.Request, body []byte) (Hint, error) {
	want := p.WebhookHash.Value()
	if want == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("verif-hash")), []byte(want)) != 1 {
		return Hint{}, errForged
	}
	var ev struct {
		Event string `json:"event"`
		Data  struct {
			ID        json.Number `json:"id"`
			Reference string      `json:"reference"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &ev) != nil || !strings.HasPrefix(ev.Event, "transfer") {
		return Hint{}, nil
	}
	return Hint{WireRef: ev.Data.Reference, ProviderRef: ev.Data.ID.String()}, nil
}
