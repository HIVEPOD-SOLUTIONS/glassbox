package chain

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	typeURLStoreCode   = "/cosmwasm.wasm.v1.MsgStoreCode"
	typeURLInstantiate = "/cosmwasm.wasm.v1.MsgInstantiateContract"
)

// cosmwasm.wasm.v1.MsgStoreCode { sender=1, wasm_byte_code=2, instantiate_permission=5 }.
// instantiate_permission is left unset: the chain's default instantiate permission applies.
func encodeMsgStoreCode(sender string, wasm []byte) []byte {
	var b []byte
	b = appendString(b, 1, sender)
	return appendBytes(b, 2, wasm)
}

// cosmwasm.wasm.v1.MsgInstantiateContract { sender=1, admin=2, code_id=3, label=4, msg=5, funds=6 }
func encodeMsgInstantiate(sender, admin string, codeID uint64, label string, msg []byte, funds []Coin) []byte {
	var b []byte
	b = appendString(b, 1, sender)
	b = appendString(b, 2, admin)
	b = appendUint(b, 3, codeID)
	b = appendString(b, 4, label)
	b = appendBytes(b, 5, msg)
	for _, c := range funds {
		b = appendLen(b, 6, encodeCoin(c))
	}
	return b
}

// Attribute and Event are a transaction event as the REST API reports it.
type Attribute struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Event struct {
	Type       string      `json:"type"`
	Attributes []Attribute `json:"attributes"`
}

// TxResult is an included transaction.
type TxResult struct {
	Hash      string
	Height    int64
	GasWanted uint64
	GasUsed   uint64
	Timestamp string
	Events    []Event
}

// Attr returns the first attribute key of the first event of the given type.
func (r *TxResult) Attr(eventType, key string) (string, bool) {
	for _, ev := range r.Events {
		if ev.Type != eventType {
			continue
		}
		for _, a := range ev.Attributes {
			if a.Key == key {
				return a.Value, true
			}
		}
	}
	return "", false
}

type rawTxResponse struct {
	Height    string  `json:"height"`
	TxHash    string  `json:"txhash"`
	Code      uint32  `json:"code"`
	Codespace string  `json:"codespace"`
	RawLog    string  `json:"raw_log"`
	GasWanted string  `json:"gas_wanted"`
	GasUsed   string  `json:"gas_used"`
	Timestamp string  `json:"timestamp"`
	Events    []Event `json:"events"`
}

func (r rawTxResponse) result(fallbackHash string) *TxResult {
	h, _ := strconv.ParseInt(r.Height, 10, 64)
	gw, _ := strconv.ParseUint(r.GasWanted, 10, 64)
	gu, _ := strconv.ParseUint(r.GasUsed, 10, 64)
	hash := r.TxHash
	if hash == "" {
		hash = fallbackHash
	}
	return &TxResult{Hash: strings.ToUpper(hash), Height: h, GasWanted: gw, GasUsed: gu, Timestamp: r.Timestamp, Events: r.Events}
}

// WithLimits returns a client for the same account, key and node with a different gas limit and
// fee amount. Both clients share one lock, so their transactions never race for a sequence number.
func (c *Client) WithLimits(gasLimit uint64, feeAmount string) (*Client, error) {
	if gasLimit == 0 || !isDigits(feeAmount) {
		return nil, errors.New("gas limit must be above zero and the fee an integer")
	}
	n := *c
	n.cfg.GasLimit, n.cfg.FeeAmount = gasLimit, feeAmount
	return &n, nil
}

// GasLimit and Fee report the limits this client signs with.
func (c *Client) GasLimit() uint64 { return c.cfg.GasLimit }
func (c *Client) Fee() Coin        { return Coin{Denom: c.cfg.FeeDenom, Amount: c.cfg.FeeAmount} }

func (c *Client) wasmMsg(typeURL string, value []byte) []byte { return encodeAny(typeURL, value) }

func (c *Client) storeCodeMsg(wasm []byte) ([]byte, error) {
	if len(wasm) == 0 {
		return nil, errors.New("wasm is empty")
	}
	return c.wasmMsg(typeURLStoreCode, encodeMsgStoreCode(c.addr, wasm)), nil
}

