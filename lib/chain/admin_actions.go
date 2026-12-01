package chain

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"

	"glassbox/lib"
)

// A TreasuryAction is one thing a charity administrator can ask of the treasury contract's admin controls, described
// well enough for a form (the web app renders it generically) and with the builder that turns validated parameters
// into the exact contract message. The catalog is the whole set the API will send: nothing outside it can be requested.
//
// Immediate marks the actions that can only make the treasury safer or undo a pending change (pause, cancel-*, tightening
// the global cap). One administrator may send those alone. Every other action loosens something or changes who or how the
// treasury pays, so it needs a second administrator to approve it before anything is sent.
type TreasuryAction struct {
	Name        string
	Label       string
	Description string
	Timing      string // what happens on chain after it is sent
	Params      []ActionParam
	Immediate   bool
	Build       func(p map[string]any, bech32Prefix string) ([]byte, error)
}

// ActionParam describes one form field. Kind is one of "text", "uint", "bool", "address", "addresses", "pubkey".
type ActionParam struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Help  string `json:"help,omitempty"`
}

// FindTreasuryAction returns the catalog entry named name.
func FindTreasuryAction(name string) (TreasuryAction, bool) {
	for _, a := range TreasuryActions() {
		if a.Name == name {
			return a, true
		}
	}
	return TreasuryAction{}, false
}

func none(f func() ([]byte, error)) func(map[string]any, string) ([]byte, error) {
	return func(p map[string]any, _ string) ([]byte, error) {
		if len(p) != 0 {
			return nil, errors.New("this action takes no parameters")
		}
		return f()
	}
}

