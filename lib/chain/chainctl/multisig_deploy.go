package chainctl

import (
	"errors"
	"fmt"

	"glassbox/lib/chain"
)

// MultisigMember is one voter of the admin multisig and its weight.
type MultisigMember struct {
	Address string `json:"address"`
	Weight  uint64 `json:"weight"`
}

// MultisigConfig is deploy.json's optional "multisig" section: a fixed-membership multisig
// (contracts/multisig) that holds the admin authority. Nothing here has a default: membership,
// weights, threshold and voting period are all written down by the owner.
type MultisigConfig struct {
	Members []MultisigMember `json:"members"`
	// Threshold is the total voting weight that must vote yes for a proposal to pass.
	Threshold uint64 `json:"threshold"`
	// VotingPeriodSecs is how long a proposal stays open; one that has not reached the threshold by then can only be closed.
	VotingPeriodSecs uint64 `json:"voting_period_secs"`
	// AllowLowThreshold acknowledges a threshold of half the total weight or less, with which two
	// disjoint groups of members could each pass proposals. Without it such a threshold is refused.
	AllowLowThreshold bool `json:"allow_low_threshold,omitempty"`
}

func (m *MultisigConfig) total() uint64 {
	var t uint64
	for _, v := range m.Members {
		t += v.Weight
	}
	return t
}

func (m *MultisigConfig) describe() string {
	return fmt.Sprintf("%d-of-%d (weight %d of %d)", m.Threshold, len(m.Members), m.Threshold, m.total())
}

// multisigLockWarning is printed in the deployment plan: membership and code are fixed at deployment.
const multisigLockWarning = "the multisig's membership is fixed and its code is not migratable: if enough member keys are lost that the threshold can no longer be met, the treasury is locked for good (no unpause, no sweep, no migrate)"

func (m *MultisigConfig) initMsg() ([]byte, error) {
	voters := make([]chain.MultisigVoter, len(m.Members))
	for i, v := range m.Members {
		voters[i] = chain.MultisigVoter{Addr: v.Address, Weight: v.Weight}
	}
	return chain.MultisigInstantiateMsg(voters, m.Threshold, m.VotingPeriodSecs)
}

// checkMultisig validates the section and refuses settings that the multisig would override.
func (cfg DeployConfig) checkMultisig(prefix string) error {
	m := cfg.Multisig
	if m == nil {
		return nil
	}
	if cfg.Admin != "" || cfg.Anchor.Admin != "" || cfg.Treasury.Admin != "" {
		return errors.New("config: admin, anchor.admin and treasury.admin are set by the multisig section (its address is used); remove them")
	}
	if len(m.Members) == 0 {
		return errors.New("config: multisig.members needs at least one member")
	}
	seen := map[string]bool{}
	var total uint64
	for _, v := range m.Members {
		if err := checkAddress(v.Address, prefix); err != nil {
			return fmt.Errorf("config: multisig member %q: %w", v.Address, err)
		}
		if v.Weight == 0 {
			return fmt.Errorf("config: multisig member %s has weight zero", v.Address)
		}
		if seen[v.Address] {
			return fmt.Errorf("config: multisig member %s is listed twice", v.Address)
		}
		seen[v.Address] = true
		if total+v.Weight < total {
			return errors.New("config: multisig weights overflow")
		}
		total += v.Weight
	}
	if m.Threshold == 0 || m.Threshold > total {
		return fmt.Errorf("config: multisig.threshold %d must be between 1 and the total weight %d", m.Threshold, total)
	}
	if m.Threshold <= total-m.Threshold && !m.AllowLowThreshold { // 2*threshold <= total, without overflow
		return fmt.Errorf("config: multisig.threshold %d is half the total weight %d or less, so two disjoint groups of members could each pass proposals: raise it above %d, or set multisig.allow_low_threshold=true to deploy anyway", m.Threshold, total, total/2)
	}
	if m.VotingPeriodSecs == 0 {
		return errors.New("config: multisig.voting_period_secs must be above zero")
	}
	return nil
}

// placeholderMultisig is a valid address standing in for the multisig's own, which exists only after it is instantiated.
func (cfg DeployConfig) placeholderMultisig() string {
	if cfg.Multisig == nil || len(cfg.Multisig.Members) == 0 {
		return ""
	}
	return cfg.Multisig.Members[0].Address
}

// withMultisig returns the config with the multisig's address filled in as the admin of everything:
// the CosmWasm migrate admin, the treasury and anchor admins, and a delegations admin (listed
// delegations admins are kept alongside it). Without a multisig section it returns cfg unchanged.
func (cfg DeployConfig) withMultisig(addr string) DeployConfig {
	if cfg.Multisig == nil || addr == "" {
		return cfg
	}
	cfg.Admin, cfg.Anchor.Admin, cfg.Treasury.Admin = addr, addr, addr
	cfg.Delegations.Admins = append([]string{addr}, cfg.Delegations.Admins...)
	return cfg
}
