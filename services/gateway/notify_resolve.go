package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Recipient is where the case API says one case's applicant can be reached: only the channels they switched on.
type Recipient struct {
	Phone    string   `json:"phone"`
	Email    string   `json:"email"`
	Channels []string `json:"channels"`
}

// ResolvingNotify is how every sms.send call reaches a provider. The tool keeps its name (delegations and tokens
// name it), but it now messages the applicant on every channel they chose: text, email or both. The agent names the
// case, its access token and the words; the gateway asks the case API for that case's own contact details and
// hands each provider its resolved address. A phone number or address in the agent's arguments is refused, so a
// hijacked agent cannot aim a message at one it chooses (and, with a real provider, at the charity's cost).
//
// A delegation names tools, not cases, so the case scope is the case's access token: the agent must
// present the token of the case it names, which it holds only for the case it is working on (the
// applicant's own capability, the one case.status takes). The API refuses a case/token pair that does
// not match exactly as it refuses an unknown case, and caps each case per day. The token is used for
// that check only; it never reaches a provider, the log or an error.
type ResolvingNotify struct {
	SMS     SMSSender
	Email   EmailSender
	Resolve func(ctx context.Context, caseID, accessToken string) (Recipient, error)
}

func (r *ResolvingNotify) Send(ctx context.Context, c Call) (any, error) {
	var a struct {
		CaseID         string `json:"case_id"`
		AccessToken    string `json:"access_token"`
		Text           string `json:"text"`
		IdempotencyKey string `json:"idempotency_key,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.CaseID == "" || a.AccessToken == "" || strings.TrimSpace(a.Text) == "" {
		// Includes an agent that passes "to": no address is ever taken from the agent.
		return nil, toolError{"sms.send takes case_id, access_token and text; it does not take a phone number or an address", http.StatusBadRequest}
	}
	rcpt, err := r.Resolve(ctx, a.CaseID, a.AccessToken)
	if err != nil {
		return nil, err
	}

	// One attempt per channel. A failure on one channel does not stop the other, and the answer says which went
	// where, so the agent (and the case's activity) can tell a half-delivered message from a delivered one.
	results := map[string]any{}
	sent := 0
	var firstErr error
	for _, ch := range rcpt.Channels {
		var out any
		var err error
		switch ch {
		case "sms":
			out, err = r.sendOn(ctx, r.SMS, c, rcpt.Phone, a.Text, a.IdempotencyKey)
		case "email":
			key := a.IdempotencyKey
			if key != "" {
				key += ":email" // the two channels dedupe separately
			}
			out, err = r.sendOn(ctx, r.Email, c, rcpt.Email, a.Text, key)
		default:
			continue
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			results[ch] = map[string]any{"queued": false, "error": err.Error()}
			continue
		}
		sent++
		results[ch] = out
	}
	if sent == 0 {
		if firstErr == nil {
			return nil, toolError{"sms.send: no such case, or it has no way to contact the applicant", http.StatusNotFound}
		}
		return nil, firstErr
	}
	return map[string]any{"queued": true, "channels": results}, nil
}

type callSender interface {
	Send(ctx context.Context, c Call) (any, error)
}

func (r *ResolvingNotify) sendOn(ctx context.Context, s callSender, c Call, to, text, key string) (any, error) {
	args, _ := json.Marshal(map[string]string{"to": to, "text": text, "idempotency_key": key})
	c.Args = args
	return s.Send(ctx, c)
}

// resolveRecipient asks the case API where a case's applicant can be reached. Errors carry only a status
// and a generic message: nothing from the API's answer reaches the agent.
func (g *Gateway) resolveRecipient(ctx context.Context, caseID, accessToken string) (Recipient, error) {
	var out Recipient
	if err := g.post(ctx, "/internal/notify-recipient", map[string]string{"case_id": caseID, "access_token": accessToken}, &out); err != nil {
		var te toolError
		if errors.As(err, &te) {
			switch te.status {
			case http.StatusNotFound:
				return Recipient{}, toolError{"sms.send: no such case, or it has no way to contact the applicant", http.StatusNotFound}
			case http.StatusTooManyRequests:
				return Recipient{}, toolError{"sms.send: this case has reached its daily limit of messages", http.StatusTooManyRequests}
			case http.StatusUnauthorized, http.StatusForbidden:
				return Recipient{}, toolError{"sms.send: the gateway could not look up the recipient", http.StatusBadGateway}
			}
		}
		return Recipient{}, toolError{"sms.send: the recipient could not be looked up right now", http.StatusBadGateway}
	}
	// Only a channel with a detail to send to counts, whatever the API listed.
	chans := out.Channels[:0:0]
	for _, ch := range out.Channels {
		if (ch == "sms" && out.Phone != "") || (ch == "email" && out.Email != "") {
			chans = append(chans, ch)
		}
	}
	out.Channels = chans
	if len(out.Channels) == 0 {
		return Recipient{}, toolError{"sms.send: no such case, or it has no way to contact the applicant", http.StatusNotFound}
	}
	return out, nil
}
