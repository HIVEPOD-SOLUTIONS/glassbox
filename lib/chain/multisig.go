package chain

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ---- glassbox-multisig (contracts/multisig: cw-plus cw3-fixed-multisig 1.1.2) ----
//
// The multisig holds the admin authority of the other contracts. A voter proposes a list of
// CosmosMsgs, voters vote, and once the yes weight reaches the threshold anyone executes: the
// multisig then sends the messages as itself.

// MultisigVoter is one member and its voting weight.
type MultisigVoter struct {
	Addr   string `json:"addr"`
	Weight uint64 `json:"weight"`
}

// MultisigInstantiateMsg is glassbox-multisig's InstantiateMsg. threshold is an absolute weight
// (cw-utils Threshold::AbsoluteCount) and votingPeriodSecs the longest a proposal stays open.
func MultisigInstantiateMsg(voters []MultisigVoter, threshold, votingPeriodSecs uint64) ([]byte, error) {
	if len(voters) == 0 {
		return nil, errors.New("a multisig needs at least one member")
	}
	var total uint64
	seen := map[string]bool{}
	for _, v := range voters {
		if v.Addr == "" || v.Weight == 0 {
			return nil, errors.New("every member needs an address and a weight above zero")
		}
		if seen[v.Addr] {
			return nil, fmt.Errorf("member %s is listed twice", v.Addr)
		}
		seen[v.Addr] = true
		if total+v.Weight < total {
			return nil, errors.New("total weight overflows")
		}
		total += v.Weight
	}
	if threshold == 0 || threshold > total {
		return nil, fmt.Errorf("threshold %d must be between 1 and the total weight %d", threshold, total)
	}
	if votingPeriodSecs == 0 {
		return nil, errors.New("voting period must be above zero")
	}
	return marshalNoEscape(map[string]any{
		"voters":            voters,
		"threshold":         map[string]any{"absolute_count": map[string]uint64{"weight": threshold}},
		"max_voting_period": map[string]uint64{"time": votingPeriodSecs},
	})
}

// WasmExecuteCosmosMsg is the CosmosMsg::Wasm(WasmMsg::Execute) a proposal carries: it makes the
// multisig call contract with msg (and no funds).
func WasmExecuteCosmosMsg(contract string, msg []byte) (json.RawMessage, error) {
	if contract == "" || !json.Valid(msg) {
		return nil, errors.New("a wasm execute needs a contract address and a JSON msg")
	}
	return marshalNoEscape(map[string]any{"wasm": map[string]any{"execute": map[string]any{
		"contract_addr": contract, "msg": base64.StdEncoding.EncodeToString(msg), "funds": []Coin{}}}})
}

// WasmMigrateCosmosMsg is the CosmosMsg::Wasm(WasmMsg::Migrate) that makes the multisig migrate
// contract to newCodeID. It works only if the multisig is the contract's CosmWasm admin.
func WasmMigrateCosmosMsg(contract string, newCodeID uint64, msg []byte) (json.RawMessage, error) {
	if contract == "" || newCodeID == 0 || !json.Valid(msg) {
		return nil, errors.New("a wasm migrate needs a contract address, a code id and a JSON msg")
	}
	return marshalNoEscape(map[string]any{"wasm": map[string]any{"migrate": map[string]any{
		"contract_addr": contract, "new_code_id": newCodeID, "msg": base64.StdEncoding.EncodeToString(msg)}}})
}

// WasmUpdateAdminCosmosMsg is the CosmosMsg::Wasm(WasmMsg::UpdateAdmin) that makes the multisig hand the CosmWasm admin of contract
// (the right to migrate it to any code) to newAdmin. It works only if the multisig is the contract's current CosmWasm admin, and
// it cannot be undone by anyone but newAdmin. An empty newAdmin is refused: clearing the admin would make the contract immutable.
func WasmUpdateAdminCosmosMsg(contract, newAdmin string) (json.RawMessage, error) {
	if contract == "" {
		return nil, errors.New("a wasm update-admin needs a contract address")
	}
	if newAdmin == "" {
		return nil, errors.New("a wasm update-admin needs a new admin address (clearing the admin, which makes the contract immutable, is not offered)")
	}
	return marshalNoEscape(map[string]any{"wasm": map[string]any{"update_admin": map[string]any{
		"contract_addr": contract, "admin": newAdmin}}})
}

// MultisigProposeMsg is ExecuteMsg::Propose. The proposer's own vote counts as a yes. The proposal
// expires after the multisig's voting period.
func MultisigProposeMsg(title, description string, msgs ...json.RawMessage) ([]byte, error) {
	if strings.TrimSpace(title) == "" {
		return nil, errors.New("a proposal needs a title")
	}
	if len(msgs) == 0 {
		return nil, errors.New("a proposal needs at least one message")
	}
	return variant("propose", struct {
		Title       string            `json:"title"`
		Description string            `json:"description"`
		Msgs        []json.RawMessage `json:"msgs"`
	}{title, description, msgs})
}