func (c *Client) instantiateMsg(codeID uint64, label string, msg []byte, admin string, funds []Coin) ([]byte, error) {
	if codeID == 0 {
		return nil, errors.New("code id is required")
	}
	if label == "" {
		return nil, errors.New("label is required")
	}
	if !json.Valid(msg) {
		return nil, errors.New("instantiate msg is not valid JSON")
	}
	for _, f := range funds {
		if f.Denom == "" || !isDigits(f.Amount) {
			return nil, errors.New("funds need a denom and an integer amount")
		}
	}
	return c.wasmMsg(typeURLInstantiate, encodeMsgInstantiate(c.addr, admin, codeID, label, msg, funds)), nil
}

// BuildStoreCodeTx builds and signs a MsgStoreCode transaction without sending it (for --dry-run
// and for checking the wire format).
func (c *Client) BuildStoreCodeTx(ctx context.Context, wasm []byte, accountNumber, sequence uint64) ([]byte, error) {
	m, err := c.storeCodeMsg(wasm)
	if err != nil {
		return nil, err
	}
	return c.signTx(ctx, m, accountNumber, sequence)
}

// BuildInstantiateTx builds and signs a MsgInstantiateContract transaction without sending it.
func (c *Client) BuildInstantiateTx(ctx context.Context, codeID uint64, label string, msg []byte, admin string, funds []Coin, accountNumber, sequence uint64) ([]byte, error) {
	m, err := c.instantiateMsg(codeID, label, msg, admin, funds)
	if err != nil {
		return nil, err
	}
	return c.signTx(ctx, m, accountNumber, sequence)
}

func (c *Client) send(ctx context.Context, anyMsg []byte) (*TxResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	an, seq, err := c.Account(ctx)
	if err != nil {
		return nil, err
	}
	txBytes, err := c.signTx(ctx, anyMsg, an, seq)
	if err != nil {
		return nil, err
	}
	return c.broadcastAndWait(ctx, txBytes)
}

// StoreCode uploads wasm and returns the new code id (from the included transaction's
// store_code event) and the transaction hash.
func (c *Client) StoreCode(ctx context.Context, wasm []byte) (uint64, string, error) {
	m, err := c.storeCodeMsg(wasm)
	if err != nil {
		return 0, "", err
	}
	r, err := c.send(ctx, m)
	if err != nil {
		return 0, hashOf(r), err
	}
	v, ok := r.Attr("store_code", "code_id")
	id, perr := strconv.ParseUint(v, 10, 64)
	if !ok || perr != nil || id == 0 {
		return 0, r.Hash, fmt.Errorf("tx %s was included but has no store_code event with a code_id (events: %s)", r.Hash, eventTypes(r))
	}
	// wasmd reports the checksum it computed; a mismatch would mean the node stored other bytes.
	if got, ok := r.Attr("store_code", "code_checksum"); ok && !strings.EqualFold(got, WasmSHA256(wasm)) {
		return id, r.Hash, fmt.Errorf("tx %s stored code %d with checksum %s, but the uploaded file hashes to %s", r.Hash, id, got, WasmSHA256(wasm))
	}
	return id, r.Hash, nil
}

// Instantiate creates a contract from codeID and returns its address (from the included
// transaction's instantiate event) and the transaction hash. admin may be empty (no migrations).
func (c *Client) Instantiate(ctx context.Context, codeID uint64, label string, msg []byte, admin string, funds []Coin) (string, string, error) {
	m, err := c.instantiateMsg(codeID, label, msg, admin, funds)
	if err != nil {
		return "", "", err
	}
	r, err := c.send(ctx, m)
	if err != nil {
		return "", hashOf(r), err
	}
	addr, ok := r.Attr("instantiate", "_contract_address")
	if !ok || addr == "" {
		return "", r.Hash, fmt.Errorf("tx %s was included but has no instantiate event with a _contract_address (events: %s)", r.Hash, eventTypes(r))
	}
	return addr, r.Hash, nil
}

