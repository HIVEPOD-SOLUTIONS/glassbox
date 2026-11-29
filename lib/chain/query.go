package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Read-only node queries: what chainctl's preflight asks before any transaction is signed.

// NodeInfo is the chain id and application version the node reports.
type NodeInfo struct {
	Network    string
	AppName    string
	AppVersion string
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	code, body, err := c.get(ctx, path)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if code != http.StatusOK {
		return fmt.Errorf("GET %s: node returned %d: %s", path, code, trunc(body))
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("GET %s: response is not JSON: %w", path, err)
	}
	return nil
}

// NodeInfo reads /cosmos/base/tendermint/v1beta1/node_info.
func (c *Client) NodeInfo(ctx context.Context) (NodeInfo, error) {
	var r struct {
		Default struct {
			Network string `json:"network"`
		} `json:"default_node_info"`
		App struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"application_version"`
	}
	if err := c.getJSON(ctx, "/cosmos/base/tendermint/v1beta1/node_info", &r); err != nil {
		return NodeInfo{}, err
	}
	if r.Default.Network == "" {
		return NodeInfo{}, errors.New("node_info has no network (chain id)")
	}
	return NodeInfo{Network: r.Default.Network, AppName: r.App.Name, AppVersion: r.App.Version}, nil
}

// MinGasPrice returns the node's minimum gas price for denom as a decimal string ("0.02"), or ""
// if the node sets none for it. It reads /cosmos/base/node/v1beta1/config, whose value is a
// DecCoins string such as "0.020000000000000000umec".
func (c *Client) MinGasPrice(ctx context.Context, denom string) (*big.Rat, error) {
	var r struct {
		MinimumGasPrice string `json:"minimum_gas_price"`
	}
	if err := c.getJSON(ctx, "/cosmos/base/node/v1beta1/config", &r); err != nil {
		return nil, err
	}
	for _, part := range strings.Split(r.MinimumGasPrice, ",") {
		part = strings.TrimSpace(part)
		i := strings.IndexFunc(part, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
		if i <= 0 || part[i:] != denom {
			continue
		}
		p, ok := new(big.Rat).SetString(part[:i])
		if !ok {
			return nil, fmt.Errorf("unreadable minimum_gas_price %q", r.MinimumGasPrice)
		}
		return p, nil
	}
	return new(big.Rat), nil
}

// TxSizeCostPerByte is the gas the chain charges for every byte of a transaction
// (/cosmos/auth/v1beta1/params). The SDK default is 10; ME's testnet uses 100, so a 226 KB code
// upload costs 22.6 million gas before anything executes.
func (c *Client) TxSizeCostPerByte(ctx context.Context) (uint64, error) {
	var r struct {
		Params struct {
			Cost string `json:"tx_size_cost_per_byte"`
		} `json:"params"`
	}
	if err := c.getJSON(ctx, "/cosmos/auth/v1beta1/params", &r); err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(r.Params.Cost, 10, 64)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("unreadable tx_size_cost_per_byte %q", r.Params.Cost)
	}
	return n, nil
}

// Balance returns the integer balance of addr in denom.
func (c *Client) Balance(ctx context.Context, addr, denom string) (*big.Int, error) {
	var r struct {
		Balance struct {
			Amount string `json:"amount"`
		} `json:"balance"`
	}
	if err := c.getJSON(ctx, "/cosmos/bank/v1beta1/balances/"+url.PathEscape(addr)+"/by_denom?denom="+url.QueryEscape(denom), &r); err != nil {
		return nil, err
	}
	n, ok := new(big.Int).SetString(r.Balance.Amount, 10)
	if !ok {
		return nil, fmt.Errorf("unreadable balance %q", r.Balance.Amount)
	}
	return n, nil
}

// CodeUploadAllowed reports whether addr may store code according to /cosmwasm/wasm/v1/codes/params,
// with the permission as the chain spelled it.
func (c *Client) CodeUploadAllowed(ctx context.Context, addr string) (bool, string, error) {
	var r struct {
		Params struct {
			Access struct {
				Permission string   `json:"permission"`
				Addresses  []string `json:"addresses"`
			} `json:"code_upload_access"`
		} `json:"params"`
	}
	if err := c.getJSON(ctx, "/cosmwasm/wasm/v1/codes/params", &r); err != nil {
		return false, "", err
	}
	perm := r.Params.Access.Permission
	switch strings.TrimPrefix(strings.ToUpper(strings.ReplaceAll(perm, "_", "")), "ACCESSTYPE") {
	case "EVERYBODY":
		return true, perm, nil
	case "ANYOFADDRESSES":
		for _, a := range r.Params.Access.Addresses {
			if a == addr {
				return true, perm, nil
			}
		}
		return false, perm, nil
	default:
		return false, perm, nil
	}
}

// ErrEventSearchUnsupported means the SDK's REST tx search cannot express the query. cosmos-sdk
// v0.47's /cosmos/tx/v1beta1/txs accepts only event types and attribute names made of letters and
// underscores (regexp ^[a-zA-Z_]+\.[a-zA-Z_]+[<>]?=\S+$), so a contract's custom event, whose type
// is "wasm-<name>", can not be searched through REST. (CometBFT's own RPC /tx_search can.)
var ErrEventSearchUnsupported = errors.New("the node's REST tx search cannot query this event: its type or attribute has a character other than letters and underscores")

// ErrEventValueUnsupported means the value cannot be put in the REST search (it is empty or holds
// a space, quote, backslash, & or =).
var ErrEventValueUnsupported = errors.New("the node's REST tx search cannot query a value with a space, quote, backslash, & or =")

var eventNameRE = regexp.MustCompile(`^[a-zA-Z_]+$`)

// FindTxsByEvent searches included, successful transactions by one event attribute, for example
// ("execute", "_contract_address", addr). Oldest first (the node's default order). page is 1-based
// and limit at most 100; the second result is the number of rows the node returned before
// filtering out failed transactions.
func (c *Client) FindTxsByEvent(ctx context.Context, eventType, key, value string, page, limit int) ([]*TxResult, int, error) {
	if !eventNameRE.MatchString(eventType) || !eventNameRE.MatchString(key) {
		return nil, 0, ErrEventSearchUnsupported
	}
	if value == "" || strings.ContainsAny(value, "'\"\\ &=") {
		return nil, 0, fmt.Errorf("%w (value is empty or contains one)", ErrEventValueUnsupported)
	}
	if page < 1 || limit < 1 || limit > 100 {
		return nil, 0, errors.New("page must be at least 1 and limit between 1 and 100")
	}
	var r struct {
		TxResponses []rawTxResponse `json:"tx_responses"`
	}
	// Nodes disagree on the value's quoting. Vanilla SDK 0.47 wants the bare form {eventType}.{attribute}={value} and adds the quotes
	// itself (a quoted value is refused with "should be of the format"); the ME Hub's node parses the query as written and answers
	// the bare form with "parse error near equal", wanting {eventType}.{attribute}='{value}'. So: bare first, and when the node
	// reports a parse error, the quoted form, which is then remembered for the life of the client. order_by is left out: the gateway
	// cannot parse the enum name ("ORDER_BY_ASC" fails with strconv.ParseInt) and ascending is the default.
	search := func(quoted bool) error {
		v := value
		if quoted {
			v = "'" + value + "'"
		}
		q := url.Values{}
		q.Set("events", fmt.Sprintf("%s.%s=%s", eventType, key, v))
		q.Set("page", strconv.Itoa(page))
		q.Set("limit", strconv.Itoa(limit))
		return c.getJSON(ctx, "/cosmos/tx/v1beta1/txs?"+q.Encode(), &r)
	}
	if c.searchQuoted != nil && c.searchQuoted.Load() {
		if err := search(true); err != nil {
			return nil, 0, err
		}
	} else if err := search(false); err != nil {
		if !strings.Contains(err.Error(), "parse error") {
			return nil, 0, err
		}
		if err := search(true); err != nil {
			return nil, 0, err
		}
		if c.searchQuoted != nil {
			c.searchQuoted.Store(true)
		}
	}
	out := make([]*TxResult, 0, len(r.TxResponses))
	for _, t := range r.TxResponses {
		if t.Code != 0 {
			continue // a failed transaction did nothing
		}
		out = append(out, t.result(""))
	}
	return out, len(r.TxResponses), nil
}

// FindContractTxs returns the successful transactions that executed contract and, when eventType is
// not empty, carry an event of that type whose attribute key equals value. It works around
// ErrEventSearchUnsupported: the REST search is by the standard "execute._contract_address" event,
// and the custom event is matched here, on the transactions' own events. The cost is linear in the
// number of executions of that contract (at most maxContractTxPages pages of 100).
func (c *Client) FindContractTxs(ctx context.Context, contract, eventType, key, value string) ([]*TxResult, error) {
	var out []*TxResult
	for page := 1; page <= maxContractTxPages; page++ {
		txs, raw, err := c.FindTxsByEvent(ctx, "execute", "_contract_address", contract, page, 100)
		if err != nil {
			return nil, err
		}
		for _, t := range txs {
			if eventType == "" {
				out = append(out, t)
				continue
			}
			for _, ev := range t.Events {
				if ev.Type != eventType {
					continue
				}
				for _, a := range ev.Attributes {
					if a.Key == key && a.Value == value {
						out = append(out, t)
					}
				}
			}
		}
		if raw < 100 {
			return out, nil
		}
	}
	return nil, fmt.Errorf("contract %s has more than %d executions: refusing to scan them all", contract, maxContractTxPages*100)
}

const maxContractTxPages = 50
