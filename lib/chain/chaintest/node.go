// Package chaintest is an in-process fake Cosmos REST node for tests. On broadcast it decodes the
// transaction with its own protobuf reader and checks everything a real node would: the signature
// over the SignDoc with the public key inside the tx, chain id, account number, sequence, fee, gas,
// the Any type URLs and that the sender is the address derived from the key. Anything wrong is
// rejected with a non-zero code and recorded in Violations.
//
// It is NOT proof the wire format is right (the reader shares its author with the writer); the
// separate lib/chain/interop module checks against the official Cosmos SDK types.
package chaintest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"glassbox/lib/chain"
)

type Account struct{ Number, Sequence uint64 }

// Tx is an accepted transaction as decoded by the node.
type Tx struct {
	Hash          string
	Sender        string
	Kind          string       // "execute", "store_code", "instantiate", "migrate", "send", "update_admin", "grant_fee" or "revoke_fee"
	Expires       int64        // grant_fee: the expiry, unix seconds
	To            string       // send: the recipient
	Amount        []chain.Coin // send: what was transferred
	Contract      string       // execute: the contract; instantiate: the new contract's address
	Msg           []byte
	WasmSHA256    string // store_code
	WasmSize      int
	CodeID        uint64 // instantiate: the code instantiated; store_code: the id assigned
	Label, Admin  string // instantiate
	Funds         []chain.Coin
	AccountNumber uint64
	Sequence      uint64
	GasLimit      uint64
	Fee           []chain.Coin
	PubKey        []byte
}

type event struct {
	Type       string      `json:"type"`
	Attributes []attribute `json:"attributes"`
}
type attribute struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Event and Attribute are the event shapes the node serves, for ExtraEvents.
type (
	Event     = event
	Attribute = attribute
)

// Node is the fake. Set the exported fields before use; they are read under the lock.
type Node struct {
	*httptest.Server
	ChainID             string
	Prefix              string
	FeeDenom, FeeAmount string
	GasLimit            uint64

	mu            sync.Mutex
	Accounts      map[string]*Account
	BroadcastCode uint32 // non-zero: reject broadcast with this code
	BroadcastLog  string
	DeliverCode   uint32 // non-zero: included, but failed in the block
	DeliverLog    string
	NeverInclude  bool
	PollsBefore   int // tx lookups answered "not found" before inclusion
	Txs           []Tx
	Violations    []string
	pending       map[string]*pendingTx

	// Chain facts served to read-only queries.
	NodeNetwork     string // node_info network; defaults to ChainID
	TxSizeCost      string // gas per transaction byte, "" = 10 (the SDK default)
	MinGasPrice     string // decimal in FeeDenom, "" for none; broadcasts below it are refused
	UploadAccess    string // code_upload_access permission, default "Everybody"
	UploadAddresses []string
	Balances        map[string]string // "<addr>/<denom>" -> amount
	SimulateGas     uint64            // gas_used reported by simulate
	limits          map[string]limit
	codes           map[uint64]codeInfo
	contracts       map[string]uint64 // address -> code id
	smart           map[string]func(query []byte) ([]byte, error)
	infos           map[string]ContractInfoFact
	Queries         []string             // smart queries received, "<contract> <json>"
	OnAccept        func(n *Node, tx Tx) // called under the lock after a transaction is accepted
	// OldTreasury emulates a treasury instance deployed before Pay put case_id in the `wasm` event:
	// only the hyphenated glassbox_payout event is emitted.
	OldTreasury bool
	// QuotedSearch makes the node behave like the ME Hub's: a tx-search value must be single-quoted, and the bare form is refused with
	// a parse error (vanilla SDK 0.47, the default here, wants the bare form and refuses the quoted one).
	QuotedSearch bool
	// CodeListStatus, when non-zero, makes GET /cosmwasm/wasm/v1/code (the code list) fail with this HTTP status.
	CodeListStatus int
	// Searches records the `events` parameter of every tx search received.
	Searches []string
	// ExtraEvents, when set, adds events to every accepted execute transaction (for example a
	// contract's wasm-glassbox_admin event). It is called under the lock.
	ExtraEvents func(tx Tx) []Event
}

var eventRegex = regexp.MustCompile(`^[a-zA-Z_]+\.[a-zA-Z_]+[<>]?=\S+$`)

type limit struct {
	gas uint64
	fee string
}

type codeInfo struct {
	sha  string
	size int
}

type pendingTx struct {
	tx    Tx
	polls int
}

// New starts a node expecting the given chain parameters.
func New(chainID, prefix, feeDenom, feeAmount string, gas uint64) *Node {
	return newNode("", chainID, prefix, feeDenom, feeAmount, gas)
}

// NewListening is New on a fixed address (for the devchain command), instead of a random local port.
func NewListening(addr, chainID, prefix, feeDenom, feeAmount string, gas uint64) *Node {
	return newNode(addr, chainID, prefix, feeDenom, feeAmount, gas)
}

