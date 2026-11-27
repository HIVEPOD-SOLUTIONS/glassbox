package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// ResolvingSMS is how every sms.send call reaches a provider. The agent names the case and the words;
// the gateway asks the case API for that case's own number and hands the provider the resolved
// number. A number in the agent's arguments is refused, so a hijacked agent cannot aim a message at
// a number it chooses (and, with a real provider, at the charity's cost). It can still choose which
// applicant to text, which the API caps per case per day; this is the narrowest scope the per-agent
// delegation can express today, because a delegation names tools and not cases.
type ResolvingSMS struct {
	Inner   SMSSender
	Resolve func(ctx context.Context, caseID string) (string, error)
}

func (r *ResolvingSMS) Provider() string { return r.Inner.Provider() }

func (r *ResolvingSMS) Send(ctx context.Context, c Call) (any, error) {
	var a struct {
		CaseID         string `json:"case_id"`
		Text           string `json:"text"`
		IdempotencyKey string `json:"idempotency_key,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.CaseID == "" || strings.TrimSpace(a.Text) == "" {
		// Includes an agent that passes "to": the number is never taken from the agent.
		return nil, toolError{"sms.send takes case_id and text; it does not take a phone number", http.StatusBadRequest}
	}
	to, err := r.Resolve(ctx, a.CaseID)
	if err != nil {
		return nil, err
	}
	args, _ := json.Marshal(map[string]string{"to": to, "text": a.Text, "idempotency_key": a.IdempotencyKey})
	c.Args = args
	return r.Inner.Send(ctx, c)
}

// resolveSMSRecipient asks the case API which number belongs to a case. Errors carry only a status
// and a generic message: nothing from the API's answer reaches the agent.
func (g *Gateway) resolveSMSRecipient(ctx context.Context, caseID string) (string, error) {
	var out struct {
		To string `json:"to"`
	}
	if err := g.post(ctx, "/internal/sms-recipient", map[string]string{"case_id": caseID}, &out); err != nil {
		var te toolError
		if errors.As(err, &te) {
			switch te.status {
			case http.StatusNotFound:
				return "", toolError{"sms.send: no such case, or it has no phone number", http.StatusNotFound}
			case http.StatusTooManyRequests:
				return "", toolError{"sms.send: this case has reached its daily limit of texts", http.StatusTooManyRequests}
			case http.StatusUnauthorized, http.StatusForbidden:
				return "", toolError{"sms.send: the gateway could not look up the recipient", http.StatusBadGateway}
			}
		}
		return "", toolError{"sms.send: the recipient could not be looked up right now", http.StatusBadGateway}
	}
	if out.To == "" {
		return "", toolError{"sms.send: no such case, or it has no phone number", http.StatusNotFound}
	}
	return out.To, nil
}
