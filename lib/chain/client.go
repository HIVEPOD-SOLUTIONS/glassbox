package chain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/btcsuite/btcd/btcutil/bech32"

	"glassbox/lib/kms"
	"golang.org/x/crypto/ripemd160" //nolint:staticcheck // Cosmos addresses are defined with RIPEMD-160
)

// Config describes the chain and the signing account. Every chain-specific field is required;
// there are deliberately no defaults for them.
type Config struct {
	RESTURL      string // base of the node's REST (LCD) API
	ChainID      string
	Bech32Prefix string
	FeeDenom     string
	FeeAmount    string // integer, base units
	// FeeGranter, when set, is an account that has made a fee grant (cosmos.feegrant) to this client's account: it pays each transaction's fee
	// from that grant, so this account needs no balance of the fee coin. The chain refuses the transaction if the grant is missing or spent.
	FeeGranter string
	GasLimit   uint64
	// The signing key comes from exactly one of these three. In production it is KMSKeyID (or a
	// Signer you built yourself): the private key then never exists in this process.
	PrivateKey []byte     // 32-byte secp256k1 key (local/test); never logged or put in an error
	KMSKeyID   string     // AWS KMS key id, ARN or alias of an ECC_SECG_P256K1 signing key
	KMS        kms.Client // client for KMSKeyID; nil means the process-wide AWS client
	Signer     Signer     // any other signer

	// Optional, not chain-specific.
	HTTPClient   *http.Client
	PollInterval time.Duration // default 500ms
	PollTimeout  time.Duration // default 60s
}

// String never includes the key.
func (c Config) String() string {
	return fmt.Sprintf("chain.Config{REST: %s, ChainID: %s, Prefix: %s, Fee: %s%s, Gas: %d, PrivateKey: [redacted]}",
		c.RESTURL, c.ChainID, c.Bech32Prefix, c.FeeAmount, c.FeeDenom, c.GasLimit)
}

// GoString keeps %#v from printing the key too.
func (c Config) GoString() string { return c.String() }

