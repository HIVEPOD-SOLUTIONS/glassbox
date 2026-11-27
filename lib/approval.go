package lib

import (
	"encoding/json"
	"fmt"
	"time"
)

// Approval is the payout approval the rules service signs (spec 5.5, specs/payout-approval.schema.json).
// The gateway and the treasury contract both require tool arguments to match it exactly.
type Approval struct {
	CaseID              string  `json:"case_id"`
	AmountUSD           float64 `json:"amount_usd"`
	RecipientCommitment string  `json:"recipient_commitment"`
	DecisionLeaf        string  `json:"decision_leaf"`
	Expires             string  `json:"expires"`
	Sig                 string  `json:"sig"`
}

// SigningBytes is JCS(approval without sig).
func (ap Approval) SigningBytes() ([]byte, error) {
	ap.Sig = ""
	raw, err := json.Marshal(ap)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	delete(m, "sig")
	return JCS(m)
}

func (ap *Approval) Sign(s *Signer) error {
	msg, err := ap.SigningBytes()
	if err != nil {
		return err
	}
	sig, err := s.SignE(msg)
	if err != nil {
		return fmt.Errorf("sign approval: %w", err)
	}
	ap.Sig = sig
	return nil
}

// Verify checks the signature by the rules service, the expiry and (when non-empty) the case.
func (ap Approval) Verify(rulesDID, caseID string, now time.Time) error {
	msg, err := ap.SigningBytes()
	if err != nil {
		return err
	}
	if err := VerifySig(rulesDID, ap.Sig, msg); err != nil {
		return fmt.Errorf("approval signature: %w", err)
	}
	if caseID != "" && ap.CaseID != caseID {
		return fmt.Errorf("approval is for a different case")
	}
	exp, err := time.Parse(time.RFC3339, ap.Expires)
	if err != nil || now.After(exp) {
		return fmt.Errorf("approval expired")
	}
	return nil
}

// Cents converts a dollar amount to integer cents without float drift.
func Cents(usd float64) int64 {
	if usd < 0 {
		return -int64(-usd*100 + 0.5)
	}
	return int64(usd*100 + 0.5)
}
