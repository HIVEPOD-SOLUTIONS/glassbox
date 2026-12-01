package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"glassbox/lib"
)

// PayoutEvent is the CosmWasm event glassbox-treasury emits for a payout; the runtime prefixes a
// contract's custom event types with "wasm-". Attribute names: case_id, amount, denom, recipient.
const PayoutEvent = "wasm-glassbox_payout"

// PayoutSearchEvent and PayoutSearchKey name the plain attribute glassbox-treasury puts on every
// Pay response (`case_id`), which the node records in its `wasm` event. Unlike the hyphenated
// glassbox_payout event, the REST tx search can query it: `wasm.case_id=<id>`.
const (
	PayoutSearchEvent = "wasm"
	PayoutSearchKey   = "case_id"
)

// ChainQuerier is the part of Client PayCase uses besides sending the transaction.
type ChainQuerier interface {
	Execute(ctx context.Context, contract string, msg []byte, funds []Coin) (string, error)
	SmartQuery(ctx context.Context, contract string, query []byte) ([]byte, error)
	FindContractTxs(ctx context.Context, contract, eventType, key, value string) ([]*TxResult, error)
	FindTxsByEvent(ctx context.Context, eventType, key, value string, page, limit int) ([]*TxResult, int, error)
}

var _ ChainQuerier = (*Client)(nil)

// Payout is what glassbox-treasury stores for a paid case (its `payout` query response).
type Payout struct {
	AmountCents  uint64 `json:"amount_cents"`
	Amount       string `json:"amount"`
	Recipient    string `json:"recipient"`
	DelegationID string `json:"delegation_id"`
}

// ErrPayoutMismatch is returned, and nothing is submitted, when the chain already holds a payout
// for the case whose recipient or amount differ from the one we would send. It needs a human.
var ErrPayoutMismatch = errors.New("the chain already shows a different payout for this case")

// PayoutMismatchError carries the details; errors.Is(err, ErrPayoutMismatch) is true.
type PayoutMismatchError struct {
	CaseID        string
	OnChain       Payout
	WantRecipient string
	WantCents     uint64
}

func (e *PayoutMismatchError) Error() string {
	return fmt.Sprintf("%v: case %s is paid on chain as %d cents to %s, but this payout would send %d cents to %s: not submitting",
		ErrPayoutMismatch, e.CaseID, e.OnChain.AmountCents, e.OnChain.Recipient, e.WantCents, e.WantRecipient)
}

func (e *PayoutMismatchError) Is(target error) bool { return target == ErrPayoutMismatch }

// ErrPayUncertain is returned by PayCase when it cannot tell whether the case was paid: the
// transaction may still land, or the chain could not be asked. The case must NOT be recorded as
// failed (a retry is safe, and is the way to find out): errors.Is(err, ErrPayUncertain).
var ErrPayUncertain = errors.New("the outcome of the payment is not known")

// PayUncertainError carries what was seen.
type PayUncertainError struct {
	Err      error // why submitting did not give an answer
	QueryErr error // why the chain could not be asked afterwards, if that is the case
	// ChainUnpaid: the chain WAS asked just now and the treasury shows no payout for the case. The
	// outcome is still unknown (a transaction may be waiting to land), but a caller that has waited
	// far longer than any transaction can wait may treat that as the end.
	ChainUnpaid bool
}

func (e *PayUncertainError) Error() string {
	if e.QueryErr != nil {
		return fmt.Sprintf("%v: treasury pay: %v (and the chain could not be asked whether it paid: %v)", ErrPayUncertain, e.Err, e.QueryErr)
	}
	return fmt.Sprintf("%v: treasury pay: %v", ErrPayUncertain, e.Err)
}
func (e *PayUncertainError) Is(target error) bool { return target == ErrPayUncertain }
func (e *PayUncertainError) Unwrap() error        { return e.Err }

// PayResult is the outcome of PayCase.
type PayResult struct {
	TxRef   string // hash of the transaction that paid the case; empty when TxUnknown
	Adopted bool   // true: the payout already existed on chain and was not submitted by this call
	// TxUnknown: the treasury's own record shows the case paid, but the transaction could not be
	// found by event search (an indexer that is off or has pruned it). The payout is real and
	// verifiable from the contract (the payout query); only its transaction hash is not known.
	TxUnknown bool
}

