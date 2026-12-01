// Package chain builds the CosmWasm execute messages Glassbox's contracts accept and submits them
// as Cosmos SDK transactions. Nothing here knows a chain's id, address prefix, denom or fees:
// those are all Config.
package chain

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"glassbox/lib"
)

func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// rawSig turns "ed25519:<std base64>" into the 64 raw bytes the contracts take.
func rawSig(s string) ([]byte, error) {
	enc, ok := strings.CutPrefix(s, "ed25519:")
	if !ok {
		return nil, errors.New("signature must start with ed25519:")
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, fmt.Errorf("bad signature encoding: %w", err)
	}
	if len(b) != 64 {
		return nil, fmt.Errorf("signature is %d bytes, want 64", len(b))
	}
	return b, nil
}

// AnchorMsg is glassbox-anchor's ExecuteMsg::Anchor for a signed log checkpoint.
func AnchorMsg(cp lib.Checkpoint) ([]byte, error) {
	sig, err := rawSig(cp.Sig)
	if err != nil {
		return nil, err
	}
	type anchor struct {
		LogID      string `json:"log_id"`
		Size       uint64 `json:"size"`
		Root       string `json:"root"`
		SignedNote string `json:"signed_note"`
		Sig        []byte `json:"sig"` // base64 (std) as cosmwasm Binary
	}
	return marshalNoEscape(struct {
		Anchor anchor `json:"anchor"`
	}{anchor{cp.LogID, cp.Size, cp.Root, cp.Note, sig}})
}

// Caps are a delegation's integer-cent spending limits.
type Caps struct {
	PerTxCents     uint64 `json:"per_tx_cents"`
	PerPeriodCents uint64 `json:"per_period_cents"`
	PeriodSecs     uint64 `json:"period_secs"`
}

// RegisterMsg is glassbox-delegations' ExecuteMsg::Register. A cosmwasm Timestamp is a string of
// nanoseconds since the Unix epoch.
func RegisterMsg(id, agent, tokenHash string, caps Caps, expires time.Time) ([]byte, error) {
	if expires.IsZero() {
		return nil, errors.New("expires is required")
	}
	type register struct {
		ID        string `json:"id"`
		Agent     string `json:"agent"`
		TokenHash string `json:"token_hash"`
		Caps      Caps   `json:"caps"`
		Expires   string `json:"expires"`
	}
	return marshalNoEscape(struct {
		Register register `json:"register"`
	}{register{id, agent, tokenHash, caps, strconv.FormatInt(expires.UnixNano(), 10)}})
}

// RevokeMsg is glassbox-delegations' ExecuteMsg::Revoke.
func RevokeMsg(id string) ([]byte, error) {
	return marshalNoEscape(struct {
		Revoke struct {
			ID string `json:"id"`
		} `json:"revoke"`
	}{struct {
		ID string `json:"id"`
	}{id}})
}

// RecipientCommitment is "sha256:" + hex(sha256(salt || recipient || case_id)), the value the
// rules service puts in an approval and the treasury recomputes from the revealed recipient.
func RecipientCommitment(salt []byte, recipient, caseID string) string {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(recipient))
	h.Write([]byte(caseID))
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// AmountLexeme is the exact JSON number text the approval was signed with (what lib.JCS writes
// into its signing bytes). The treasury splices it raw into the canonical bytes, so it must be a
// plain decimal with at most two fractional digits.
func AmountLexeme(usd float64) (string, error) {
	s, err := lib.JSONNumber(usd)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(s, "eE+-") {
		return "", fmt.Errorf("amount %s is not a plain positive decimal", s)
	}
	if _, frac, ok := strings.Cut(s, "."); ok && len(frac) > 2 {
		return "", fmt.Errorf("amount %s has more than 2 decimals", s)
	}
	if s == "0" {
		return "", errors.New("amount is zero")
	}
	if usd > lib.MaxUSD {
		return "", fmt.Errorf("amount %s is above the maximum of $%.0f", s, lib.MaxUSD)
	}
	return s, nil
}

