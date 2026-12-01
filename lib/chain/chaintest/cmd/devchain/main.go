// Command devchain is a DEVELOPMENT STAND-IN for a chain with a treasury on it, so the dashboard's treasury controls can be tried
// without spending testnet funds: a REST node (the fake from this package) that accepts transactions and keeps a small model of the
// treasury's admin state (pause, caps, rate, delays, reserve, ME ID policy, pending changes). It is not the contract: it applies each
// message's parameters but none of the contract's checks (no delays are enforced, no limits). Never use it as evidence about the real
// treasury; the contract's behaviour is tested on the real wasm VM in lib/chain/chainsim and on the testnet.
//
//	go run ./chain/chaintest/cmd/devchain -addr 127.0.0.1:1317 -admin-key-hex <64 hex>
//
// It prints the settings the API needs (ME_REST_URL, ME_TREASURY_CONTRACT and so on) when it is ready, and the treasury's admin is
// the account of the key you give it, which is the key the API must sign with (ME_TREASURY_ADMIN_KEY_HEX).
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

type state struct {
	mu  sync.Mutex
	cfg map[string]any
	bal string
}

func newState(admin string) *state {
	return &state{bal: "50000000", cfg: map[string]any{
		"denom": "umec", "delegations": "me1delegationsdevchain", "units_per_cent": "10000", "rules_pubkey": "", "admin": admin, "pausers": []string{},
		"reserve": nil, "delay_secs": 86400, "sweep_delay_secs": 259200, "global_cap_cents": nil, "global_window_secs": 0, "max_rate_change_bps": 2000,
		"require_me_id": false, "min_kyc": 1, "allowed_regions": []any{}, "paused": false,
		"pending_reserve": nil, "pending_delays": nil, "pending_me_id_policy": nil, "pending_rules_key": nil, "pending_sweep": nil,
		"pending_global_cap": nil, "pending_rate": nil, "pending_admin": nil,
	}}
}

// apply folds one execute message into the model.
func (s *state) apply(sender string, raw []byte) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || len(m) != 1 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, body := range m {
		var p map[string]any
		_ = json.Unmarshal(body, &p)
		set := func(pairs ...string) { // cfg[pairs[i]] = p[pairs[i+1]]
			for i := 0; i+1 < len(pairs); i += 2 {
				s.cfg[pairs[i]] = p[pairs[i+1]]
			}
		}
		switch name {
		case "pause":
			s.cfg["paused"] = true
		case "unpause":
			s.cfg["paused"] = false
		case "set_global_cap":
			set("global_cap_cents", "cap_cents", "global_window_secs", "window_secs")
		case "propose_global_cap":
			s.cfg["pending_global_cap"] = p
		case "apply_global_cap":
			if pc, ok := s.cfg["pending_global_cap"].(map[string]any); ok {
				s.cfg["global_cap_cents"], s.cfg["global_window_secs"] = pc["cap_cents"], pc["window_secs"]
			}
			s.cfg["pending_global_cap"] = nil
		case "cancel_global_cap":
			s.cfg["pending_global_cap"] = nil
		case "propose_rate":
			s.cfg["pending_rate"] = p
		case "apply_rate":
			if pr, ok := s.cfg["pending_rate"].(map[string]any); ok {
				s.cfg["units_per_cent"] = pr["units_per_cent"]
			}
			s.cfg["pending_rate"] = nil
		case "cancel_rate":
			s.cfg["pending_rate"] = nil
		case "propose_delays":
			s.cfg["pending_delays"] = p
		case "apply_delays":
			if pd, ok := s.cfg["pending_delays"].(map[string]any); ok {
				s.cfg["delay_secs"], s.cfg["sweep_delay_secs"] = pd["delay_secs"], pd["sweep_delay_secs"]
			}
			s.cfg["pending_delays"] = nil
		case "cancel_delays":
			s.cfg["pending_delays"] = nil
		case "propose_reserve":
			s.cfg["pending_reserve"] = p
		case "apply_reserve":
			if pr, ok := s.cfg["pending_reserve"].(map[string]any); ok {
				s.cfg["reserve"] = pr["address"]
			}
			s.cfg["pending_reserve"] = nil
		case "cancel_reserve":
			s.cfg["pending_reserve"] = nil
		case "propose_rules_key":
			s.cfg["pending_rules_key"] = p
		case "apply_rules_key", "cancel_rules_key":
			s.cfg["pending_rules_key"] = nil
		case "propose_sweep":
			s.cfg["pending_sweep"] = p
		case "execute_sweep", "cancel_sweep":
			s.cfg["pending_sweep"] = nil
		case "propose_me_id_policy":
			s.cfg["pending_me_id_policy"] = p
		case "apply_me_id_policy":
			if pp, ok := s.cfg["pending_me_id_policy"].(map[string]any); ok {
				s.cfg["require_me_id"], s.cfg["min_kyc"] = pp["require"], pp["min_kyc"]
				regions, _ := pp["allowed_regions"].([]any)
				if regions == nil {
					regions = []any{}
				}
				s.cfg["allowed_regions"] = regions
			}
			s.cfg["pending_me_id_policy"] = nil
		case "cancel_me_id_policy":
			s.cfg["pending_me_id_policy"] = nil
		case "update_pausers":
			cur, _ := s.cfg["pausers"].([]string)
			rm := map[string]bool{}
			for _, a := range asStrings(p["remove"]) {
				rm[a] = true
			}
			var out []string
			for _, a := range cur {
				if !rm[a] {
					out = append(out, a)
				}
			}
			s.cfg["pausers"] = append(out, asStrings(p["add"])...)
			if s.cfg["pausers"] == nil {
				s.cfg["pausers"] = []string{}
			}
		}
	}
}

