package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// anchorEventType is the CosmWasm custom event glassbox-anchor emits; the runtime prefixes custom
// event types with "wasm-".
const anchorEventType = "wasm-glassbox_anchor"

type txResponse struct {
	TxResponse struct {
		TxHash    string `json:"txhash"`
		Code      int    `json:"code"`
		Timestamp string `json:"timestamp"`
		Events    []struct {
			Type       string `json:"type"`
			Attributes []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"attributes"`
		} `json:"events"`
	} `json:"tx_response"`
}

// lookup asks the chain's standard Cosmos REST endpoint what a transaction did. It never consults
// the log: the record returned is only what the anchor contract emitted on chain.
func (a MEAnchorer) lookup(ctx context.Context, txHash string) (ChainRecord, bool, error) {
	if a.RPCURL == "" {
		return ChainRecord{}, false, errors.New("ME anchorer is not configured (ME_RPC_URL)")
	}
	if txHash == "" || strings.ContainsAny(txHash, "/?#") {
		return ChainRecord{}, false, nil
	}
	u := strings.TrimRight(a.RPCURL, "/") + "/cosmos/tx/v1beta1/txs/" + url.PathEscape(txHash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ChainRecord{}, false, err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return ChainRecord{}, false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode != http.StatusOK && strings.Contains(strings.ToLower(string(body)), "tx not found")) {
		return ChainRecord{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return ChainRecord{}, false, fmt.Errorf("chain returned %d: %.200s", resp.StatusCode, body)
	}
	var tr txResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return ChainRecord{}, false, fmt.Errorf("chain response is not JSON: %w", err)
	}
	if tr.TxResponse.Code != 0 {
		// A failed transaction anchored nothing.
		return ChainRecord{}, false, nil
	}
	for _, ev := range tr.TxResponse.Events {
		if ev.Type != anchorEventType {
			continue
		}
		attrs := map[string]string{}
		for _, at := range ev.Attributes {
			attrs[at.Key] = at.Value
		}
		size, err := strconv.ParseUint(attrs["size"], 10, 64)
		if err != nil || attrs["log_id"] == "" || attrs["root"] == "" {
			return ChainRecord{}, false, fmt.Errorf("malformed %s event on chain", anchorEventType)
		}
		return ChainRecord{Chain: a.Chain(), Tx: txHash, LogID: attrs["log_id"], Size: size, Root: attrs["root"], At: tr.TxResponse.Timestamp}, true, nil
	}
	return ChainRecord{}, false, nil
}
