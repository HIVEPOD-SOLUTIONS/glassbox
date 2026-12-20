package main

// GET /v1/network: what this deployment runs on, for the Network page. Only public facts: the chain's id, its public node address, the contract
// addresses, and a live read of the chain's latest block. Nothing here is a secret or a person.
//
// The chain, the node and the contracts come from the same settings the services use (ME_CHAIN_ID, ME_REST_URL, ME_TREASURY_CONTRACT and the
// others), so the page cannot say anything different from what is actually configured. A deployment with no chain says so.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
)

type networkContract struct {
	Role    string `json:"role"`
	Address string `json:"address"`
}

type networkChain struct {
	ChainID   string            `json:"chain_id"`
	RestURL   string            `json:"rest_url"`
	Contracts []networkContract `json:"contracts"`
	Reachable bool              `json:"reachable"`
	Height    int64             `json:"height,omitempty"`
	BlockTime string            `json:"block_time,omitempty"`
	CheckedAt string            `json:"checked_at"`
}

// networkLive is the chain read, kept for a few seconds so a busy page does not turn into a stream of calls to the node.
var networkLive struct {
	mu   sync.Mutex
	at   time.Time
	rest string
	val  networkChain
}

const networkLiveFor = 15 * time.Second

func readLatestBlock(ctx context.Context, rest string) (height int64, blockTime string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(rest, "/")+"/cosmos/base/tendermint/v1beta1/blocks/latest", nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	var out struct {
		Block struct {
			Header struct {
				Height string `json:"height"`
				Time   string `json:"time"`
			} `json:"header"`
		} `json:"block"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return 0, "", err
	}
	h, err := strconv.ParseInt(out.Block.Header.Height, 10, 64)
	return h, out.Block.Header.Time, err
}

func (a *App) networkInfo(w http.ResponseWriter, r *http.Request) error {
	rail := strings.TrimSpace(lib.EnvOr("PAYOUT_RAIL", ""))
	if rail == "" {
		rail = "simulated"
	}
	anchor := strings.TrimSpace(lib.EnvOr("ANCHOR_CHAIN", ""))
	if anchor == "" {
		anchor = "mock"
	}
	out := map[string]any{"payout_rail": rail, "anchor_chain": anchor, "chain": nil}

	rest := strings.TrimSpace(lib.EnvOr("ME_REST_URL", ""))
	id := strings.TrimSpace(lib.EnvOr("ME_CHAIN_ID", ""))
	if rest != "" && id != "" {
		var contracts []networkContract
		for _, c := range []struct{ role, env string }{
			{"Treasury", "ME_TREASURY_CONTRACT"}, {"Delegations", "ME_DELEGATIONS_CONTRACT"},
			{"Anchor", "ME_ANCHOR_CONTRACT"}, {"Stablecoin", "ME_STABLECOIN_CONTRACT"},
		} {
			if addr := strings.TrimSpace(lib.EnvOr(c.env, "")); addr != "" {
				contracts = append(contracts, networkContract{Role: c.role, Address: addr})
			}
		}
		networkLive.mu.Lock()
		if networkLive.rest != rest || time.Since(networkLive.at) > networkLiveFor {
			ch := networkChain{ChainID: id, RestURL: rest, Contracts: contracts, CheckedAt: time.Now().UTC().Format(time.RFC3339)}
			if h, bt, err := readLatestBlock(r.Context(), rest); err == nil {
				ch.Reachable, ch.Height, ch.BlockTime = true, h, bt
			}
			networkLive.at, networkLive.rest, networkLive.val = time.Now(), rest, ch
		}
		out["chain"] = networkLive.val
		networkLive.mu.Unlock()
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}
