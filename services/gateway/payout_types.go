package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Asynchronous payout rails. Mobile money does not settle inside the request: the provider accepts
// the order, the wallet owner's operator moves the money some seconds or minutes later, and the
// answer arrives by callback or by asking. The connector contract therefore has two halves, Submit
// (once, durable, idempotent by reference) and Status (any number of times, read only); settlement
// (the payout.sent record and the API's "complete") happens only when Status says the money moved.

// States of one provider request, persisted by the API (payout_provider_events).
const (
	StInitiated = "initiated" // recorded; the provider request may or may not have been sent
	StPending   = "pending"   // the provider accepted the order
	StConfirmed = "confirmed" // the provider says the money moved
	StFailed    = "failed"    // the provider says the money did not move
	StUnknown   = "unknown"   // timeout or an ambiguous answer: only a status query resolves it
	// StNotFound is only ever a Status answer: the provider has no record of our reference.
	StNotFound = "notfound"
)

// Order is one provider request. Phone is E.164, held in memory for the one Submit call and never
// logged. Everything else is safe to store.
type Order struct {
	PayoutID    string
	Attempt     int
	WireRef     string // the reference sent to the provider; deterministic from the payout id and attempt
	Phone       string
	Name        string
	AmountMinor int64
	Currency    string
	Network     string // the route's network or operator code
	Prefix      string // the route's phone prefix, for providers that want the national number
}

// SubmitResult is the provider's answer to the one request we send.
type SubmitResult struct {
	State       string // StPending, StFailed (definitely not sent or refused) or StUnknown
	ProviderRef string
	RawStatus   string
	Reason      string
}

// StatusQuery names an earlier request.
type StatusQuery struct {
	PayoutID    string
	Attempt     int
	WireRef     string
	ProviderRef string
	AmountMinor int64
	Currency    string
}

// StatusResult is what the provider says about an earlier request.
type StatusResult struct {
	State       string // StPending, StConfirmed, StFailed, StUnknown or StNotFound
	ProviderRef string
	RawStatus   string
	Reason      string
	HasAmount   bool
	AmountMinor int64
	Currency    string
}

// Hint is what a webhook tells us, and nothing more: which request to look at. It never carries an
// amount, a recipient or a verdict, so a forged or replayed body cannot settle anything.
type Hint struct {
	WireRef     string
	ProviderRef string
	// Result is set only by M-Pesa's status-query callback, which is the answer to a question we
	// asked, on a URL that carries our own secret and reference.
	Result *StatusResult
}

// Provider is one mobile-money API.
type Provider interface {
	Name() string
	// WireRef is the reference sent to the provider for one attempt: deterministic, in the provider's format.
	WireRef(payoutID string, attempt int) string
	// Supports reports whether this provider can pay this route and number.
	Supports(route Route, phone string) error
	// Step is the smallest amount, in the currency's minor units, the provider accepts (1 for
	// cents-level rails, 100 for a rail that takes whole shillings only).
	Step(currency string) int64
	Submit(ctx context.Context, o Order) SubmitResult
	Status(ctx context.Context, q StatusQuery) StatusResult
	// NotFoundIsFinal: a Status answer of not found, after the grace period, proves the request never
	// reached the provider. True where a status can be asked by our own reference.
	NotFoundIsFinal() bool
	// WebhookPaths maps a mux pattern to a kind. Webhook verifies the request and extracts a Hint;
	// a non-nil error means the request is forged (the caller answers 4xx and does nothing).
	WebhookPaths() map[string]string
	Webhook(kind string, r *http.Request, body []byte) (Hint, error)
}

var errForged = errors.New("webhook failed authentication")

// ---- reference derivation ----

// canonRef is the provider-neutral name of one attempt.
func canonRef(payoutID string, attempt int) string {
	return fmt.Sprintf("%s-%d", strings.ToLower(payoutID), attempt)
}

// hex32 is a 32-hex-character digest of the canonical reference, for providers whose reference
// formats are restrictive or unknown.
func hex32(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:16])
}

// uuidFrom derives a version-5-shaped UUID from s, deterministically. MTN requires a UUID.
func uuidFrom(s string) string {
	h := sha256.Sum256([]byte("glassbox-payout:" + s))
	b := h[:16]
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	x := hex.EncodeToString(b)
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}

// ---- no phone numbers or secrets in text ----

var digitRun = regexp.MustCompile(`\+?[0-9][0-9 \-]{5,}[0-9]`)

// scrub removes anything that looks like a phone number from provider text before it is stored,
// logged or returned: providers sometimes echo the number back in an error message.
func scrub(s string) string {
	s = digitRun.ReplaceAllString(s, "[number]")
	s = strings.ToValidUTF8(s, "")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	return s
}

// transportErr reduces a net/http error to its cause without the request URL (which can hold
// references) and never includes a body.
func transportErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return scrub(err.Error())
}

// httpJSON sends one request and returns the status and up to 1 MiB of the body. The error is
// transport-level only and carries no URL, header or body.
func httpJSON(ctx context.Context, c *http.Client, method, u string, hdr map[string]string, body io.Reader) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, nil, errors.New("bad request")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, errors.New(transportErr(err))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, nil
}

func newHTTP() *http.Client { return &http.Client{Timeout: 25 * time.Second} }

func digitsOnly(phone string) string { return strings.TrimPrefix(phone, "+") }