// TreasuryActions is the catalog, in the order a form should list it.
func TreasuryActions() []TreasuryAction {
	capParams := []ActionParam{
		{"cap_cents", "Cap (US cents)", "uint", "Total payable per window across every delegation. 100 cents is 1 dollar."},
		{"window_secs", "Window (seconds)", "uint", "Length of the rolling window. 86400 is one day."},
	}
	capBuild := func(f func(c, w uint64) ([]byte, error)) func(map[string]any, string) ([]byte, error) {
		return func(p map[string]any, _ string) ([]byte, error) {
			if err := only(p, "cap_cents", "window_secs"); err != nil {
				return nil, err
			}
			c, err := uintParam(p, "cap_cents")
			if err != nil {
				return nil, err
			}
			w, err := uintParam(p, "window_secs")
			if err != nil {
				return nil, err
			}
			return f(c, w)
		}
	}
	return []TreasuryAction{
		{Name: "pause", Label: "Pause payouts", Immediate: true,
			Description: "Stops every payout from the treasury at once. Deposits and queries keep working.",
			Timing:      "Takes effect immediately.", Build: none(TreasuryPauseMsg)},
		{Name: "unpause", Label: "Resume payouts",
			Description: "Lets the treasury pay again after a pause.", Timing: "Takes effect immediately once approved.", Build: none(TreasuryUnpauseMsg)},

		{Name: "set-global-cap", Label: "Tighten the global cap", Immediate: true, Params: capParams,
			Description: "Lowers (or first sets) the most the treasury may pay out in total over a window. The contract refuses a change that loosens it: use the propose route for that.",
			Timing:      "Takes effect immediately.", Build: capBuild(SetGlobalCapMsg)},
		{Name: "propose-global-cap", Label: "Propose a global cap change", Params: capParams,
			Description: "Any change to the global cap, including raising it. It waits the treasury's delay before it can be applied.",
			Timing:      "Applies after the delay, by 'Apply global cap'.", Build: capBuild(ProposeGlobalCapMsg)},
		{Name: "apply-global-cap", Label: "Apply the pending global cap", Description: "Puts a proposed global cap into force once its delay has passed.",
			Timing: "Fails on chain until the delay has passed.", Build: none(ApplyGlobalCapMsg)},
		{Name: "cancel-global-cap", Label: "Cancel the pending global cap", Immediate: true, Description: "Drops a proposed global cap change.",
			Timing: "Takes effect immediately.", Build: none(CancelGlobalCapMsg)},

		{Name: "propose-rate", Label: "Propose a payout rate change",
			Params:      []ActionParam{{"units_per_cent", "Units per cent", "uint", "How many base units (for example umec) one US cent pays out. The contract limits how far one change may move it."}},
			Description: "Changes how much one US cent pays. It waits the treasury's delay.", Timing: "Applies after the delay, by 'Apply rate'.",
			Build: func(p map[string]any, _ string) ([]byte, error) {
				if err := only(p, "units_per_cent"); err != nil {
					return nil, err
				}
				u, err := uintStringParam(p, "units_per_cent")
				if err != nil {
					return nil, err
				}
				return ProposeRateMsg(u)
			}},
		{Name: "apply-rate", Label: "Apply the pending rate", Description: "Puts a proposed rate into force once its delay has passed.", Timing: "Fails on chain until the delay has passed.", Build: none(ApplyRateMsg)},
		{Name: "cancel-rate", Label: "Cancel the pending rate", Immediate: true, Description: "Drops a proposed rate change.", Timing: "Takes effect immediately.", Build: none(CancelRateMsg)},

		{Name: "propose-rules-key", Label: "Propose a new rules key",
			Params:      []ActionParam{{"pubkey", "New rules public key", "pubkey", "A did:key, 64 hex characters or base64 of the 32-byte ed25519 key the rules service will sign approvals with."}},
			Description: "Rotates the key that signs payout approvals. Until it is applied the old key still works; from the moment it is applied approvals signed by the old key are refused.",
			Timing:      "Applies after the delay, by 'Apply rules key'.",
			Build: func(p map[string]any, _ string) ([]byte, error) {
				if err := only(p, "pubkey"); err != nil {
					return nil, err
				}
				s, err := stringParam(p, "pubkey")
				if err != nil {
					return nil, err
				}
				pk, err := ParsePubkey(s)
				if err != nil {
					return nil, fmt.Errorf("pubkey: %w", err)
				}
				return ProposeRulesKeyMsg(pk)
			}},
		{Name: "apply-rules-key", Label: "Apply the pending rules key", Description: "Puts the proposed rules key into force once its delay has passed.", Timing: "Fails on chain until the delay has passed.", Build: none(ApplyRulesKeyMsg)},
		{Name: "cancel-rules-key", Label: "Cancel the pending rules key", Immediate: true, Description: "Abandons a proposed rules-key change.", Timing: "Takes effect immediately.", Build: none(CancelRulesKeyMsg)},

		{Name: "propose-delays", Label: "Propose new delays",
			Params: []ActionParam{
				{"delay_secs", "Delay for settings changes (seconds)", "uint", "How long a proposed cap, rate, key or policy change waits before it can be applied."},
				{"sweep_delay_secs", "Delay for sweeps and reserve changes (seconds)", "uint", "How long a proposed sweep or reserve change waits."},
			},
			Description: "Changes the waiting periods themselves. A proposal that shortens a delay waits the current longer one.", Timing: "Applies after the current delay, by 'Apply delays'.",
			Build: func(p map[string]any, _ string) ([]byte, error) {
				if err := only(p, "delay_secs", "sweep_delay_secs"); err != nil {
					return nil, err
				}
				d, err := uintParam(p, "delay_secs")
				if err != nil {
					return nil, err
				}
				s, err := uintParam(p, "sweep_delay_secs")
				if err != nil {
					return nil, err
				}
				return ProposeDelaysMsg(d, s)
			}},
		{Name: "apply-delays", Label: "Apply the pending delays", Description: "Puts proposed delays into force once they have waited.", Timing: "Fails on chain until the wait has passed.", Build: none(ApplyDelaysMsg)},
		{Name: "cancel-delays", Label: "Cancel the pending delays", Immediate: true, Description: "Drops a proposed delay change.", Timing: "Takes effect immediately.", Build: none(CancelDelaysMsg)},

		{Name: "update-pausers", Label: "Change who can pause",
			Params: []ActionParam{
				{"add", "Add (addresses)", "addresses", "Chain addresses that may pause payouts. A pauser can only stop payments, never resume or change anything."},
				{"remove", "Remove (addresses)", "addresses", ""},
			},
			Description: "Adds or removes accounts that can pause the treasury.", Timing: "Takes effect immediately once approved.",
			Build: func(p map[string]any, prefix string) ([]byte, error) {
				if err := only(p, "add", "remove"); err != nil {
					return nil, err
				}
				add, err := addressesParam(p, "add", prefix)
				if err != nil {
					return nil, err
				}
				rem, err := addressesParam(p, "remove", prefix)
				if err != nil {
					return nil, err
				}
				if len(add)+len(rem) == 0 {
					return nil, errors.New("give at least one address to add or remove")
				}
				return TreasuryUpdatePausersMsg(add, rem)
			}},

		{Name: "propose-reserve", Label: "Propose a new reserve address",
			Params:      []ActionParam{{"address", "Reserve address", "address", "The only account a sweep may pay. Set it to an account the charity controls."}},
			Description: "Changes the one destination a sweep can pay. It waits the sweep delay.", Timing: "Applies after the sweep delay, by 'Apply reserve'.",
			Build: func(p map[string]any, prefix string) ([]byte, error) {
				if err := only(p, "address"); err != nil {
					return nil, err
				}
				a, err := addressParam(p, "address", prefix)
				if err != nil {
					return nil, err
				}
				return ProposeReserveMsg(a)
			}},
		{Name: "apply-reserve", Label: "Apply the pending reserve", Description: "Puts the proposed reserve address into force once its delay has passed.", Timing: "Fails on chain until the delay has passed.", Build: none(ApplyReserveMsg)},
		{Name: "cancel-reserve", Label: "Cancel the pending reserve", Immediate: true, Description: "Drops a proposed reserve change.", Timing: "Takes effect immediately.", Build: none(CancelReserveMsg)},

		{Name: "propose-sweep", Label: "Propose a sweep to the reserve",
			Params:      []ActionParam{{"amount", "Amount (base units)", "uint", "For example umec. Sent to the reserve address only."}},
			Description: "Moves treasury funds to the fixed reserve address. It waits the sweep delay and can be cancelled.", Timing: "Executes after the sweep delay, by 'Execute sweep'.",
			Build: func(p map[string]any, _ string) ([]byte, error) {
				if err := only(p, "amount"); err != nil {
					return nil, err
				}
				a, err := uintStringParam(p, "amount")
				if err != nil {
					return nil, err
				}
				return ProposeSweepMsg(a)
			}},
		{Name: "execute-sweep", Label: "Execute the pending sweep", Description: "Sends the proposed amount to the reserve once its delay has passed.", Timing: "Fails on chain until the delay has passed.", Build: none(ExecuteSweepMsg)},
		{Name: "cancel-sweep", Label: "Cancel the pending sweep", Immediate: true, Description: "Drops a proposed sweep.", Timing: "Takes effect immediately.", Build: none(CancelSweepMsg)},

		{Name: "propose-me-id-policy", Label: "Propose the ME ID policy",
			Params: []ActionParam{
				{"require", "Require an ME ID", "bool", "When on, the treasury refuses to pay an address with no active ME ID."},
				{"min_kyc", "Minimum KYC level (0 to 5)", "uint", "0 is none; 5 is the highest."},
				{"regions", "Allowed ME regions (optional)", "text", "Comma-separated Hub region ids, e.g. me_earth,kenya. Empty means any region, and clears the list the treasury has now."},
			},
			Description: "Changes whether recipients need an ME ID on chain and at what KYC level. It waits the treasury's delay.", Timing: "Applies after the delay, by 'Apply ME ID policy'.",
			Build: func(p map[string]any, _ string) ([]byte, error) {
				if err := only(p, "require", "min_kyc", "regions"); err != nil {
					return nil, err
				}
				var regions []string
				if _, given := p["regions"]; given {
					raw, err := stringParam(p, "regions")
					if err != nil {
						return nil, err
					}
					if regions, err = ParseRegions(raw); err != nil {
						return nil, err
					}
				}
				req, err := boolParam(p, "require")
				if err != nil {
					return nil, err
				}
				k, err := uintParam(p, "min_kyc")
				if err != nil {
					return nil, err
				}
				if k > 5 {
					return nil, errors.New("min_kyc must be between 0 and 5")
				}
				return ProposeMeIDPolicyRegionsMsg(req, uint8(k), regions)
			}},
		{Name: "apply-me-id-policy", Label: "Apply the pending ME ID policy", Description: "Puts the proposed policy into force once its delay has passed.", Timing: "Fails on chain until the delay has passed.", Build: none(ApplyMeIDPolicyMsg)},
		{Name: "cancel-me-id-policy", Label: "Cancel the pending ME ID policy", Immediate: true, Description: "Drops a proposed policy change.", Timing: "Takes effect immediately.", Build: none(CancelMeIDPolicyMsg)},
	}
}