// lexemeCents turns the plain decimal amount_usd lexeme ("180", "180.5", "0.05") into cents.
func lexemeCents(s string) (uint64, error) {
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 2 || whole == "" && frac == "" {
		return 0, fmt.Errorf("amount %q is not a decimal with at most 2 fractional digits", s)
	}
	for len(frac) < 2 {
		frac += "0"
	}
	if whole == "" {
		whole = "0"
	}
	w, err := strconv.ParseUint(whole, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("amount %q is not a decimal", s)
	}
	f, err := strconv.ParseUint(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("amount %q is not a decimal", s)
	}
	if w > (math.MaxUint64-99)/100 {
		return 0, fmt.Errorf("amount %q is too large", s)
	}
	return w*100 + f, nil
}

// FindPayoutTxs finds the successful transaction(s) in which treasury paid caseID.
//
// The normal path is one indexed REST search, `wasm.case_id=<id>`, whose cost does not depend on
// how many payments the treasury has made. Each hit is checked to carry a `wasm` event from this
// treasury contract with that case_id, because any contract may emit such an attribute.
//
// Only if that finds nothing, or the case id is a value the REST search cannot express, does it
// fall back to scanning the treasury's executions for the glassbox_payout event. That covers an
// instance deployed before the attribute existed. The scan is linear and gives up with a clear
// error beyond maxContractTxPages*100 executions.
func FindPayoutTxs(ctx context.Context, q ChainQuerier, treasury, caseID string) ([]*TxResult, error) {
	txs, _, err := q.FindTxsByEvent(ctx, PayoutSearchEvent, PayoutSearchKey, caseID, 1, 100)
	switch {
	case err == nil:
		var hits []*TxResult
		for _, t := range txs {
			if txPaidCase(t, treasury, caseID) {
				hits = append(hits, t)
			}
		}
		if len(hits) > 0 {
			return hits, nil
		}
	case errors.Is(err, ErrEventSearchUnsupported), errors.Is(err, ErrEventValueUnsupported):
		// cannot be searched by attribute: scan
	default:
		return nil, fmt.Errorf("searching by %s.%s: %w", PayoutSearchEvent, PayoutSearchKey, err)
	}
	txs, err = q.FindContractTxs(ctx, treasury, PayoutEvent, "case_id", caseID)
	if err != nil {
		return nil, fmt.Errorf("%w (the %s.%s search found nothing, so the treasury's executions were scanned: this instance may predate the attribute, or the node may have pruned its transaction index)",
			err, PayoutSearchEvent, PayoutSearchKey)
	}
	return txs, nil
}

func txPaidCase(t *TxResult, treasury, caseID string) bool {
	for _, ev := range t.Events {
		if ev.Type != PayoutSearchEvent {
			continue
		}
		var contract, id string
		for _, a := range ev.Attributes {
			switch a.Key {
			case "_contract_address":
				contract = a.Value
			case PayoutSearchKey:
				id = a.Value
			}
		}
		if contract == treasury && id == caseID {
			return true
		}
	}
	return false
}

// QueryPayout asks the treasury whether case_id has been paid. A nil result means it has not.
func QueryPayout(ctx context.Context, q ChainQuerier, treasury, caseID string) (*Payout, error) {
	query, err := marshalNoEscape(map[string]any{"payout": map[string]string{"case_id": caseID}})
	if err != nil {
		return nil, err
	}
	raw, err := q.SmartQuery(ctx, treasury, query)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, nil
	}
	var p Payout
	if err := json.Unmarshal(raw, &p); err != nil || p.Recipient == "" {
		return nil, fmt.Errorf("treasury payout query: unreadable answer %s", trunc(raw))
	}
	return &p, nil
}

// ErrApprovalNoDomain: the approval carries no chain id and treasury, so the treasury contract would
// refuse its signature. It is reissued (a new approval is signed with the domain); nothing was sent.
var ErrApprovalNoDomain = errors.New("the approval carries no chain id and treasury address (it predates domain separation or was issued for the simulated rail): it must be reissued")

// ErrApprovalOtherDomain: the approval is signed for a different treasury than the one being paid.
var ErrApprovalOtherDomain = errors.New("the approval is signed for another treasury")