// MultisigVoteMsg is ExecuteMsg::Vote; vote is one of yes, no, abstain, veto.
func MultisigVoteMsg(proposalID uint64, vote string) ([]byte, error) {
	switch vote {
	case "yes", "no", "abstain", "veto":
	default:
		return nil, fmt.Errorf("vote must be yes, no, abstain or veto, got %q", vote)
	}
	return variant("vote", struct {
		ProposalID uint64 `json:"proposal_id"`
		Vote       string `json:"vote"`
	}{proposalID, vote})
}

type proposalID struct {
	ProposalID uint64 `json:"proposal_id"`
}

// MultisigExecuteMsg is ExecuteMsg::Execute (anyone, once the proposal has passed).
func MultisigExecuteMsg(id uint64) ([]byte, error) { return variant("execute", proposalID{id}) }

// MultisigCloseMsg is ExecuteMsg::Close (anyone, once an unpassed proposal has expired).
func MultisigCloseMsg(id uint64) ([]byte, error) { return variant("close", proposalID{id}) }

// MultisigProposalQuery and MultisigListProposalsQuery are the read-only queries chainctl prints.
func MultisigProposalQuery(id uint64) ([]byte, error) { return variant("proposal", proposalID{id}) }
func MultisigListProposalsQuery() ([]byte, error) {
	return variant("reverse_proposals", struct {
		Limit uint32 `json:"limit"`
	}{20})
}

// ProposalMsg is one message of a multisig proposal, decoded for display. Kind is "execute" or
// "migrate" (Contract, Msg and, for a migrate, CodeID are set), "update_admin" (Contract and NewAdmin) or "other" for anything else, which
// is shown through Raw, the CosmosMsg exactly as the contract returned it.
type ProposalMsg struct {
	Kind     string
	Contract string
	CodeID   uint64
	NewAdmin string // for an update_admin: the account that becomes the contract's CosmWasm admin
	Msg      []byte
	Raw      json.RawMessage
}

// Proposal is a cw3 proposal: what the voters are being asked to approve.
type Proposal struct {
	ID          uint64
	Title       string
	Description string
	Status      string
	Msgs        []ProposalMsg
}

// ParseProposal decodes the answer to the cw3 `proposal` query. A message of a kind it does not
// know is kept raw; an answer that is not a proposal is an error.
func ParseProposal(raw []byte) (*Proposal, error) {
	var r struct {
		ID          uint64            `json:"id"`
		Title       string            `json:"title"`
		Description string            `json:"description"`
		Status      string            `json:"status"`
		Msgs        []json.RawMessage `json:"msgs"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.ID == 0 {
		return nil, fmt.Errorf("unreadable proposal: %s", trunc(raw))
	}
	p := &Proposal{ID: r.ID, Title: r.Title, Description: r.Description, Status: r.Status}
	for _, m := range r.Msgs {
		p.Msgs = append(p.Msgs, parseProposalMsg(m))
	}
	return p, nil
}

func parseProposalMsg(m json.RawMessage) ProposalMsg {
	other := ProposalMsg{Kind: "other", Raw: m}
	var w struct {
		Wasm struct {
			Execute *struct {
				Contract string `json:"contract_addr"`
				Msg      []byte `json:"msg"`
			} `json:"execute"`
			Migrate *struct {
				Contract string `json:"contract_addr"`
				CodeID   uint64 `json:"new_code_id"`
				Msg      []byte `json:"msg"`
			} `json:"migrate"`
			UpdateAdmin *struct {
				Contract string `json:"contract_addr"`
				Admin    string `json:"admin"`
			} `json:"update_admin"`
		} `json:"wasm"`
	}
	if json.Unmarshal(m, &w) != nil {
		return other
	}
	w2 := w.Wasm
	n := 0
	for _, set := range []bool{w2.Execute != nil, w2.Migrate != nil, w2.UpdateAdmin != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return other
	}
	switch {
	case w2.Execute != nil:
		return ProposalMsg{Kind: "execute", Contract: w2.Execute.Contract, Msg: w2.Execute.Msg, Raw: m}
	case w2.Migrate != nil:
		return ProposalMsg{Kind: "migrate", Contract: w2.Migrate.Contract, CodeID: w2.Migrate.CodeID, Msg: w2.Migrate.Msg, Raw: m}
	case w2.UpdateAdmin != nil:
		return ProposalMsg{Kind: "update_admin", Contract: w2.UpdateAdmin.Contract, NewAdmin: w2.UpdateAdmin.Admin, Raw: m}
	}
	return other
}

// MultisigProposal reads and decodes one proposal of the multisig contract.
func (c *Client) MultisigProposal(ctx context.Context, multisig string, id uint64) (*Proposal, error) {
	q, err := MultisigProposalQuery(id)
	if err != nil {
		return nil, err
	}
	raw, err := c.SmartQuery(ctx, multisig, q)
	if err != nil {
		return nil, err
	}
	p, err := ParseProposal(raw)
	if err != nil {
		return nil, err
	}
	if p.ID != id {
		return nil, fmt.Errorf("asked for proposal %d, the contract answered with %d", id, p.ID)
	}
	return p, nil
}