// Client signs and submits transactions from one account. Safe for concurrent use; Execute calls
// are serialised because each uses the account's next sequence number.
type Client struct {
	cfg  Config
	sgn  Signer
	pub  []byte // 33-byte compressed
	addr string
	hc   *http.Client
	mu   *sync.Mutex
	// searchQuoted is set once a node has refused the bare form of a tx-search value (see FindTxsByEvent) and accepted the quoted one.
	searchQuoted *atomic.Bool
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// NewClient validates cfg and derives the account address.
func NewClient(cfg Config) (*Client, error) {
	for name, v := range map[string]string{"RESTURL": cfg.RESTURL, "ChainID": cfg.ChainID, "Bech32Prefix": cfg.Bech32Prefix, "FeeDenom": cfg.FeeDenom} {
		if v == "" {
			return nil, fmt.Errorf("chain config: %s is required", name)
		}
	}
	if !isDigits(cfg.FeeAmount) {
		return nil, errors.New("chain config: FeeAmount must be a non-negative integer")
	}
	if cfg.GasLimit == 0 {
		return nil, errors.New("chain config: GasLimit is required")
	}
	sgn, err := cfg.resolveSigner()
	if err != nil {
		return nil, err
	}
	pub := sgn.PubKey()
	if len(pub) != 33 {
		return nil, errors.New("chain config: signer public key must be 33-byte compressed secp256k1")
	}
	addr, err := AddressFromPubKey(cfg.Bech32Prefix, pub)
	if err != nil {
		return nil, err
	}
	if cfg.FeeGranter != "" {
		if hrp, data, err := bech32.DecodeToBase256(cfg.FeeGranter); err != nil || hrp != cfg.Bech32Prefix || len(data) != 20 {
			return nil, fmt.Errorf("chain config: FeeGranter must be a valid %s1... address", cfg.Bech32Prefix)
		}
		if cfg.FeeGranter == addr {
			return nil, errors.New("chain config: FeeGranter is the signing account itself")
		}
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 500 * time.Millisecond
	}
	if cfg.PollTimeout <= 0 {
		cfg.PollTimeout = 60 * time.Second
	}
	cfg.PrivateKey = append([]byte(nil), cfg.PrivateKey...)
	cfg.RESTURL = strings.TrimRight(cfg.RESTURL, "/")
	return &Client{cfg: cfg, sgn: sgn, pub: pub, addr: addr, hc: hc, mu: &sync.Mutex{}, searchQuoted: &atomic.Bool{}}, nil
}

// AddressFromPubKey is bech32(prefix, ripemd160(sha256(compressed pubkey))).
func AddressFromPubKey(prefix string, compressed []byte) (string, error) {
	sh := sha256.Sum256(compressed)
	r := ripemd160.New()
	r.Write(sh[:])
	return bech32.EncodeFromBase256(prefix, r.Sum(nil))
}

// Address is the bech32 account address that signs and pays fees.
func (c *Client) Address() string { return c.addr }

// PubKey is the 33-byte compressed secp256k1 public key.
func (c *Client) PubKey() []byte { return append([]byte(nil), c.pub...) }

// BuildSignedTx encodes and signs (SIGN_MODE_DIRECT) a transaction with one MsgExecuteContract.
// It returns the TxRaw bytes. Execute uses it; it is exported so the wire format can be checked
// against the official Cosmos types from outside this module.
func (c *Client) BuildSignedTx(contract string, msg []byte, funds []Coin, accountNumber, sequence uint64) ([]byte, error) {
	return c.BuildSignedTxContext(context.Background(), contract, msg, funds, accountNumber, sequence)
}

// BuildSignedTxContext is BuildSignedTx with a context for signers that call out (KMS).
func (c *Client) BuildSignedTxContext(ctx context.Context, contract string, msg []byte, funds []Coin, accountNumber, sequence uint64) ([]byte, error) {
	if contract == "" {
		return nil, errors.New("contract address is required")
	}
	if !json.Valid(msg) {
		return nil, errors.New("msg is not valid JSON")
	}
	for _, f := range funds {
		if f.Denom == "" || !isDigits(f.Amount) {
			return nil, errors.New("funds need a denom and an integer amount")
		}
	}
	return c.signTx(ctx, encodeAny(typeURLExecute, encodeMsgExecute(c.addr, contract, msg, funds)), accountNumber, sequence)
}

// signTx wraps one Any message in a TxBody, fee and AuthInfo and signs it (SIGN_MODE_DIRECT).
func (c *Client) signTx(ctx context.Context, anyMsg []byte, accountNumber, sequence uint64) ([]byte, error) {
	body := encodeTxBody(anyMsg)
	fee := []Coin{{Denom: c.cfg.FeeDenom, Amount: c.cfg.FeeAmount}}
	if c.cfg.FeeAmount == "0" {
		fee = nil
	}
	authInfo := encodeAuthInfo(c.pub, sequence, fee, c.cfg.GasLimit, c.cfg.FeeGranter)
	signBytes := encodeSignDoc(body, authInfo, c.cfg.ChainID, accountNumber)
	digest := sha256.Sum256(signBytes)
	raw, err := c.sgn.SignDigest(ctx, digest[:])
	if err != nil {
		return nil, fmt.Errorf("sign transaction: %w", err)
	}
	if len(raw) != 64 {
		return nil, errors.New("signer returned a signature that is not 64 bytes")
	}
	return encodeTxRaw(body, authInfo, raw), nil
}

func (c *Client) get(ctx context.Context, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.RESTURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	return c.do(req)
}

func (c *Client) do(req *http.Request) (int, []byte, error) {
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, b, err
}

func trunc(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// ErrAccountNotFound means the signing address has never been seen on chain (it holds no funds).
var ErrAccountNotFound = errors.New("account does not exist on chain: it must receive funds before it can sign")

type baseAccount struct {
	AccountNumber string `json:"account_number"`
	Sequence      string `json:"sequence"`
}

type accountResp struct {
	Account struct {
		Type string `json:"@type"`
		baseAccount
		BaseAccount        *baseAccount `json:"base_account"`
		BaseVestingAccount *struct {
			BaseAccount *baseAccount `json:"base_account"`
		} `json:"base_vesting_account"`
	} `json:"account"`
}

// Account fetches the account number and next sequence for the signer.
func (c *Client) Account(ctx context.Context) (accountNumber, sequence uint64, err error) {
	code, body, err := c.get(ctx, "/cosmos/auth/v1beta1/accounts/"+url.PathEscape(c.addr))
	if err != nil {
		return 0, 0, fmt.Errorf("fetch account: %w", err)
	}
	if code == http.StatusNotFound || (code != http.StatusOK && strings.Contains(strings.ToLower(string(body)), "not found")) {
		return 0, 0, ErrAccountNotFound
	}
	if code != http.StatusOK {
		return 0, 0, fmt.Errorf("fetch account: node returned %d: %s", code, trunc(body))
	}
	var ar accountResp
	if err := json.Unmarshal(body, &ar); err != nil {
		return 0, 0, fmt.Errorf("fetch account: response is not JSON: %w", err)
	}
	ba := ar.Account.baseAccount
	switch {
	case ba.AccountNumber == "" && ar.Account.BaseAccount != nil:
		ba = *ar.Account.BaseAccount
	case ba.AccountNumber == "" && ar.Account.BaseVestingAccount != nil && ar.Account.BaseVestingAccount.BaseAccount != nil:
		ba = *ar.Account.BaseVestingAccount.BaseAccount
	}
	if ba.AccountNumber == "" {
		return 0, 0, fmt.Errorf("fetch account: unsupported account type %q", ar.Account.Type)
	}
	an, err1 := strconv.ParseUint(ba.AccountNumber, 10, 64)
	// An account that has never sent a tx may omit sequence (proto3 default) or report "0".
	var sq uint64
	var err2 error
	if ba.Sequence != "" {
		sq, err2 = strconv.ParseUint(ba.Sequence, 10, 64)
	}
	if err1 != nil || err2 != nil {
		return 0, 0, errors.New("fetch account: malformed account_number or sequence")
	}
	return an, sq, nil
}

type broadcastResp struct {
	TxResponse struct {
		TxHash    string `json:"txhash"`
		Code      uint32 `json:"code"`
		Codespace string `json:"codespace"`
		RawLog    string `json:"raw_log"`
	} `json:"tx_response"`
	Message string `json:"message"` // gRPC-gateway error shape
}

// Execute signs and broadcasts a MsgExecuteContract and waits until it is included in a block.
// It returns the upper-case hex transaction hash, or an error if the node rejects the transaction,
// the transaction fails in a block, or it is not included within PollTimeout (a *NotIncludedError:
// the transaction may still be included later).
func (c *Client) Execute(ctx context.Context, contract string, msg []byte, funds []Coin) (string, error) {
	r, err := c.ExecuteTx(ctx, contract, msg, funds)
	if r != nil {
		return r.Hash, err
	}
	return "", err
}

// ExecuteTx is Execute returning the included transaction's result (events, gas). The result is
// non-nil whenever a hash is known, including when the error says the transaction failed in a
// block or was not seen in time.
func (c *Client) ExecuteTx(ctx context.Context, contract string, msg []byte, funds []Coin) (*TxResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	an, seq, err := c.Account(ctx)
	if err != nil {
		return nil, &NotSentError{Err: err}
	}
	txBytes, err := c.BuildSignedTxContext(ctx, contract, msg, funds, an, seq)
	if err != nil {
		return nil, &NotSentError{Err: err}
	}
	return c.broadcastAndWait(ctx, txBytes)
}

// NotSentError means nothing was broadcast: the account could not be read or the transaction could
// not be built or signed. The message is the cause's, unchanged; this only says it never left.
type NotSentError struct{ Err error }

func (e *NotSentError) Error() string { return e.Err.Error() }
func (e *NotSentError) Unwrap() error { return e.Err }

// TxFailedError means this transaction did not and will not take effect: the node refused it at
// broadcast (Rejected), or it was included in a block and failed. Unlike NotIncludedError the
// outcome of THIS transaction is known; an earlier attempt for the same purpose may still have landed.
type TxFailedError struct {
	Hash      string
	Rejected  bool // refused at broadcast; otherwise failed in a block
	Code      uint32
	Codespace string
	Log       string
}

// Ambiguous reports a refusal that does not say this transaction is out of the pool: the node
// already has it ("tx already exists in cache", SDK code 19), the mempool is full (20), or the
// sequence is behind a transaction still waiting there (32, "account sequence mismatch"). In each
// case an EARLIER attempt for the same payment may be pending and may still land, so it proves
// nothing about whether the payment will happen.
func (e *TxFailedError) Ambiguous() bool {
	if !e.Rejected {
		return false
	}
	switch e.Code {
	case 19, 20, 32:
		return e.Codespace == "sdk" || e.Codespace == ""
	}
	return false
}

func (e *TxFailedError) Error() string {
	if e.Rejected {
		return fmt.Sprintf("broadcast rejected (code %d, codespace %q): %s", e.Code, e.Codespace, e.Log)
	}
	return fmt.Sprintf("tx %s failed in block (code %d, codespace %q): %s", e.Hash, e.Code, e.Codespace, e.Log)
}

// NotIncludedError means a transaction was accepted by the node but not seen in a block within
// the poll timeout. It may still be included later: check the chain before sending it again.
type NotIncludedError struct {
	Hash    string
	Timeout time.Duration
}

func (e *NotIncludedError) Error() string {
	return fmt.Sprintf("tx %s was broadcast but not included within %s", e.Hash, e.Timeout)
}

// broadcastAndWait broadcasts signed tx bytes (SYNC) and polls until the transaction is in a block.
func (c *Client) broadcastAndWait(ctx context.Context, txBytes []byte) (*TxResult, error) {
	sum := sha256.Sum256(txBytes)
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))

	reqBody, _ := json.Marshal(map[string]string{"tx_bytes": base64.StdEncoding.EncodeToString(txBytes), "mode": "BROADCAST_MODE_SYNC"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.RESTURL+"/cosmos/tx/v1beta1/txs", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	code, body, err := c.do(req)
	if err != nil {
		return nil, fmt.Errorf("broadcast: %w", err)
	}
	var br broadcastResp
	jsonErr := json.Unmarshal(body, &br)
	if code != http.StatusOK {
		if jsonErr == nil && br.Message != "" {
			return nil, fmt.Errorf("broadcast: node returned %d: %s", code, trunc([]byte(br.Message)))
		}
		return nil, fmt.Errorf("broadcast: node returned %d: %s", code, trunc(body))
	}
	if jsonErr != nil {
		return nil, fmt.Errorf("broadcast: response is not JSON: %w", jsonErr)
	}
	if br.TxResponse.Code != 0 {
		return nil, &TxFailedError{Hash: hash, Rejected: true, Code: br.TxResponse.Code, Codespace: br.TxResponse.Codespace, Log: br.TxResponse.RawLog}
	}
	if br.TxResponse.TxHash != "" && !strings.EqualFold(br.TxResponse.TxHash, hash) {
		return nil, fmt.Errorf("broadcast: node reports hash %s but the transaction hashes to %s", br.TxResponse.TxHash, hash)
	}
	return c.waitIncluded(ctx, hash)
}

func (c *Client) waitIncluded(ctx context.Context, hash string) (*TxResult, error) {
	deadline := time.NewTimer(c.cfg.PollTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(c.cfg.PollInterval)
	defer tick.Stop()
	for {
		code, body, err := c.get(ctx, "/cosmos/tx/v1beta1/txs/"+hash)
		switch {
		case err != nil:
			// transient network trouble: keep polling until the deadline
		case code == http.StatusOK:
			var tr struct {
				TxResponse rawTxResponse `json:"tx_response"`
			}
			if err := json.Unmarshal(body, &tr); err != nil {
				return nil, fmt.Errorf("tx %s: response is not JSON: %w", hash, err)
			}
			res := tr.TxResponse.result(hash)
			if tr.TxResponse.Code != 0 {
				return res, &TxFailedError{Hash: hash, Code: tr.TxResponse.Code, Codespace: tr.TxResponse.Codespace, Log: tr.TxResponse.RawLog}
			}
			return res, nil
		case code == http.StatusNotFound || strings.Contains(strings.ToLower(string(body)), "not found"):
			// not yet included
		default:
			return nil, fmt.Errorf("tx %s: node returned %d: %s", hash, code, trunc(body))
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("tx %s: %w", hash, ctx.Err())
		case <-deadline.C:
			return &TxResult{Hash: hash}, &NotIncludedError{Hash: hash, Timeout: c.cfg.PollTimeout}
		case <-tick.C:
		}
	}
}

// String and GoString keep the key out of any %v / %+v / %#v of a Client.
func (c *Client) String() string {
	return "chain.Client{" + c.cfg.String() + ", address: " + c.addr + "}"
}
func (c *Client) GoString() string { return c.String() }
