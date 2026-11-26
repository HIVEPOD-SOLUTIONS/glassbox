package main

import (
	"context"
	"errors"
	"fmt"

	"glassbox/lib"
)

// PayRequest is what a payout connector receives. It carries the recipient commitment only; the
// connector resolves where the money goes from its own records, never from the agent.
type PayRequest struct {
	CaseID              string
	AmountUSD           float64
	RecipientCommitment string
	IdempotencyKey      string
}

// PayoutConnector moves money on one rail. ME Network is the first implementation; mobile money
// and other chains add a connector without touching the gateway.
type PayoutConnector interface {
	Rail() string
	Pay(ctx context.Context, req PayRequest) (txRef string, err error)
}

// SimulatedConnector is the local-development rail. It moves nothing, and its references say so.
type SimulatedConnector struct{}

func (SimulatedConnector) Rail() string { return "simulated" }

func (SimulatedConnector) Pay(_ context.Context, req PayRequest) (string, error) {
	h := lib.SHA256Hex([]byte(req.IdempotencyKey + req.RecipientCommitment))
	return "SIM-" + h[7:23], nil
}

// MEConnector will call the glassbox-treasury contract on ME Network. It is not wired until the
// contract interface and chain details in docs/verify-checklist.md are confirmed.
type MEConnector struct{ RPCURL, Contract string }

func (MEConnector) Rail() string { return "me-treasury" }

func (c MEConnector) Pay(context.Context, PayRequest) (string, error) {
	if c.RPCURL == "" || c.Contract == "" {
		return "", errors.New("ME connector is not configured (ME_RPC_URL, ME_TREASURY_CONTRACT)")
	}
	return "", fmt.Errorf("ME connector not implemented: confirm the treasury contract interface first")
}