// PayCase pays one case through the treasury exactly once, tolerating slow confirmation.
//
//  1. Ask the treasury whether the case is already paid. If it is, the chain's record is compared
//     with what this call would send. A match is adopted: nothing is submitted and the original
//     transaction is returned (found by event search over the treasury's executions). A mismatch is ErrPayoutMismatch.
//  2. Otherwise submit the Pay message.
//  3. If submitting reports any error (not included in time, failed in a block, node trouble),
//     ask the treasury again before giving up: a transaction that was merely slow may have paid
//     the case. A matching payout is adopted, a different one is ErrPayoutMismatch, and when the
//     case is still unpaid the original error is returned, which is safe to retry because the
//     next call starts again at step 1.
//
// Nothing is ever submitted while the chain shows the case paid.
func PayCase(ctx context.Context, q ChainQuerier, treasury string, ap lib.Approval, recipient string, salt []byte, delegationID string) (PayResult, error) {
	msg, err := PayMsg(ap, recipient, salt, ap.CaseID, delegationID)
	if err != nil {
		return PayResult{}, fmt.Errorf("build treasury message: %w", err)
	}
	lex, err := AmountLexeme(ap.AmountUSD)
	if err != nil {
		return PayResult{}, err
	}
	cents, err := lexemeCents(lex)
	if err != nil {
		return PayResult{}, err
	}
	adopt := func(p *Payout, ours string) (PayResult, error) {
		if p.Recipient != recipient || p.AmountCents != cents {
			return PayResult{}, &PayoutMismatchError{CaseID: ap.CaseID, OnChain: *p, WantRecipient: recipient, WantCents: cents}
		}
		txs, err := FindPayoutTxs(ctx, q, treasury, ap.CaseID)
		if err != nil {
			// The money HAS moved (the treasury's record says so). Not being able to search for the
			// transaction right now is no reason to call the payment failed: ask again later.
			return PayResult{}, &PayUncertainError{Err: fmt.Errorf("case %s is paid on chain, but searching for its transaction failed: %w", ap.CaseID, err)}
		}
		if len(txs) == 0 {
			return PayResult{Adopted: true, TxUnknown: true}, nil
		}
		ref := txs[0].Hash
		for _, t := range txs {
			if ours != "" && strings.EqualFold(t.Hash, ours) {
				ref = t.Hash
			}
		}
		return PayResult{TxRef: ref, Adopted: true}, nil
	}

	existing, err := QueryPayout(ctx, q, treasury, ap.CaseID)
	if err != nil {
		// Nothing is submitted, but an earlier attempt for this case may have landed: without being
		// able to ask, "not paid" cannot be said.
		return PayResult{}, &PayUncertainError{Err: fmt.Errorf("cannot check the chain for an existing payout, not submitting: %w", err)}
	}
	if existing != nil {
		return adopt(existing, "")
	}

	// Not paid yet, so a transaction is about to cost a fee: refuse here an approval the contract will
	// refuse anyway. The contract signs its own address and the chain id into the bytes it checks, so
	// an approval without that domain, or for another treasury, can never verify on chain. (This comes
	// after the adoption above on purpose: an old-format approval for a case that did get paid is
	// still adopted, not failed.)
	if ap.Treasury == "" || ap.ChainID == "" {
		return PayResult{}, ErrApprovalNoDomain
	}
	if ap.Treasury != treasury {
		return PayResult{}, fmt.Errorf("%w: it is for treasury %s, this payment goes to %s", ErrApprovalOtherDomain, ap.Treasury, treasury)
	}
	hash, execErr := q.Execute(ctx, treasury, msg, nil)
	if execErr == nil {
		return PayResult{TxRef: hash}, nil
	}
	// The outcome may be uncertain: look again before saying anything.
	after, qerr := QueryPayout(ctx, q, treasury, ap.CaseID)
	switch {
	case qerr == nil && after != nil:
		return adopt(after, hash)
	case qerr == nil && after == nil && isDefinitelyNotPaid(execErr):
		// This transaction was refused or failed in a block and the treasury has no payout for the
		// case: nothing was paid, and recording the payout as failed is true.
		return PayResult{}, fmt.Errorf("treasury pay: %w", execErr)
	}
	// Anything else (not included in time, node or network trouble, a cancelled call, the chain
	// not answering) cannot tell paid from unpaid: the transaction may still land.
	return PayResult{}, &PayUncertainError{Err: execErr, QueryErr: qerr, ChainUnpaid: qerr == nil && after == nil}
}

// isDefinitelyNotPaid: the error says THIS transaction cannot have paid the case.
func isDefinitelyNotPaid(err error) bool {
	var failed *TxFailedError
	var notSent *NotSentError
	if errors.As(err, &failed) {
		return !failed.Ambiguous()
	}
	return errors.As(err, &notSent)
}