func newNode(addr, chainID, prefix, feeDenom, feeAmount string, gas uint64) *Node {
	n := &Node{ChainID: chainID, Prefix: prefix, FeeDenom: feeDenom, FeeAmount: feeAmount, GasLimit: gas,
		Accounts: map[string]*Account{}, pending: map[string]*pendingTx{},
		UploadAccess: "Everybody", Balances: map[string]string{}, limits: map[string]limit{}, codes: map[uint64]codeInfo{},
		contracts: map[string]uint64{}, smart: map[string]func([]byte) ([]byte, error){}, infos: map[string]ContractInfoFact{}}
	if addr == "" {
		n.Server = httptest.NewServer(http.HandlerFunc(n.serve))
	} else {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			panic(err)
		}
		n.Server = httptest.NewUnstartedServer(http.HandlerFunc(n.serve))
		n.Server.Listener.Close()
		n.Server.Listener = l
		n.Server.Start()
	}
	return n
}

// AddAccount registers address as existing on chain.
func (n *Node) AddAccount(addr string, number, sequence uint64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.Accounts[addr] = &Account{number, sequence}
}

// SetLimits makes the node expect gas and fee for one kind of message ("store_code",
// "instantiate" or "execute") instead of the constructor's.
func (n *Node) SetLimits(kind string, gas uint64, fee string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.limits[kind] = limit{gas, fee}
}

// SetBalance sets what the bank balance query returns.
func (n *Node) SetBalance(addr, denom, amount string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.Balances[addr+"/"+denom] = amount
}

// SetSmart installs the answer to smart queries for a contract. The handler gets the query JSON.
// ContractInfoFact is what the node reports for a contract's info.
type ContractInfoFact struct {
	CodeID                uint64
	Creator, Admin, Label string
}

// SetContractInfo makes GET /cosmwasm/wasm/v1/contract/<address> answer with this info.
func (n *Node) SetContractInfo(address string, f ContractInfoFact) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.infos[address] = f
}

// SetCode makes the node store a code with this id and wasm sha256 (hex), as if it had been uploaded.
func (n *Node) SetCode(id uint64, sha256Hex string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.codes[id] = codeInfo{sha: sha256Hex}
}

// SetSmart makes the node answer smart queries to contract with h.
func (n *Node) SetSmart(contract string, h func(query []byte) ([]byte, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.smart[contract] = h
}

// SetMinGasPrice, SetUpload and SetSimulateGas change the facts the read-only endpoints report.
func (n *Node) SetTxSizeCost(c string)  { n.mu.Lock(); n.TxSizeCost = c; n.mu.Unlock() }
func (n *Node) SetMinGasPrice(p string) { n.mu.Lock(); n.MinGasPrice = p; n.mu.Unlock() }
func (n *Node) SetUpload(permission string, addrs ...string) {
	n.mu.Lock()
	n.UploadAccess, n.UploadAddresses = permission, addrs
	n.mu.Unlock()
}
func (n *Node) SetQuotedSearch(b bool)  { n.mu.Lock(); n.QuotedSearch = b; n.mu.Unlock() }
func (n *Node) SetSimulateGas(g uint64) { n.mu.Lock(); n.SimulateGas = g; n.mu.Unlock() }

// SmartQueries returns the smart queries received so far.
func (n *Node) SmartQueries() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.Queries...)
}

// Submitted returns the accepted transactions.
func (n *Node) Submitted() []Tx {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Tx(nil), n.Txs...)
}

// SearchLog returns the event queries the tx search received, in order.
func (n *Node) SearchLog() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.Searches...)
}

