package chain

import (
	"errors"
	"fmt"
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

func ApplyMeIDPolicyMsg() ([]byte, error)  { return unit("apply_me_id_policy") }
func CancelMeIDPolicyMsg() ([]byte, error) { return unit("cancel_me_id_policy") }