func hashOf(r *TxResult) string {
	if r == nil {
		return ""
	}
	return r.Hash
}

func eventTypes(r *TxResult) string {
	var t []string
	for _, e := range r.Events {
		t = append(t, e.Type)
	}
	return strings.Join(t, ",")
}

// SmartQuery runs a read-only contract query. The query JSON travels base64url-encoded in the
// request path.
func (c *Client) SmartQuery(ctx context.Context, contract string, query []byte) ([]byte, error) {
	if contract == "" || !json.Valid(query) {
		return nil, errors.New("smart query needs a contract address and a JSON query")
	}
	path := "/cosmwasm/wasm/v1/contract/" + url.PathEscape(contract) + "/smart/" + base64.URLEncoding.EncodeToString(query)
	code, body, err := c.get(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("smart query: %w", err)
	}
	if code != http.StatusOK {
		return nil, &QueryError{Status: code, Message: trunc(body)}
	}
	var r struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil || len(r.Data) == 0 {
		return nil, fmt.Errorf("smart query: unreadable response: %s", trunc(body))
	}
	return r.Data, nil
}

// QueryError is a node's refusal of a read-only query (for example the contract rejected it).
type QueryError struct {
	Status  int
	Message string
}

func (e *QueryError) Error() string {
	return fmt.Sprintf("query refused (HTTP %d): %s", e.Status, e.Message)
}

// simulate asks the node how much gas a transaction uses. The transaction is signed like a real
// one but never broadcast.
func (c *Client) simulate(ctx context.Context, anyMsg []byte) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	an, seq, err := c.Account(ctx)
	if err != nil {
		return 0, err
	}
	txBytes, err := c.signTx(ctx, anyMsg, an, seq)
	if err != nil {
		return 0, err
	}
	reqBody, _ := json.Marshal(map[string]string{"tx_bytes": base64.StdEncoding.EncodeToString(txBytes)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.RESTURL+"/cosmos/tx/v1beta1/simulate", strings.NewReader(string(reqBody)))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	code, body, err := c.do(req)
	if err != nil {
		return 0, fmt.Errorf("simulate: %w", err)
	}
	var r struct {
		GasInfo struct {
			GasUsed string `json:"gas_used"`
		} `json:"gas_info"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, fmt.Errorf("simulate: response is not JSON: %s", trunc(body))
	}
	if code != http.StatusOK {
		return 0, fmt.Errorf("simulate: node returned %d: %s", code, trunc([]byte(r.Message)))
	}
	used, err := strconv.ParseUint(r.GasInfo.GasUsed, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("simulate: no gas_used in response: %s", trunc(body))
	}
	return used, nil
}

// SimulateStoreCode, SimulateInstantiate and SimulateExecute return the gas the node says the
// operation uses (nothing is broadcast). Real use is usually a little different (the simulated
// signature is checked by some nodes and not others), so leave headroom: see docs/me-testnet.md.
func (c *Client) SimulateStoreCode(ctx context.Context, wasm []byte) (uint64, error) {
	m, err := c.storeCodeMsg(wasm)
	if err != nil {
		return 0, err
	}
	return c.simulate(ctx, m)
}

func (c *Client) SimulateInstantiate(ctx context.Context, codeID uint64, label string, msg []byte, admin string, funds []Coin) (uint64, error) {
	m, err := c.instantiateMsg(codeID, label, msg, admin, funds)
	if err != nil {
		return 0, err
	}
	return c.simulate(ctx, m)
}

func (c *Client) SimulateExecute(ctx context.Context, contract string, msg []byte, funds []Coin) (uint64, error) {
	if contract == "" || !json.Valid(msg) {
		return 0, errors.New("simulate needs a contract and a JSON msg")
	}
	return c.simulate(ctx, encodeAny(typeURLExecute, encodeMsgExecute(c.addr, contract, msg, funds)))
}

// WasmSHA256 is the hex sha256 of wasm, the checksum the chain reports for stored code.
func WasmSHA256(wasm []byte) string {
	s := sha256.Sum256(wasm)
	return hex.EncodeToString(s[:])
}
