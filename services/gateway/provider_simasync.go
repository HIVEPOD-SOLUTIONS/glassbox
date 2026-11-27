package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"glassbox/lib/secrets"
)

// SimulatedAsync is the simulated rail made asynchronous, for local demos and the red-team suite:
// it moves nothing, accepts the order at once, and confirms it a moment later by calling the
// gateway's own webhook. It exercises the whole lifecycle (pending, callback, status query,
// settlement) without any provider. Its webhook is signed with the internal token.
type SimulatedAsync struct {
	Delay       time.Duration
	CallbackURL string          // the gateway's own webhook URL; empty means settle by polling only
	Secret      *secrets.Source // signs the callback: the internal token
	HTTP        *http.Client
	Now         func() time.Time

	mu     sync.Mutex
	orders map[string]time.Time // wire ref -> when it confirms
}

func (*SimulatedAsync) Name() string { return "simulated-async" }
func (*SimulatedAsync) WireRef(id string, attempt int) string {
	return "SIMA-" + hex32(canonRef(id, attempt))[:16]
}
func (*SimulatedAsync) Supports(Route, string) error { return nil }
func (*SimulatedAsync) Step(string) int64            { return 1 }
func (*SimulatedAsync) NotFoundIsFinal() bool        { return false }

func (p *SimulatedAsync) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *SimulatedAsync) sign(body []byte) string {
	m := hmac.New(sha256.New, []byte(p.Secret.Value()))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func (p *SimulatedAsync) Submit(_ context.Context, o Order) SubmitResult {
	p.mu.Lock()
	if p.orders == nil {
		p.orders = map[string]time.Time{}
	}
	if _, dup := p.orders[o.WireRef]; dup {
		p.mu.Unlock()
		return SubmitResult{State: StUnknown, RawStatus: "duplicate_reference"}
	}
	p.orders[o.WireRef] = p.now().Add(p.Delay)
	p.mu.Unlock()
	if p.CallbackURL != "" {
		time.AfterFunc(p.Delay, func() {
			body, _ := json.Marshal(map[string]string{"ref": o.WireRef})
			req, err := http.NewRequest(http.MethodPost, p.CallbackURL, bytes.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("X-Sim-Signature", p.sign(body))
			c := p.HTTP
			if c == nil {
				c = &http.Client{Timeout: 10 * time.Second}
			}
			resp, err := c.Do(req)
			if err != nil {
				log.Printf("simulated-async: callback failed (the settlement worker will poll instead)")
				return
			}
			resp.Body.Close()
		})
	}
	return SubmitResult{State: StPending, ProviderRef: o.WireRef, RawStatus: "accepted"}
}

// Status confirms an order once its delay has passed. An order this process does not remember (the
// gateway restarted) is confirmed: the simulator moved nothing, so there is nothing to lose.
func (p *SimulatedAsync) Status(_ context.Context, q StatusQuery) StatusResult {
	p.mu.Lock()
	at, ok := p.orders[q.WireRef]
	p.mu.Unlock()
	if ok && p.now().Before(at) {
		return StatusResult{State: StPending, RawStatus: "processing"}
	}
	return StatusResult{State: StConfirmed, ProviderRef: q.WireRef, RawStatus: "confirmed"}
}

func (*SimulatedAsync) WebhookPaths() map[string]string {
	return map[string]string{"POST /webhooks/simulated-async": "callback"}
}

func (p *SimulatedAsync) Webhook(_ string, r *http.Request, body []byte) (Hint, error) {
	got, err := hex.DecodeString(r.Header.Get("X-Sim-Signature"))
	if err != nil || p.Secret.Value() == "" || !hmac.Equal(got, mustHex(p.sign(body))) {
		return Hint{}, errForged
	}
	var in struct {
		Ref string `json:"ref"`
	}
	if json.Unmarshal(body, &in) != nil {
		return Hint{}, errors.New("unreadable")
	}
	return Hint{WireRef: in.Ref}, nil
}

func mustHex(s string) []byte { b, _ := hex.DecodeString(s); return b }