func asStrings(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, e := range l {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func main() {
	addr := flag.String("addr", "127.0.0.1:1317", "listen address")
	keyHex := flag.String("admin-key-hex", "", "64 hex characters: the treasury's administrator (the key the API signs with)")
	flag.Parse()
	key, err := hex.DecodeString(strings.TrimSpace(*keyHex))
	if err != nil || len(key) != 32 {
		log.Fatal("-admin-key-hex must be 64 hex characters")
	}
	sgn, err := chain.LocalSigner(key)
	if err != nil {
		log.Fatal(err)
	}
	adminAddr, err := chain.AddressFromPubKey("me", sgn.PubKey())
	if err != nil {
		log.Fatal(err)
	}
	other, _ := chain.LocalSigner(bytes.Repeat([]byte{7}, 32))
	contract, _ := chain.AddressFromPubKey("me", other.PubKey())

	n := chaintest.NewListening(*addr, "devchain-1", "me", "umec", "10000", 600000)
	n.AddAccount(adminAddr, 1, 0)
	n.SetBalance(adminAddr, "umec", "200000000")
	st := newState(adminAddr)
	n.SetSmart(contract, func(q []byte) ([]byte, error) {
		st.mu.Lock()
		defer st.mu.Unlock()
		switch strings.TrimSpace(string(q)) {
		case `{"config":{}}`:
			return json.Marshal(st.cfg)
		case `{"balance":{}}`:
			return json.Marshal(map[string]string{"denom": "umec", "amount": st.bal})
		case `{"global_spent":{}}`:
			return []byte(`{"spent_cents":0}`), nil
		}
		return nil, fmt.Errorf("devchain does not model the query %s", q)
	})
	go func() {
		seen := 0
		for range time.Tick(100 * time.Millisecond) {
			txs := n.Submitted()
			for ; seen < len(txs); seen++ {
				if t := txs[seen]; t.Kind == "execute" && t.Contract == contract {
					st.apply(t.Sender, t.Msg)
					log.Printf("devchain: %s sent %s", t.Sender, string(t.Msg))
				}
			}
		}
	}()
	fmt.Printf("devchain (a development stand-in, NOT the treasury contract) is up. Give the API:\n  ME_REST_URL=http://%s\n  ME_CHAIN_ID=devchain-1\n  ME_BECH32_PREFIX=me\n  ME_FEE_DENOM=umec\n  ME_FEE_AMOUNT=10000\n  ME_GAS_LIMIT=600000\n  ME_TREASURY_CONTRACT=%s\n  ME_TREASURY_ADMIN_KEY_HEX=<the key you gave devchain>\nThe treasury's administrator is %s.\n", *addr, contract, adminAddr)
	select {} // the node serves from its own goroutines
}
