package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// What the dashboard shows about the chain beyond the treasury's own settings: who holds each
// administrative power (the contract's admin, and the CosmWasm admin that may migrate it), the
// multisig that now holds them, and a check of one paid case against the chain's own record.
// Everything here only reads; nothing signs or sends.

// retryRead runs a read-only chain call up to four times. The testnet node answers one connection and times
// out on the next, so a dashboard that gave up on the first failure would show an error for a chain that is fine.
// It never retries anything that sends.
func retryRead[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var v T
	var err error
	for i := 0; i < 4; i++ {
		if v, err = fn(); err == nil {
			return v, nil
		}
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(300 * time.Millisecond):
		}
	}
	return v, err
}

// contractInfoer is the optional part of a chain client that reads a contract's code and CosmWasm admin.
type contractInfoer interface {
	ContractInfo(ctx context.Context, contract string) (*chain.ContractInfo, error)
}

type contractInfoView struct {
	CodeID uint64 `json:"code_id"`
	Admin  string `json:"admin"`
	Label  string `json:"label,omitempty"`
}

func (t *treasuryAdmin) contractInfo(ctx context.Context, contract string) (*contractInfoView, error) {
	ci, ok := t.chain.(contractInfoer)
	if !ok {
		return nil, fmt.Errorf("this chain client cannot read contract info")
	}
	info, err := retryRead(ctx, func() (*chain.ContractInfo, error) { return ci.ContractInfo(ctx, contract) })
	if err != nil {
		return nil, err
	}
	return &contractInfoView{CodeID: info.CodeID, Admin: info.Admin, Label: info.Label}, nil
}

// multisigView is the multisig's own state as the chain reports it.
type multisigView struct {
	Contract  string            `json:"contract"`
	Info      *contractInfoView `json:"info,omitempty"`
	Threshold json.RawMessage   `json:"threshold,omitempty"`
	Voters    json.RawMessage   `json:"voters,omitempty"`
	Proposals json.RawMessage   `json:"proposals,omitempty"`
	Errors    []string          `json:"errors,omitempty"`
}

func (t *treasuryAdmin) multisigView(ctx context.Context) *multisigView {
	v := &multisigView{Contract: t.multisig}
	q := func(name string, query string, into *json.RawMessage) {
		raw, err := retryRead(ctx, func() ([]byte, error) { return t.chain.SmartQuery(ctx, t.multisig, []byte(query)) })
		if err != nil {
			v.Errors = append(v.Errors, fmt.Sprintf("%s: %v", name, err))
			return
		}
		*into = raw
	}
	q("threshold", `{"threshold":{}}`, &v.Threshold)
	q("voters", `{"list_voters":{}}`, &v.Voters)
	q("proposals", `{"reverse_proposals":{"limit":10}}`, &v.Proposals)
	if info, err := t.contractInfo(ctx, t.multisig); err == nil {
		v.Info = info
	}
	return v
}

// addAuthority adds the who-holds-what facts to the chain status.
func (a *App) addAuthority(ctx context.Context, out map[string]any, cfg onChainConfig) {
	t := a.tadmin
	if info, err := t.contractInfo(ctx, t.contract); err == nil {
		out["contract_info"] = info
	} else {
		out["contract_info_error"] = err.Error()
	}
	if t.multisig == "" {
		return
	}
	out["multisig"] = t.multisigView(ctx)
	out["admin_is_multisig"] = cfg.Admin != nil && *cfg.Admin == t.multisig
}