// ParsePubkey reads an ed25519 public key written as a did:key, 64 hex characters or standard base64.
func ParsePubkey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "did:key:") {
		return lib.PubFromDID(s)
	}
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil {
			return b, nil
		}
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("must be a 32-byte ed25519 key as 64 hex characters, standard base64, or a did:key")
	}
	return b, nil
}

// only refuses parameters the action does not define, so a typo cannot silently send a different message.
func only(p map[string]any, names ...string) error {
	ok := map[string]bool{}
	for _, n := range names {
		ok[n] = true
	}
	for k := range p {
		if !ok[k] {
			return fmt.Errorf("unknown parameter %q", k)
		}
	}
	return nil
}

func stringParam(p map[string]any, name string) (string, error) {
	v, ok := p[name]
	if !ok {
		return "", fmt.Errorf("%s is required", name)
	}
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must be a non-empty string", name)
	}
	return strings.TrimSpace(s), nil
}

// uintParam accepts a JSON number or a string of digits, and refuses fractions, signs and anything above 2^53 (a JSON number
// above that has already lost precision on its way here).
func uintParam(p map[string]any, name string) (uint64, error) {
	v, ok := p[name]
	if !ok {
		return 0, fmt.Errorf("%s is required", name)
	}
	switch x := v.(type) {
	case float64:
		if x < 0 || x != math.Trunc(x) || x > 1<<53 {
			return 0, fmt.Errorf("%s must be a whole number of at most 2^53", name)
		}
		return uint64(x), nil
	case string:
		if !isAllDigits(x) || len(x) > 18 {
			return 0, fmt.Errorf("%s must be a whole number", name)
		}
		var n uint64
		for _, c := range x {
			n = n*10 + uint64(c-'0')
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s must be a whole number", name)
}

// uintStringParam is for amounts the contract takes as a decimal string (they may not fit in 64 bits).
func uintStringParam(p map[string]any, name string) (string, error) {
	v, ok := p[name]
	if !ok {
		return "", fmt.Errorf("%s is required", name)
	}
	switch x := v.(type) {
	case float64:
		n, err := uintParam(p, name)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%d", n), nil
	case string:
		if !isAllDigits(x) || (len(x) > 1 && x[0] == '0') || x == "0" {
			return "", fmt.Errorf("%s must be a positive whole number with no leading zero", name)
		}
		return x, nil
	}
	return "", fmt.Errorf("%s must be a whole number", name)
}

func boolParam(p map[string]any, name string) (bool, error) {
	v, ok := p[name]
	if !ok {
		return false, fmt.Errorf("%s is required", name)
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return b, nil
}

func addressParam(p map[string]any, name, prefix string) (string, error) {
	s, err := stringParam(p, name)
	if err != nil {
		return "", err
	}
	if err := CheckBech32(s, prefix); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return s, nil
}

func addressesParam(p map[string]any, name, prefix string) ([]string, error) {
	v, ok := p[name]
	if !ok || v == nil {
		return nil, nil
	}
	var raw []string
	switch x := v.(type) {
	case string:
		for _, s := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
			raw = append(raw, s)
		}
	case []any:
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("%s must be a list of addresses", name)
			}
			raw = append(raw, strings.TrimSpace(s))
		}
	default:
		return nil, fmt.Errorf("%s must be a list of addresses", name)
	}
	for _, a := range raw {
		if err := CheckBech32(a, prefix); err != nil {
			return nil, fmt.Errorf("%s: address %q: %w", name, a, err)
		}
	}
	return raw, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