// PayMsg is glassbox-treasury's ExecuteMsg::Pay. recipient and salt are the revealed pair whose
// commitment the approval carries; the sender of the transaction must be the delegation's agent.
func PayMsg(ap lib.Approval, recipient string, salt []byte, caseID, delegationID string) ([]byte, error) {
	amount, err := AmountLexeme(ap.AmountUSD)
	if err != nil {
		return nil, err
	}
	sig, err := rawSig(ap.Sig)
	if err != nil {
		return nil, err
	}
	if recipient == "" || len(salt) == 0 {
		return nil, errors.New("recipient and salt are required")
	}
	type approval struct {
		CaseID              string `json:"case_id"`
		AmountUSD           string `json:"amount_usd"`
		RecipientCommitment string `json:"recipient_commitment"`
		DecisionLeaf        string `json:"decision_leaf"`
		Expires             string `json:"expires"`
		Sig                 []byte `json:"sig"`
	}
	type pay struct {
		CaseID       string   `json:"case_id"`
		AmountUSD    string   `json:"amount_usd"`
		Recipient    string   `json:"recipient"`
		Salt         []byte   `json:"salt"`
		DelegationID string   `json:"delegation_id"`
		Approval     approval `json:"approval"`
	}
	raw, err := marshalNoEscape(struct {
		Pay pay `json:"pay"`
	}{pay{caseID, amount, recipient, salt, delegationID, approval{ap.CaseID, amount, ap.RecipientCommitment, ap.DecisionLeaf, ap.Expires, sig}}})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// ---- admin messages (contracts/treasury, anchor and delegations) ----
//
// Each is one JSON object the contract's serde enum expects, byte for byte; the vectors in
// lib/testdata/chain-vectors.json pin them and the contracts' tests execute them verbatim.

func unit(name string) ([]byte, error) {
	return marshalNoEscape(map[string]struct{}{name: {}})
}

func variant(name string, fields any) ([]byte, error) {
	return marshalNoEscape(map[string]any{name: fields})
}

func checkKey32(what string, pub []byte) error {
	if len(pub) != 32 {
		return fmt.Errorf("%s must be a 32-byte ed25519 key, got %d bytes", what, len(pub))
	}
	return nil
}

// checkUint128 accepts a plain base-10 non-negative integer (cosmwasm Uint128 is a JSON string).
func checkUint128(what, s string) error {
	if !isDigits(s) || (len(s) > 1 && s[0] == '0') {
		return fmt.Errorf("%s must be a base-10 integer without a sign or leading zeros", what)
	}
	if n, ok := new(big.Int).SetString(s, 10); !ok || n.BitLen() > 128 {
		return fmt.Errorf("%s does not fit in 128 bits", what)
	}
	return nil
}

// TreasuryDepositMsg is ExecuteMsg::Deposit. The funds travel with the transaction, not in the message:
// exactly one coin, in the treasury's denom, above zero. donationRef and program are recorded in the
// glassbox_deposit event so a deposit can be tied to the donation record that caused it.
func TreasuryDepositMsg(donationRef, program string) ([]byte, error) {
	if donationRef == "" || program == "" {
		return nil, errors.New("a deposit needs a donation reference and a program")
	}
	return variant("deposit", struct {
		DonationRef string `json:"donation_ref"`
		Program     string `json:"program"`
	}{donationRef, program})
}

// TreasuryPauseMsg is ExecuteMsg::Pause (admin or a pauser). Deposits keep working; Pay stops.
func TreasuryPauseMsg() ([]byte, error) { return unit("pause") }

// TreasuryUnpauseMsg is ExecuteMsg::Unpause (admin only).
func TreasuryUnpauseMsg() ([]byte, error) { return unit("unpause") }

// ProposeRulesKeyMsg is ExecuteMsg::ProposeRulesKey: the new rules key, effective after delay_secs.
func ProposeRulesKeyMsg(pub []byte) ([]byte, error) {
	if err := checkKey32("rules key", pub); err != nil {
		return nil, err
	}
	return variant("propose_rules_key", struct {
		Pubkey []byte `json:"pubkey"`
	}{pub})
}

func CancelRulesKeyMsg() ([]byte, error) { return unit("cancel_rules_key") }
func ApplyRulesKeyMsg() ([]byte, error)  { return unit("apply_rules_key") }

// ProposeSweepMsg is ExecuteMsg::ProposeSweep. amount is in the treasury's base units; the
// destination is the reserve fixed at instantiate, there is no address in the message.
func ProposeSweepMsg(amount string) ([]byte, error) {
	if err := checkUint128("amount", amount); err != nil {
		return nil, err
	}
	if amount == "0" {
		return nil, errors.New("amount is zero")
	}
	return variant("propose_sweep", struct {
		Amount string `json:"amount"`
	}{amount})
}

func CancelSweepMsg() ([]byte, error)  { return unit("cancel_sweep") }
func ExecuteSweepMsg() ([]byte, error) { return unit("execute_sweep") }

type globalCap struct {
	CapCents   uint64 `json:"cap_cents"`
	WindowSecs uint64 `json:"window_secs"`
}

func globalCapMsg(name string, capCents, windowSecs uint64) ([]byte, error) {
	if capCents == 0 || windowSecs == 0 {
		return nil, errors.New("cap_cents and window_secs must be above zero")
	}
	return variant(name, globalCap{capCents, windowSecs})
}

// SetGlobalCapMsg is ExecuteMsg::SetGlobalCap: immediate, accepted only if it does not loosen the cap.
func SetGlobalCapMsg(capCents, windowSecs uint64) ([]byte, error) {
	return globalCapMsg("set_global_cap", capCents, windowSecs)
}

// ProposeGlobalCapMsg is ExecuteMsg::ProposeGlobalCap (any change, applied after delay_secs).
func ProposeGlobalCapMsg(capCents, windowSecs uint64) ([]byte, error) {
	return globalCapMsg("propose_global_cap", capCents, windowSecs)
}

func ApplyGlobalCapMsg() ([]byte, error)  { return unit("apply_global_cap") }
func CancelGlobalCapMsg() ([]byte, error) { return unit("cancel_global_cap") }

// ProposeRateMsg is ExecuteMsg::ProposeRate; unitsPerCent is a base-10 integer.
func ProposeRateMsg(unitsPerCent string) ([]byte, error) {
	if err := checkUint128("units_per_cent", unitsPerCent); err != nil {
		return nil, err
	}
	if unitsPerCent == "0" {
		return nil, errors.New("units_per_cent is zero")
	}
	return variant("propose_rate", struct {
		UnitsPerCent string `json:"units_per_cent"`
	}{unitsPerCent})
}

func ApplyRateMsg() ([]byte, error)  { return unit("apply_rate") }
func CancelRateMsg() ([]byte, error) { return unit("cancel_rate") }

// ProposeAdminMsg is ExecuteMsg::ProposeAdmin; the proposed address must then send AcceptAdmin.
func ProposeAdminMsg(newAdmin string) ([]byte, error) {
	if newAdmin == "" {
		return nil, errors.New("new_admin is required")
	}
	return variant("propose_admin", struct {
		NewAdmin string `json:"new_admin"`
	}{newAdmin})
}

func AcceptAdminMsg() ([]byte, error) { return unit("accept_admin") }

func updateList(name string, add, remove []string) ([]byte, error) {
	if len(add) == 0 && len(remove) == 0 {
		return nil, errors.New("nothing to add or remove")
	}
	if add == nil {
		add = []string{}
	}
	if remove == nil {
		remove = []string{}
	}
	return variant(name, struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}{add, remove})
}

// UpdateOperatorsMsg is glassbox-anchor's ExecuteMsg::UpdateOperators (admin only, immediate).
func UpdateOperatorsMsg(add, remove []string) ([]byte, error) {
	return updateList("update_operators", add, remove)
}

// UpdateAdminsMsg is glassbox-delegations' ExecuteMsg::UpdateAdmins (any current admin).
func UpdateAdminsMsg(add, remove []string) ([]byte, error) {
	return updateList("update_admins", add, remove)
}

// ProposeLogKeyMsg is glassbox-anchor's ExecuteMsg::ProposeLogKey.
func ProposeLogKeyMsg(pub []byte) ([]byte, error) {
	if err := checkKey32("log key", pub); err != nil {
		return nil, err
	}
	return variant("propose_log_key", struct {
		Pubkey []byte `json:"pubkey"`
	}{pub})
}

func ApplyLogKeyMsg() ([]byte, error)  { return unit("apply_log_key") }
func CancelLogKeyMsg() ([]byte, error) { return unit("cancel_log_key") }