// multisigCommand turns a treasury action into what a multisig member runs. The server never holds a
// member's key: it builds the exact message the action would send (the same builder and validation the
// signing path uses) and prints the chainctl commands that propose, vote on and execute it.
func (a *App) multisigCommand(w http.ResponseWriter, r *http.Request, s Staff) error {
	var in struct {
		Action string         `json:"action"`
		Params map[string]any `json:"params"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	t := a.tadmin
	if t == nil {
		return fail(http.StatusServiceUnavailable, "treasury controls are not configured on this server (ME_TREASURY_CONTRACT)")
	}
	if t.multisig == "" {
		return fail(http.StatusServiceUnavailable, "no multisig is configured on this server (ME_MULTISIG_CONTRACT)")
	}
	ac, ok := chain.FindTreasuryAction(in.Action)
	if !ok {
		return fail(http.StatusBadRequest, "%q is not a treasury action", in.Action)
	}
	if in.Params == nil {
		in.Params = map[string]any{}
	}
	msg, err := ac.Build(in.Params, t.prefix)
	if err != nil {
		return fail(http.StatusBadRequest, "%v", err)
	}
	file := "treasury-" + strings.ReplaceAll(ac.Name, "_", "-") + ".json"
	title := ac.Label
	cmds := []string{
		fmt.Sprintf("cat > %s <<'EOF'\n%s\nEOF", file, msg),
		fmt.Sprintf("chainctl multisig propose --contract %s --execute-contract %s --msg-file %s --title %q --yes", t.multisig, t.contract, file, title),
		fmt.Sprintf("chainctl multisig vote --contract %s --proposal PROPOSAL_ID --vote yes --yes   # a second member, with their own key", t.multisig),
		fmt.Sprintf("chainctl multisig execute --contract %s --proposal PROPOSAL_ID --yes   # anyone, once it has passed", t.multisig),
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{
		"action": ac.Name, "label": ac.Label, "timing": ac.Timing, "immediate": ac.Immediate,
		"message": json.RawMessage(msg), "multisig": t.multisig, "treasury": t.contract, "commands": cmds,
		"note": "Nothing was sent. Run these with ME_* chain settings and ME_ADMIN_KEY_HEX set to a multisig member's key. PROPOSAL_ID is printed by the propose command.",
	})
	return nil
}

// caseChainCheck compares a paid case's payout row with what the treasury contract recorded for it.
func (a *App) caseChainCheck(w http.ResponseWriter, r *http.Request, _ Staff) error {
	id := r.PathValue("id")
	if a.chainVerify == nil {
		lib.WriteJSON(w, http.StatusOK, map[string]any{"configured": false})
		return nil
	}
	var status, rail string
	var amount float64
	var txRef *string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT p.status, p.rail, p.amount::float8, p.tx_ref FROM payouts p JOIN decisions d ON d.id=p.decision_id
			WHERE d.application_id=$1 ORDER BY p.created_at DESC LIMIT 1`, id).Scan(&status, &rail, &amount, &txRef)
	})
	if err == pgx.ErrNoRows {
		return fail(http.StatusNotFound, "this case has no payout")
	}
	if err != nil {
		return err
	}
	out := map[string]any{"configured": true, "case_id": id, "status": status, "rail": rail, "amount_usd": amount, "tx_ref": txRef, "contract": a.chainVerify.contract}
	if rail != "me-treasury" {
		out["on_chain"] = false
		out["note"] = "this payout was not made on the chain rail"
		lib.WriteJSON(w, http.StatusOK, out)
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	p, err := retryRead(ctx, func() (*chainPayout, error) { return a.chainVerify.payout(ctx, id) })
	if err != nil {
		// not "no payout": the chain was not reachable, which says nothing about whether it paid. No URL or internals in the message.
		log.Printf("api: chain check for %s: %v", id, err)
		return fail(http.StatusBadGateway, "The chain did not answer in time, so nothing can be said about this payout yet. Try again in a moment.")
	}
	if p == nil {
		out["on_chain"] = false
		out["matches"] = false
		lib.WriteJSON(w, http.StatusOK, out)
		return nil
	}
	want := lib.Cents(amount)
	out["on_chain"] = true
	out["chain_amount_cents"] = p.AmountCents
	out["chain_recipient"] = p.Recipient
	out["matches"] = int64(p.AmountCents) == want
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}
