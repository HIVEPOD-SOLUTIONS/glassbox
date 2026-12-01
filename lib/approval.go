package lib

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	// ChainID and Treasury are the signing domain: the chain and the treasury contract this approval
	// is for. The treasury contract reads both from its own environment and signs them into the bytes
	// it checks, so an approval for one treasury or chain fails on any other, even one sharing the rules
	// key. Empty means a deployment with no chain (the simulated rail): such an approval is refused on
	// chain.
	ChainID  string `json:"chain_id,omitempty"`
	Treasury string `json:"treasury,omitempty"`
	Sig      string `json:"sig"`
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

// MaxUSD is the largest dollar amount the system accepts anywhere an amount comes from a person or
// a caller. It is far above any real payout or cap and far below where float64 stops being exact to
// the cent (about 9e13) and int64 cents overflow.
const MaxUSD = 1e9

// WholeCents converts an amount that arrives from outside (a donation, an appeal outcome, a cap) to
// cents, and refuses anything that is not exactly a whole number of cents between one cent and
// MaxUSD: NaN, infinity, zero, negatives, huge values and fractions of a cent. Cents rounds such
// values to something else (0.285 to 28, 100.005 to 10001) and wraps for huge ones, so every place
// an amount enters the system must pass through here first.
func WholeCents(usd float64) (int64, error) {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0.01-1e-9 || usd > MaxUSD {
		return 0, fmt.Errorf("an amount must be between $0.01 and $%.0f", MaxUSD)
	}
	c := math.Round(usd * 100)
	if math.Abs(usd*100-c) > 1e-6 {
		return 0, errors.New("an amount must be a whole number of cents")
	}
	return int64(c), nil
}

// Cents converts a dollar amount to integer cents without float drift. It is only right for an
// amount already known to be whole cents and in range (see WholeCents): it rounds fractions of a
// cent and wraps for huge values.
func Cents(usd float64) int64 {
	if usd < 0 {
		return -int64(-usd*100 + 0.5)
	}
	return int64(usd*100 + 0.5)
}