// Problems returns every verification failure the node saw.
func (n *Node) Problems() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.Violations...)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (n *Node) serve(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/cosmos/auth/v1beta1/accounts/"):
		addr := strings.TrimPrefix(r.URL.Path, "/cosmos/auth/v1beta1/accounts/")
		a, ok := n.Accounts[addr]
		if !ok {
			writeJSON(w, 404, map[string]any{"code": 5, "message": "rpc error: code = NotFound desc = account " + addr + " not found", "details": []any{}})
			return
		}
		writeJSON(w, 200, map[string]any{"account": map[string]any{
			"@type": "/cosmos.auth.v1beta1.BaseAccount", "address": addr, "pub_key": nil,
			"account_number": strconv.FormatUint(a.Number, 10), "sequence": strconv.FormatUint(a.Sequence, 10)}})
	case r.Method == http.MethodPost && r.URL.Path == "/cosmos/tx/v1beta1/txs":
		n.broadcast(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/cosmos/tx/v1beta1/simulate":
		n.simulate(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/cosmos/tx/v1beta1/txs":
		n.search(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/cosmos/base/tendermint/v1beta1/node_info":
		net := n.NodeNetwork
		if net == "" {
			net = n.ChainID
		}
		writeJSON(w, 200, map[string]any{"default_node_info": map[string]any{"network": net}, "application_version": map[string]any{"name": "fake", "version": "v0.0.0"}})
	case r.Method == http.MethodGet && r.URL.Path == "/cosmos/auth/v1beta1/params":
		cost := n.TxSizeCost
		if cost == "" {
			cost = "10"
		}
		writeJSON(w, 200, map[string]any{"params": map[string]any{"tx_size_cost_per_byte": cost, "tx_sig_limit": "7"}})
	case r.Method == http.MethodGet && r.URL.Path == "/cosmos/base/node/v1beta1/config":
		p := ""
		if n.MinGasPrice != "" {
			p = n.MinGasPrice + n.FeeDenom
		}
		writeJSON(w, 200, map[string]any{"minimum_gas_price": p, "pruning_keep_recent": "0"})
	case r.Method == http.MethodGet && r.URL.Path == "/cosmwasm/wasm/v1/codes/params":
		writeJSON(w, 200, map[string]any{"params": map[string]any{
			"code_upload_access":             map[string]any{"permission": n.UploadAccess, "addresses": append([]string{}, n.UploadAddresses...)},
			"instantiate_default_permission": "Everybody"}})
	case r.Method == http.MethodGet && r.URL.Path == "/cosmwasm/wasm/v1/code":
		n.codeList(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/cosmos/bank/v1beta1/balances/") && strings.HasSuffix(r.URL.Path, "/by_denom"):
		addr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/cosmos/bank/v1beta1/balances/"), "/by_denom")
		denom := r.URL.Query().Get("denom")
		amt := n.Balances[addr+"/"+denom]
		if amt == "" {
			amt = "0"
		}
		writeJSON(w, 200, map[string]any{"balance": map[string]any{"denom": denom, "amount": amt}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/cosmwasm/wasm/v1/contract/") && strings.Contains(r.URL.Path, "/smart/"):
		n.smartQuery(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/cosmwasm/wasm/v1/contract/"):
		addr := strings.TrimPrefix(r.URL.Path, "/cosmwasm/wasm/v1/contract/")
		info, ok := n.infos[addr] // serve already holds n.mu
		if !ok {
			writeJSON(w, 500, map[string]any{"code": 2, "message": "no such contract: " + addr})
			return
		}
		writeJSON(w, 200, map[string]any{"address": addr, "contract_info": map[string]any{"code_id": strconv.FormatUint(info.CodeID, 10), "creator": info.Creator, "admin": info.Admin, "label": info.Label}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/cosmos/tx/v1beta1/txs/"):
		n.lookup(w, strings.TrimPrefix(r.URL.Path, "/cosmos/tx/v1beta1/txs/"))
	default:
		w.WriteHeader(404)
	}
}

func (n *Node) reject(w http.ResponseWriter, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	n.Violations = append(n.Violations, msg)
	writeJSON(w, 200, map[string]any{"tx_response": map[string]any{"txhash": "", "code": 2, "codespace": "sdk", "raw_log": msg}})
}

func (n *Node) broadcast(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TxBytes string `json:"tx_bytes"`
		Mode    string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Mode != "BROADCAST_MODE_SYNC" {
		n.reject(w, "bad broadcast request (mode %q): %v", req.Mode, err)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(req.TxBytes)
	if err != nil {
		n.reject(w, "tx_bytes is not base64: %v", err)
		return
	}
	tx, err := n.verify(raw, false)
	if err != nil {
		n.reject(w, "%v", err)
		return
	}
	sum := sha256.Sum256(raw)
	tx.Hash = strings.ToUpper(hex.EncodeToString(sum[:]))
	if n.BroadcastCode != 0 {
		writeJSON(w, 200, map[string]any{"tx_response": map[string]any{"txhash": tx.Hash, "code": n.BroadcastCode, "codespace": "sdk", "raw_log": n.BroadcastLog}})
		return
	}
	n.Accounts[tx.Sender].Sequence++
	switch tx.Kind {
	case "store_code":
		tx.CodeID = uint64(len(n.codes) + 1)
		n.codes[tx.CodeID] = codeInfo{tx.WasmSHA256, tx.WasmSize}
	case "send":
		amt, _ := new(big.Int).SetString(tx.Amount[0].Amount, 10)
		if have, ok := n.Balances[tx.Sender+"/"+tx.Amount[0].Denom]; ok {
			h, _ := new(big.Int).SetString(have, 10)
			if h == nil || h.Cmp(amt) < 0 {
				n.reject(w, "insufficient funds: %s%s is less than %s%s", have, tx.Amount[0].Denom, amt, tx.Amount[0].Denom)
				return
			}
			n.Balances[tx.Sender+"/"+tx.Amount[0].Denom] = new(big.Int).Sub(h, amt).String()
		}
		to := tx.To + "/" + tx.Amount[0].Denom
		cur, _ := new(big.Int).SetString(n.Balances[to], 10)
		if cur == nil {
			cur = new(big.Int)
		}
		n.Balances[to] = cur.Add(cur, amt).String()
	case "instantiate":
		if _, ok := n.codes[tx.CodeID]; !ok {
			n.reject(w, "code %d: no such code", tx.CodeID)
			return
		}
		h := sha256.Sum256([]byte(fmt.Sprintf("contract/%d/%d", tx.CodeID, len(n.contracts))))
		tx.Contract, _ = bech32.EncodeFromBase256(n.Prefix, h[:])
		n.contracts[tx.Contract] = tx.CodeID
	case "migrate":
		if _, ok := n.codes[tx.CodeID]; !ok {
			n.reject(w, "code %d: no such code", tx.CodeID)
			return
		}
		n.contracts[tx.Contract] = tx.CodeID
	}
	n.Txs = append(n.Txs, tx)
	n.pending[tx.Hash] = &pendingTx{tx: tx}
	if n.OnAccept != nil {
		n.OnAccept(n, tx)
	}
	writeJSON(w, 200, map[string]any{"tx_response": map[string]any{"txhash": tx.Hash, "code": 0, "raw_log": "[]"}})
}

func (n *Node) simulate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TxBytes string `json:"tx_bytes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"code": 3, "message": "bad request"})
		return
	}
	raw, err := base64.StdEncoding.DecodeString(req.TxBytes)
	if err != nil {
		writeJSON(w, 400, map[string]any{"code": 3, "message": "tx_bytes is not base64"})
		return
	}
	if _, err := n.verify(raw, true); err != nil {
		n.Violations = append(n.Violations, err.Error())
		writeJSON(w, 400, map[string]any{"code": 3, "message": err.Error()})
		return
	}
	gas := n.SimulateGas
	if gas == 0 {
		gas = 123456
	}
	writeJSON(w, 200, map[string]any{"gas_info": map[string]any{"gas_wanted": "0", "gas_used": strconv.FormatUint(gas, 10)}, "result": map[string]any{}})
}

// search answers GET /cosmos/tx/v1beta1/txs?events=<type>.<key>=<value> over included transactions.
func (n *Node) search(w http.ResponseWriter, r *http.Request) {
	evs := r.URL.Query()["events"]
	n.Searches = append(n.Searches, evs...)
	if len(evs) == 0 {
		writeJSON(w, 400, map[string]any{"code": 3, "message": "must declare at least one event to search"})
		return
	}
	type cond struct{ typ, key, val string }
	var conds []cond
	for _, e := range evs {
		if n.QuotedSearch {
			lhs, rhs, _ := strings.Cut(e, "=")
			if len(rhs) < 2 || rhs[0] != '\'' || rhs[len(rhs)-1] != '\'' {
				writeJSON(w, 500, map[string]any{"code": 2, "message": "\nparse error near equal (line 1 symbol 27 - line 1 symbol 28):\n\"=\"\n", "details": []any{}})
				return
			}
			e = lhs + "=" + rhs[1:len(rhs)-1]
		}
		// the real SDK 0.47 gateway applies exactly this regexp: no hyphen in the type, so the
		// "wasm-<name>" events of a contract cannot be searched
		if !eventRegex.MatchString(e) {
			writeJSON(w, 400, map[string]any{"code": 3, "message": "rpc error: code = InvalidArgument desc = invalid event; event " + e + " should be of the format: {eventType}.{eventAttribute}={value}: invalid request", "details": []any{}})
			return
		}
		lhs, rhs, _ := strings.Cut(e, "=")
		typ, key, _ := strings.Cut(lhs, ".")
		conds = append(conds, cond{typ, key, rhs})
	}
	var out []any
	for _, tx := range n.Txs {
		if n.NeverInclude || n.DeliverCode != 0 {
			break
		}
		if p, ok := n.pending[tx.Hash]; !ok || p.polls < n.PollsBefore {
			continue
		}
		evs := n.eventsFor(tx)
		match := true
		for _, c := range conds {
			found := false
			for _, ev := range evs {
				if ev.Type != c.typ {
					continue
				}
				for _, a := range ev.Attributes {
					if a.Key == c.key && a.Value == c.val {
						found = true
					}
				}
			}
			match = match && found
		}
		if match {
			out = append(out, n.txResponse(tx.Hash, evs))
		}
	}
	total := len(out)
	page, limit := 1, 100
	if v, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && v > 0 {
		page = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = v
	}
	lo, hi := (page-1)*limit, page*limit
	if lo > total {
		lo = total
	}
	if hi > total {
		hi = total
	}
	out = append([]any{}, out[lo:hi]...)
	writeJSON(w, 200, map[string]any{"txs": []any{}, "tx_responses": out, "total": strconv.Itoa(total)})
}

func (n *Node) txResponse(hash string, evs []event) map[string]any {
	return map[string]any{"height": "12", "txhash": hash, "code": n.DeliverCode, "raw_log": n.DeliverLog, "gas_wanted": "300000", "gas_used": "150000",
		"timestamp": "2026-12-01T01:02:03Z", "events": evs}
}

// codeList serves the stored codes the way wasmd does: code infos with the uploaded wasm's hash (upper-case hex) and
// no bytes, paged by pagination.limit, pagination.reverse and pagination.key (the next code id, base64).
func (n *Node) codeList(w http.ResponseWriter, r *http.Request) {
	if n.CodeListStatus != 0 {
		writeJSON(w, n.CodeListStatus, map[string]any{"code": 2, "message": "code list unavailable"})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("pagination.limit"))
	if limit <= 0 {
		limit = 100
	}
	ids := make([]uint64, 0, len(n.codes))
	for id := range n.codes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if q.Get("pagination.reverse") == "true" {
		for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
			ids[i], ids[j] = ids[j], ids[i]
		}
	}
	if k := q.Get("pagination.key"); k != "" {
		raw, _ := base64.StdEncoding.DecodeString(k)
		from, _ := strconv.ParseUint(string(raw), 10, 64)
		for len(ids) > 0 && ids[0] != from {
			ids = ids[1:]
		}
	}
	var next any
	if len(ids) > limit {
		next = base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(ids[limit], 10)))
		ids = ids[:limit]
	}
	infos := []map[string]any{}
	for _, id := range ids {
		infos = append(infos, map[string]any{"code_id": strconv.FormatUint(id, 10), "creator": "", "data_hash": strings.ToUpper(n.codes[id].sha),
			"instantiate_permission": map[string]any{"permission": "Everybody", "addresses": []string{}}})
	}
	writeJSON(w, 200, map[string]any{"code_infos": infos, "pagination": map[string]any{"next_key": next, "total": "0"}})
}

func (n *Node) smartQuery(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/cosmwasm/wasm/v1/contract/")
	contract, enc, _ := strings.Cut(rest, "/smart/")
	q, err := base64.URLEncoding.DecodeString(enc)
	if err != nil {
		if q, err = base64.StdEncoding.DecodeString(enc); err != nil {
			writeJSON(w, 400, map[string]any{"code": 3, "message": "illegal base64 data"})
			return
		}
	}
	n.Queries = append(n.Queries, contract+" "+string(q))
	h, ok := n.smart[contract]
	if !ok {
		writeJSON(w, 500, map[string]any{"code": 2, "message": "no such contract: " + contract})
		return
	}
	ans, err := h(q)
	if err != nil {
		writeJSON(w, 500, map[string]any{"code": 2, "message": "rpc error: code = Unknown desc = query wasm contract failed: " + err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"data": json.RawMessage(ans)})
}

func (n *Node) lookup(w http.ResponseWriter, hash string) {
	p, ok := n.pending[hash]
	if !ok || n.NeverInclude || p.polls < n.PollsBefore {
		if ok {
			p.polls++
		}
		writeJSON(w, 404, map[string]any{"code": 5, "message": "rpc error: code = NotFound desc = tx not found: " + hash, "details": []any{}})
		return
	}
	var evs []event
	if n.DeliverCode == 0 {
		evs = n.eventsFor(p.tx)
	}
	writeJSON(w, 200, map[string]any{"tx_response": n.txResponse(hash, evs)})
}

func (n *Node) eventsFor(tx Tx) []event {
	switch tx.Kind {
	case "store_code":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmwasm.wasm.v1.MsgStoreCode"}}},
			{Type: "store_code", Attributes: []attribute{{"code_checksum", tx.WasmSHA256}, {"code_id", strconv.FormatUint(tx.CodeID, 10)}}}}
	case "update_admin":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmwasm.wasm.v1.MsgUpdateAdmin"}}}}
	case "grant_fee":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmos.feegrant.v1beta1.MsgGrantAllowance"}}},
			{Type: "set_feegrant", Attributes: []attribute{{"granter", tx.Sender}, {"grantee", tx.To}}}}
	case "revoke_fee":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmos.feegrant.v1beta1.MsgRevokeAllowance"}}},
			{Type: "revoke_feegrant", Attributes: []attribute{{"granter", tx.Sender}, {"grantee", tx.To}}}}
	case "send":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmos.bank.v1beta1.MsgSend"}}},
			{Type: "transfer", Attributes: []attribute{{"recipient", tx.To}, {"sender", tx.Sender}, {"amount", tx.Amount[0].Amount + tx.Amount[0].Denom}}}}
	case "migrate":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmwasm.wasm.v1.MsgMigrateContract"}}},
			{Type: "migrate", Attributes: []attribute{{"_contract_address", tx.Contract}, {"code_id", strconv.FormatUint(tx.CodeID, 10)}}}}
	case "instantiate":
		return []event{{Type: "message", Attributes: []attribute{{"action", "/cosmwasm.wasm.v1.MsgInstantiateContract"}}},
			{Type: "instantiate", Attributes: []attribute{{"_contract_address", tx.Contract}, {"code_id", strconv.FormatUint(tx.CodeID, 10)}}}}
	}
	evs := append([]event{{Type: "message", Attributes: []attribute{{"action", "/cosmwasm.wasm.v1.MsgExecuteContract"}}},
		{Type: "execute", Attributes: []attribute{{"_contract_address", tx.Contract}}}}, contractEvents(tx, n.OldTreasury)...)
	if n.ExtraEvents != nil {
		evs = append(evs, n.ExtraEvents(tx)...)
	}
	return evs
}

// contractEvents mimics what glassbox-anchor emits for an Anchor message.
func contractEvents(tx Tx, oldTreasury bool) []event {
	var m struct {
		Anchor *struct {
			LogID string `json:"log_id"`
			Size  uint64 `json:"size"`
			Root  string `json:"root"`
		} `json:"anchor"`
	}
	if json.Unmarshal(tx.Msg, &m) != nil || m.Anchor == nil {
		var p struct {
			Pay *struct {
				CaseID    string `json:"case_id"`
				Recipient string `json:"recipient"`
			} `json:"pay"`
		}
		if json.Unmarshal(tx.Msg, &p) == nil && p.Pay != nil {
			evs := []event{{Type: "wasm-glassbox_payout", Attributes: []attribute{{"_contract_address", tx.Contract},
				{"case_id", p.Pay.CaseID}, {"amount", "0"}, {"denom", "umec"}, {"recipient", p.Pay.Recipient}}}}
			if !oldTreasury {
				// the contract's plain response attribute: the node records it in the `wasm` event,
				// which (unlike the hyphenated custom event) the REST tx search can query
				evs = append([]event{{Type: "wasm", Attributes: []attribute{{"_contract_address", tx.Contract}, {"case_id", p.Pay.CaseID}}}}, evs...)
			}
			return evs
		}
		return nil
	}
	return []event{{Type: "wasm-glassbox_anchor", Attributes: []attribute{
		{"_contract_address", tx.Contract}, {"log_id", m.Anchor.LogID}, {"size", strconv.FormatUint(m.Anchor.Size, 10)}, {"root", m.Anchor.Root}}}}
}

// ---- protobuf reader (written separately from the encoder in package chain) ----

type field struct {
	num  int
	wire int
	v    uint64
	data []byte
}

func readFields(b []byte) ([]field, error) {
	var out []field
	for len(b) > 0 {
		key, n := readVarint(b)
		if n <= 0 {
			return nil, errors.New("bad varint")
		}
		b = b[n:]
		f := field{num: int(key >> 3), wire: int(key & 7)}
		switch f.wire {
		case 0:
			v, n := readVarint(b)
			if n <= 0 {
				return nil, errors.New("bad varint value")
			}
			f.v, b = v, b[n:]
		case 2:
			l, n := readVarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return nil, errors.New("bad length")
			}
			f.data, b = b[n:n+int(l)], b[n+int(l):]
		default:
			return nil, fmt.Errorf("unexpected wire type %d", f.wire)
		}
		out = append(out, f)
	}
	return out, nil
}

func readVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i] < 0x80 {
			return v, i + 1
		}
	}
	return 0, 0
}

func one(fs []field, num int) (field, bool) {
	for _, f := range fs {
		if f.num == num {
			return f, true
		}
	}
	return field{}, false
}

func all(fs []field, num int) [][]byte {
	var out [][]byte
	for _, f := range fs {
		if f.num == num {
			out = append(out, f.data)
		}
	}
	return out
}

func readCoin(b []byte) (chain.Coin, error) {
	fs, err := readFields(b)
	if err != nil {
		return chain.Coin{}, err
	}
	d, _ := one(fs, 1)
	a, _ := one(fs, 2)
	return chain.Coin{Denom: string(d.data), Amount: string(a.data)}, nil
}

func readAny(b []byte) (string, []byte, error) {
	fs, err := readFields(b)
	if err != nil {
		return "", nil, err
	}
	u, _ := one(fs, 1)
	v, _ := one(fs, 2)
	return string(u.data), v.data, nil
}

func (n *Node) verify(raw []byte, simulate bool) (Tx, error) {
	var tx Tx
	txr, err := readFields(raw)
	if err != nil {
		return tx, fmt.Errorf("TxRaw: %w", err)
	}
	body, _ := one(txr, 1)
	auth, _ := one(txr, 2)
	sigs := all(txr, 3)
	if len(sigs) != 1 || len(sigs[0]) != 64 {
		return tx, errors.New("TxRaw must carry exactly one 64-byte signature")
	}

	bf, err := readFields(body.data)
	if err != nil {
		return tx, fmt.Errorf("TxBody: %w", err)
	}
	msgs := all(bf, 1)
	if len(msgs) != 1 {
		return tx, fmt.Errorf("TxBody has %d messages, want 1", len(msgs))
	}
	typeURL, val, err := readAny(msgs[0])
	if err != nil {
		return tx, fmt.Errorf("message Any: %w", err)
	}
	mf, err := readFields(val)
	if err != nil {
		return tx, fmt.Errorf("%s: %w", typeURL, err)
	}
	coins := func(fields [][]byte) ([]chain.Coin, error) {
		var out []chain.Coin
		for _, fb := range fields {
			coin, err := readCoin(fb)
			if err != nil {
				return nil, err
			}
			out = append(out, coin)
		}
		return out, nil
	}
	s, _ := one(mf, 1)
	tx.Sender = string(s.data)
	switch typeURL {
	case "/cosmwasm.wasm.v1.MsgExecuteContract":
		tx.Kind = "execute"
		c, _ := one(mf, 2)
		m, _ := one(mf, 3)
		tx.Contract, tx.Msg = string(c.data), append([]byte(nil), m.data...)
		if tx.Funds, err = coins(all(mf, 5)); err != nil {
			return tx, err
		}
	case "/cosmos.bank.v1beta1.MsgSend":
		tx.Kind = "send"
		to, _ := one(mf, 2)
		tx.To = string(to.data)
		if tx.Amount, err = coins(all(mf, 3)); err != nil {
			return tx, err
		}
		if len(tx.Amount) != 1 || tx.To == "" || tx.Amount[0].Denom == "" {
			return tx, errors.New("MsgSend: needs a recipient and exactly one coin")
		}
	case "/cosmwasm.wasm.v1.MsgUpdateAdmin":
		tx.Kind = "update_admin"
		na, _ := one(mf, 2)
		c, _ := one(mf, 3)
		tx.Admin, tx.Contract = string(na.data), string(c.data)
		if tx.Admin == "" || tx.Contract == "" {
			return tx, errors.New("MsgUpdateAdmin: needs a new admin (an empty one would clear it) and a contract")
		}
	case "/cosmos.feegrant.v1beta1.MsgGrantAllowance":
		tx.Kind = "grant_fee"
		g, _ := one(mf, 2)
		tx.To = string(g.data)
		a, _ := one(mf, 3)
		at, av, err := readAny(a.data)
		if err != nil || at != "/cosmos.feegrant.v1beta1.BasicAllowance" {
			return tx, errors.New("MsgGrantAllowance: the allowance must be a BasicAllowance")
		}
		af, err := readFields(av)
		if err != nil {
			return tx, err
		}
		if tx.Amount, err = coins(all(af, 1)); err != nil {
			return tx, err
		}
		if len(tx.Amount) != 1 || tx.To == "" {
			return tx, errors.New("MsgGrantAllowance: needs a grantee and a spend limit (without one the grant is unlimited)")
		}
		ts, ok := one(af, 2)
		if !ok {
			return tx, errors.New("MsgGrantAllowance: needs an expiration")
		}
		tf, err := readFields(ts.data)
		if err != nil {
			return tx, err
		}
		sec, _ := one(tf, 1)
		tx.Expires = int64(sec.v)
	case "/cosmos.feegrant.v1beta1.MsgRevokeAllowance":
		tx.Kind = "revoke_fee"
		g, _ := one(mf, 2)
		tx.To = string(g.data)
	case "/cosmwasm.wasm.v1.MsgStoreCode":
		tx.Kind = "store_code"
		w, _ := one(mf, 2)
		if len(w.data) == 0 {
			return tx, errors.New("MsgStoreCode: empty wasm")
		}
		sum := sha256.Sum256(w.data)
		tx.WasmSHA256, tx.WasmSize = hex.EncodeToString(sum[:]), len(w.data)
		if _, bad := one(mf, 5); bad {
			return tx, errors.New("MsgStoreCode: unexpected instantiate_permission")
		}
	case "/cosmwasm.wasm.v1.MsgInstantiateContract":
		tx.Kind = "instantiate"
		a, _ := one(mf, 2)
		id, _ := one(mf, 3)
		l, _ := one(mf, 4)
		m, _ := one(mf, 5)
		tx.Admin, tx.CodeID, tx.Label, tx.Msg = string(a.data), id.v, string(l.data), append([]byte(nil), m.data...)
		if tx.CodeID == 0 || tx.Label == "" || !json.Valid(tx.Msg) {
			return tx, errors.New("MsgInstantiateContract: needs code_id, label and a JSON msg")
		}
		if tx.Funds, err = coins(all(mf, 6)); err != nil {
			return tx, err
		}
	case "/cosmwasm.wasm.v1.MsgMigrateContract":
		tx.Kind = "migrate"
		c, _ := one(mf, 2)
		id, _ := one(mf, 3)
		m, _ := one(mf, 4)
		tx.Contract, tx.CodeID, tx.Msg = string(c.data), id.v, append([]byte(nil), m.data...)
		if tx.Contract == "" || tx.CodeID == 0 || !json.Valid(tx.Msg) {
			return tx, errors.New("MsgMigrateContract: needs a contract, a code_id and a JSON msg")
		}
	default:
		return tx, fmt.Errorf("message Any type_url %q", typeURL)
	}

	af, err := readFields(auth.data)
	if err != nil {
		return tx, fmt.Errorf("AuthInfo: %w", err)
	}
	sis := all(af, 1)
	if len(sis) != 1 {
		return tx, fmt.Errorf("AuthInfo has %d signer_infos, want 1", len(sis))
	}
	sif, err := readFields(sis[0])
	if err != nil {
		return tx, err
	}
	pk, _ := one(sif, 1)
	pkURL, pkVal, err := readAny(pk.data)
	if err != nil || pkURL != "/cosmos.crypto.secp256k1.PubKey" {
		return tx, fmt.Errorf("public key Any type_url %q", pkURL)
	}
	pkf, _ := readFields(pkVal)
	key, _ := one(pkf, 1)
	tx.PubKey = key.data
	mode, _ := one(sif, 2)
	mf2, _ := readFields(mode.data)
	single, ok := one(mf2, 1)
	if !ok {
		return tx, errors.New("mode_info is not single")
	}
	smf, _ := readFields(single.data)
	if sm, _ := one(smf, 1); sm.v != 1 {
		return tx, fmt.Errorf("sign mode %d, want SIGN_MODE_DIRECT (1)", sm.v)
	}
	seq, _ := one(sif, 3)
	tx.Sequence = seq.v

	fee, ok := one(af, 2)
	if !ok {
		return tx, errors.New("missing fee")
	}
	ff, _ := readFields(fee.data)
	for _, cb := range all(ff, 1) {
		coin, err := readCoin(cb)
		if err != nil {
			return tx, err
		}
		tx.Fee = append(tx.Fee, coin)
	}
	gas, _ := one(ff, 2)
	tx.GasLimit = gas.v

	pub, err := secp256k1.ParsePubKey(tx.PubKey)
	if err != nil {
		return tx, fmt.Errorf("public key: %w", err)
	}
	addr, err := chain.AddressFromPubKey(n.Prefix, tx.PubKey)
	if err != nil {
		return tx, err
	}
	if addr != tx.Sender {
		return tx, fmt.Errorf("sender %s is not the address of the signing key (%s)", tx.Sender, addr)
	}
	acc, ok := n.Accounts[tx.Sender]
	if !ok {
		return tx, fmt.Errorf("account %s not found", tx.Sender)
	}
	tx.AccountNumber = acc.Number
	if !simulate && tx.Sequence != acc.Sequence {
		return tx, fmt.Errorf("account sequence mismatch: expected %d, got %d", acc.Sequence, tx.Sequence)
	}
	if !simulate {
		wantGas, wantFee := n.GasLimit, n.FeeAmount
		if l, ok := n.limits[tx.Kind]; ok {
			wantGas, wantFee = l.gas, l.fee
		}
		if tx.GasLimit != wantGas {
			return tx, fmt.Errorf("gas limit %d, want %d", tx.GasLimit, wantGas)
		}
		if len(tx.Fee) != 1 || tx.Fee[0] != (chain.Coin{Denom: n.FeeDenom, Amount: wantFee}) {
			return tx, fmt.Errorf("fee %v, want %s%s", tx.Fee, wantFee, n.FeeDenom)
		}
		if n.MinGasPrice != "" {
			price, _ := new(big.Rat).SetString(n.MinGasPrice)
			fee, _ := new(big.Int).SetString(tx.Fee[0].Amount, 10)
			need := new(big.Rat).Mul(price, new(big.Rat).SetUint64(tx.GasLimit))
			if new(big.Rat).SetInt(fee).Cmp(need) < 0 {
				return tx, fmt.Errorf("insufficient fee; got: %s%s required: %s%s: insufficient fee", tx.Fee[0].Amount, n.FeeDenom, ceilRat(need), n.FeeDenom)
			}
		}
	}

	// SignDoc is rebuilt from the node's own expectations of chain id and account number.
	var sd []byte
	sd = pbBytes(sd, 1, body.data)
	sd = pbBytes(sd, 2, auth.data)
	sd = pbBytes(sd, 3, []byte(n.ChainID))
	sd = pbUint(sd, 4, acc.Number)
	digest := sha256.Sum256(sd)
	var r, sc secp256k1.ModNScalar
	if r.SetByteSlice(sigs[0][:32]) || sc.SetByteSlice(sigs[0][32:]) {
		return tx, errors.New("signature scalar overflows")
	}
	if sc.IsOverHalfOrder() {
		return tx, errors.New("signature is not low-S")
	}
	if !ecdsa.NewSignature(&r, &sc).Verify(digest[:], pub) {
		return tx, errors.New("signature verification failed")
	}
	return tx, nil
}

func ceilRat(r *big.Rat) *big.Int {
	q, m := new(big.Int).DivMod(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func pbVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func pbBytes(b []byte, num int, v []byte) []byte {
	if len(v) == 0 {
		return b
	}
	b = pbVarint(b, uint64(num)<<3|2)
	b = pbVarint(b, uint64(len(v)))
	return append(b, v...)
}

func pbUint(b []byte, num int, v uint64) []byte {
	if v == 0 {
		return b
	}
	return pbVarint(pbVarint(b, uint64(num)<<3), v)
}

// SetNeverInclude toggles whether accepted transactions are ever reported included (a node that
// is slow, or a transaction that sits in the mempool).
func (n *Node) SetNeverInclude(b bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.NeverInclude = b
}
