package chain

import (
	"errors"
	"fmt"
	"strings"
)

// ---- treasury settings that were fixed at instantiate (contracts/treasury, admin.rs) ----
//
// Every builder returns the one JSON object the contract's serde enum expects; the vectors in
// lib/testdata/chain-vectors.json pin them and the contracts' tests execute them verbatim.

// MigrateMsgBytes is the MigrateMsg of anchor, delegations and treasury. It is empty today.
func MigrateMsgBytes() []byte { return []byte(`{}`) }

// TreasuryUpdatePausersMsg is ExecuteMsg::UpdatePausers (admin, immediate: a pauser can only stop payments).
func TreasuryUpdatePausersMsg(add, remove []string) ([]byte, error) {
	return updateList("update_pausers", add, remove)
}

// ProposeReserveMsg is ExecuteMsg::ProposeReserve: the new sweep destination, effective after sweep_delay_secs.
func ProposeReserveMsg(address string) ([]byte, error) {
	if address == "" {
		return nil, errors.New("address is required")
	}
	return variant("propose_reserve", struct {
		Address string `json:"address"`
	}{address})
}

func ApplyReserveMsg() ([]byte, error)  { return unit("apply_reserve") }
func CancelReserveMsg() ([]byte, error) { return unit("cancel_reserve") }

// ProposeDelaysMsg is ExecuteMsg::ProposeDelays. A proposal that shortens either delay waits the
// current longer delay; one that only lengthens waits the current delay_secs.
func ProposeDelaysMsg(delaySecs, sweepDelaySecs uint64) ([]byte, error) {
	return variant("propose_delays", struct {
		DelaySecs      uint64 `json:"delay_secs"`
		SweepDelaySecs uint64 `json:"sweep_delay_secs"`
	}{delaySecs, sweepDelaySecs})
}

func ApplyDelaysMsg() ([]byte, error)  { return unit("apply_delays") }
func CancelDelaysMsg() ([]byte, error) { return unit("cancel_delays") }

// MaxKYC is KYC_LEVEL_FIVE, the highest level the ME Hub's did.proto defines.
const MaxKYC = 5

// ProposeMeIDPolicyMsg is ExecuteMsg::ProposeMeIdPolicy: whether Pay requires the recipient's ME ID
// (an ACTIVE DID at KYC level minKYC or above), effective after delay_secs.
func ProposeMeIDPolicyMsg(require bool, minKYC uint8) ([]byte, error) {
	if minKYC > MaxKYC {
		return nil, fmt.Errorf("min_kyc must be 0 to %d", MaxKYC)
	}
	return variant("propose_me_id_policy", struct {
		Require bool  `json:"require"`
		MinKYC  uint8 `json:"min_kyc"`
	}{require, minKYC})
}

// MaxRegions is the most regions a policy may list (the contract refuses more).
const MaxRegions = 16

// ProposeMeIDPolicyRegionsMsg is ProposeMeIDPolicyMsg plus a list of Hub region ids: Pay then
// refuses a recipient whose ME ID belongs to any other region. The ids are lower case, 1 to 64 of
// a-z 0-9 _ -, with no duplicates (the contract refuses anything else; this says so earlier). An
// empty list leaves the field out, so the message is what a contract without regions understands;
// note that proposing with no list CLEARS any list the treasury has now.
func ProposeMeIDPolicyRegionsMsg(require bool, minKYC uint8, regions []string) ([]byte, error) {
	if minKYC > MaxKYC {
		return nil, fmt.Errorf("min_kyc must be 0 to %d", MaxKYC)
	}
	if len(regions) > MaxRegions {
		return nil, fmt.Errorf("at most %d regions", MaxRegions)
	}
	seen := map[string]bool{}
	for _, r := range regions {
		if r == "" || len(r) > 64 {
			return nil, fmt.Errorf("region %q must be 1 to 64 characters of a-z, 0-9, _ or -", r)
		}
		for _, c := range r {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
				return nil, fmt.Errorf("region %q must be 1 to 64 characters of a-z, 0-9, _ or -", r)
			}
		}
		if seen[r] {
			return nil, fmt.Errorf("region %q is listed twice", r)
		}
		seen[r] = true
	}
	return variant("propose_me_id_policy", struct {
		Require bool     `json:"require"`
		MinKYC  uint8    `json:"min_kyc"`
		Regions []string `json:"allowed_regions,omitempty"`
	}{require, minKYC, regions})
}

// ParseRegions reads a comma-separated region list as typed by a person: spaces around entries are
// ignored, an empty string is no list, an empty entry is an error.
func ParseRegions(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var out []string
	for _, r := range strings.Split(s, ",") {
		r = strings.TrimSpace(r)
		if r == "" {
			return nil, errors.New("the region list has an empty entry")
		}
		out = append(out, r)
	}
	return out, nil
}

func ApplyMeIDPolicyMsg() ([]byte, error)  { return unit("apply_me_id_policy") }
func CancelMeIDPolicyMsg() ([]byte, error) { return unit("cancel_me_id_policy") }
