// Package chainsim boots an in-process chain from the same software versions as the ME Hub
// testnet (wasmd v0.43.0 on cosmos-sdk v0.47.13, CometBFT 0.37.5 types, wasmvm v1.4.1) and serves
// the REAL Cosmos SDK gRPC-gateway REST API over it (api.Server + the app's own gateway routes),
// so glassbox/lib/chain's Client and chainctl run against the real ante handler, the real wasm
// keeper and the real CosmWasm VM. Nothing here touches a network.
//
// Only consensus is faked: there is no CometBFT node. Blocks are produced by driving the app's
// ABCI methods (CheckTx on broadcast, then BeginBlock, DeliverTx, EndBlock, Commit) from a miner,
// and a minimal CometBFT RPC client stands in for the node's RPC where the SDK's REST layer
// calls it (broadcast, tx lookup, tx search, status, block time).
package chainsim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	wasmapp "github.com/CosmWasm/wasmd/app"
	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtbytes "github.com/cometbft/cometbft/libs/bytes"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/p2p"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	tmtypes "github.com/cometbft/cometbft/types"
	bam "github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/cosmos/cosmos-sdk/server/config"
	"github.com/cosmos/cosmos-sdk/testutil/mock"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"glassbox/lib/chain"
)

// Hub facts the simulator mirrors (read from the live node_info on 2026-11-27).
const (
	HubChainID  = "mechain_400-1"
	HubPrefix   = "me"
	HubFeeDenom = "umec"
	HubMinGas   = "0.02"
)

// Account is a funded test account. Key is the 32-byte secp256k1 private key (throwaway, in memory).
type Account struct {
	Name string
	Key  []byte
	Addr string
}

// Options configure a Chain; zero values mean the Hub's.
type Options struct {
	ChainID     string
	MinGasPrice string        // decimal in HubFeeDenom, default 0.02; "0" disables the check
	Accounts    []string      // names of funded accounts to create
	Funds       string        // umec per account, default 1_000_000 MEC
	ExtraDenom  string        // another bank denom every account also holds Funds of (a native stablecoin), none by default
	BlockEvery  time.Duration // how often the miner looks for transactions, default 20ms
	BlockTime   time.Duration // chain clock advance per block, default 5s
}

type stored struct {
	height int64
	index  uint32
	tx     []byte
	res    abci.ResponseDeliverTx
}

// Chain is a running simulated chain.
type Chain struct {
	T        testing.TB
	App      *wasmapp.WasmApp
	URL      string // base of the REST API
	ChainID  string
	Accounts map[string]Account

	appMu   sync.Mutex // serialises every call into the ABCI app
	storeMu sync.Mutex // guards the fields below; never held across an app call
	mempool [][]byte
	txs     map[string]*stored // upper-case hash -> result
	order   []string
	times   map[int64]time.Time
	paused  bool
	clock   time.Time
	step    time.Duration

	valSet  *tmtypes.ValidatorSet
	height  int64
	srv     *httptest.Server
	stop    chan struct{}
	stopped sync.WaitGroup
	// per-block gas, for tests that want to see it
	GasByHash map[string]int64
}

var prefixOnce sync.Once

func setPrefixes() {
	prefixOnce.Do(func() {
		c := sdk.GetConfig()
		c.SetBech32PrefixForAccount(HubPrefix, HubPrefix+"pub")
		c.SetBech32PrefixForValidator(HubPrefix+"valoper", HubPrefix+"valoperpub")
		c.SetBech32PrefixForConsensusNode(HubPrefix+"valcons", HubPrefix+"valconspub")
	})
}

// New boots the chain and starts the miner and the REST server. It is torn down with t.Cleanup.
func New(t testing.TB, o Options) *Chain {
	t.Helper()
	setPrefixes()
	if o.ChainID == "" {
		o.ChainID = HubChainID
	}
	if o.MinGasPrice == "" {
		o.MinGasPrice = HubMinGas
	}
	if o.Funds == "" {
		o.Funds = "100000000000000" // 1,000,000 MEC
	}
	if o.BlockEvery == 0 {
		o.BlockEvery = 20 * time.Millisecond
	}
	if o.BlockTime == 0 {
		o.BlockTime = 5 * time.Second
	}

	home := t.TempDir()
	opts := simtestutil.AppOptionsMap{flags.FlagHome: home, server.FlagInvCheckPeriod: uint(0)}
	app := wasmapp.NewWasmApp(log.NewNopLogger(), dbm.NewMemDB(), nil, true, opts, nil,
		bam.SetChainID(o.ChainID), bam.SetMinGasPrices(o.MinGasPrice+HubFeeDenom))

	// accounts: one delegator for the validator, then the requested ones
	privVal := mock.NewPV()
	pub, err := privVal.GetPubKey()
	if err != nil {
		t.Fatal(err)
	}
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{tmtypes.NewValidator(pub, 1)})
	delegator := secp256k1.GenPrivKey()
	genAccs := []authtypes.GenesisAccount{authtypes.NewBaseAccount(delegator.PubKey().Address().Bytes(), nil, 0, 0)}
	balances := []banktypes.Balance{{Address: sdk.AccAddress(delegator.PubKey().Address()).String(),
		Coins: sdk.NewCoins(sdk.NewCoin(sdk.DefaultBondDenom, sdk.NewInt(1000000)))}}
	accts := map[string]Account{}
	for _, name := range o.Accounts {
		k := sha256.Sum256([]byte("chainsim/" + name))
		priv := &secp256k1.PrivKey{Key: k[:]}
		addr, _ := chain.AddressFromPubKey(HubPrefix, priv.PubKey().Bytes())
		accts[name] = Account{Name: name, Key: k[:], Addr: addr}
		genAccs = append(genAccs, authtypes.NewBaseAccount(priv.PubKey().Address().Bytes(), nil, 0, 0))
		amt, ok := sdk.NewIntFromString(o.Funds)
		if !ok {
			t.Fatalf("bad funds %q", o.Funds)
		}
		coins := sdk.NewCoins(sdk.NewCoin(HubFeeDenom, amt))
		if o.ExtraDenom != "" {
			coins = coins.Add(sdk.NewCoin(o.ExtraDenom, amt))
		}
		balances = append(balances, banktypes.Balance{Address: addr, Coins: coins})
	}
	gs := wasmapp.NewDefaultGenesisState(app.AppCodec())
	gs, err = wasmapp.GenesisStateWithValSet(app.AppCodec(), gs, valSet, genAccs, balances...)
	if err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(gs)
	if err != nil {
		t.Fatal(err)
	}
	cp := simtestutil.DefaultConsensusParams
	cp.Block.MaxGas = -1
	start := time.Now().UTC().Truncate(time.Second)
	app.InitChain(abci.RequestInitChain{ChainId: o.ChainID, Time: start, Validators: []abci.ValidatorUpdate{}, ConsensusParams: cp, AppStateBytes: state})

	c := &Chain{T: t, App: app, ChainID: o.ChainID, Accounts: accts, txs: map[string]*stored{}, times: map[int64]time.Time{},
		clock: start, step: o.BlockTime, valSet: valSet, height: app.LastBlockHeight(), stop: make(chan struct{}), GasByHash: map[string]int64{}}

	c.Mine() // block 1: a CheckTx before the first block would run the ante handler at height 0

	rpc := &rpcClient{c: c}
	ctx := client.Context{}.WithCodec(app.AppCodec()).WithInterfaceRegistry(app.InterfaceRegistry()).WithTxConfig(app.TxConfig()).
		WithLegacyAmino(app.LegacyAmino()).WithClient(rpc).WithChainID(o.ChainID).WithBroadcastMode("sync")
	app.RegisterTxService(ctx)
	app.RegisterTendermintService(ctx)
	app.RegisterNodeService(ctx)
	srv := api.New(ctx, log.NewNopLogger())
	app.RegisterAPIRoutes(srv, config.APIConfig{Enable: true})
	srv.Router.PathPrefix("/").Handler(srv.GRPCGatewayRouter)
	c.srv = httptest.NewServer(srv.Router)
	c.URL = c.srv.URL

	c.stopped.Add(1)
	go func() {
		defer c.stopped.Done()
		tk := time.NewTicker(o.BlockEvery)
		defer tk.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-tk.C:
				c.storeMu.Lock()
				run := !c.paused && len(c.mempool) > 0
				c.storeMu.Unlock()
				if run {
					c.Mine()
				}
			}
		}
	}()
	t.Cleanup(c.Close)
	return c
}

// Close stops the miner and the REST server.
func (c *Chain) Close() {
	select {
	case <-c.stop:
		return
	default:
	}
	close(c.stop)
	c.stopped.Wait()
	c.srv.Close()
}

// Pause stops the miner: broadcast transactions stay in the mempool and are not reported included.
func (c *Chain) Pause() { c.storeMu.Lock(); c.paused = true; c.storeMu.Unlock() }

// Resume restarts the miner; the pending transactions are included in the next block.
func (c *Chain) Resume() { c.storeMu.Lock(); c.paused = false; c.storeMu.Unlock() }

// Advance moves the chain clock forward (it takes effect from the next block).
func (c *Chain) Advance(d time.Duration) {
	c.storeMu.Lock()
	c.clock = c.clock.Add(d)
	c.storeMu.Unlock()
}

// Now is the chain's clock.
func (c *Chain) Now() time.Time { c.storeMu.Lock(); defer c.storeMu.Unlock(); return c.clock }

// Height is the last committed block height.
func (c *Chain) Height() int64 {
	c.storeMu.Lock()
	defer c.storeMu.Unlock()
	return c.height
}

// Mine produces one block holding everything in the mempool.
func (c *Chain) Mine() {
	c.appMu.Lock()
	defer c.appMu.Unlock()
	c.storeMu.Lock()
	txs := c.mempool
	c.mempool = nil
	c.clock = c.clock.Add(c.step)
	now := c.clock
	c.storeMu.Unlock()

	h := c.App.LastBlockHeight() + 1
	v := c.valSet.Validators[0]
	c.App.BeginBlock(abci.RequestBeginBlock{
		Header: tmproto.Header{ChainID: c.ChainID, Height: h, Time: now, ProposerAddress: v.Address,
			ValidatorsHash: c.valSet.Hash(), NextValidatorsHash: c.valSet.Hash(), AppHash: c.App.LastCommitID().Hash},
		LastCommitInfo: abci.CommitInfo{Votes: []abci.VoteInfo{{Validator: abci.Validator{Address: v.Address, Power: v.VotingPower}, SignedLastBlock: true}}},
	})
	results := make([]abci.ResponseDeliverTx, len(txs))
	for i, tx := range txs {
		results[i] = c.App.DeliverTx(abci.RequestDeliverTx{Tx: tx})
	}
	c.App.EndBlock(abci.RequestEndBlock{Height: h})
	c.App.Commit()

	c.storeMu.Lock()
	defer c.storeMu.Unlock()
	c.times[h] = now
	c.height = h
	for i, tx := range txs {
		hash := strings.ToUpper(hex.EncodeToString(tmtypes.Tx(tx).Hash()))
		c.txs[hash] = &stored{height: h, index: uint32(i), tx: tx, res: results[i]}
		c.order = append(c.order, hash)
		c.GasByHash[hash] = results[i].GasUsed
	}
}

// GasUsed returns the gas a transaction used, by hash.
func (c *Chain) GasUsed(hash string) int64 {
	c.storeMu.Lock()
	defer c.storeMu.Unlock()
	return c.GasByHash[strings.ToUpper(hash)]
}

// Balance reads a bank balance straight from the app (for assertions that must not trust the REST layer).
func (c *Chain) Balance(addr, denom string) string {
	c.appMu.Lock()
	defer c.appMu.Unlock()
	ctx := c.App.NewContext(true, tmproto.Header{})
	a, err := sdk.AccAddressFromBech32(addr)
	if err != nil {
		c.T.Fatalf("balance of %q: %v", addr, err)
	}
	return c.App.BankKeeper.GetBalance(ctx, a, denom).Amount.String()
}

// ---- minimal CometBFT RPC client for the SDK's REST layer ----

type rpcClient struct {
	client.TendermintRPC // everything the REST layer does not call stays nil and panics loudly
	c                    *Chain
}

func (r *rpcClient) ABCIQueryWithOptions(_ context.Context, path string, data cmtbytes.HexBytes, o rpcclient.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error) {
	r.c.appMu.Lock()
	defer r.c.appMu.Unlock()
	res := r.c.App.Query(abci.RequestQuery{Path: path, Data: data, Height: o.Height, Prove: o.Prove})
	return &ctypes.ResultABCIQuery{Response: res}, nil
}

func (r *rpcClient) ABCIQuery(ctx context.Context, path string, data cmtbytes.HexBytes) (*ctypes.ResultABCIQuery, error) {
	return r.ABCIQueryWithOptions(ctx, path, data, rpcclient.ABCIQueryOptions{})
}

// BroadcastTxSync runs CheckTx (the ante handler incl. the minimum gas price) and, if it passes,
// queues the transaction for the next block, like a node's mempool.
func (r *rpcClient) BroadcastTxSync(_ context.Context, tx tmtypes.Tx) (*ctypes.ResultBroadcastTx, error) {
	r.c.appMu.Lock()
	res := r.c.App.CheckTx(abci.RequestCheckTx{Tx: tx})
	r.c.appMu.Unlock()
	if res.Code == 0 {
		r.c.storeMu.Lock()
		r.c.mempool = append(r.c.mempool, append([]byte(nil), tx...))
		r.c.storeMu.Unlock()
	}
	return &ctypes.ResultBroadcastTx{Code: res.Code, Data: res.Data, Log: res.Log, Codespace: res.Codespace, Hash: tx.Hash()}, nil
}

func (r *rpcClient) BroadcastTxAsync(ctx context.Context, tx tmtypes.Tx) (*ctypes.ResultBroadcastTx, error) {
	return r.BroadcastTxSync(ctx, tx)
}

func (r *rpcClient) resultTx(hash string, s *stored) *ctypes.ResultTx {
	b, _ := hex.DecodeString(hash)
	return &ctypes.ResultTx{Hash: b, Height: s.height, Index: s.index, TxResult: s.res, Tx: s.tx}
}

func (r *rpcClient) Tx(_ context.Context, hash []byte, _ bool) (*ctypes.ResultTx, error) {
	r.c.storeMu.Lock()
	defer r.c.storeMu.Unlock()
	h := strings.ToUpper(hex.EncodeToString(hash))
	s, ok := r.c.txs[h]
	if !ok {
		return nil, fmt.Errorf("tx (%s) not found", h)
	}
	return r.resultTx(h, s), nil
}

func (r *rpcClient) TxSearch(_ context.Context, query string, _ bool, page, perPage *int, orderBy string) (*ctypes.ResultTxSearch, error) {
	conds, err := parseQuery(query)
	if err != nil {
		return nil, err
	}
	r.c.storeMu.Lock()
	defer r.c.storeMu.Unlock()
	var out []*ctypes.ResultTx
	for _, h := range r.c.order {
		s := r.c.txs[h]
		if matches(s, conds) {
			out = append(out, r.resultTx(h, s))
		}
	}
	if orderBy == "desc" {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	total := len(out)
	pg, pp := 1, 30
	if page != nil {
		pg = *page
	}
	if perPage != nil {
		pp = *perPage
	}
	lo := (pg - 1) * pp
	if lo > total {
		lo = total
	}
	hi := lo + pp
	if hi > total {
		hi = total
	}
	return &ctypes.ResultTxSearch{Txs: out[lo:hi], TotalCount: total}, nil
}

func (r *rpcClient) Block(_ context.Context, height *int64) (*ctypes.ResultBlock, error) {
	r.c.storeMu.Lock()
	defer r.c.storeMu.Unlock()
	if height == nil {
		return nil, fmt.Errorf("latest block not supported")
	}
	t, ok := r.c.times[*height]
	if !ok {
		return nil, fmt.Errorf("height %d not available", *height)
	}
	return &ctypes.ResultBlock{Block: &tmtypes.Block{Header: tmtypes.Header{ChainID: r.c.ChainID, Height: *height, Time: t}}}, nil
}

func (r *rpcClient) Status(context.Context) (*ctypes.ResultStatus, error) {
	h := r.c.Height()
	return &ctypes.ResultStatus{
		NodeInfo: p2p.DefaultNodeInfo{Network: r.c.ChainID, Version: "0.37.5", Moniker: "chainsim"},
		SyncInfo: ctypes.SyncInfo{LatestBlockHeight: h},
	}, nil
}

// ---- tiny CometBFT query language: "a.b='v' AND c.d=5" ----

type cond struct{ typ, key, val string }

func parseQuery(q string) ([]cond, error) {
	var out []cond
	for _, part := range strings.Split(q, " AND ") {
		lhs, rhs, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, fmt.Errorf("unsupported query %q", part)
		}
		typ, key, ok := strings.Cut(lhs, ".")
		if !ok {
			return nil, fmt.Errorf("unsupported query %q", part)
		}
		out = append(out, cond{typ, key, strings.Trim(rhs, "'")})
	}
	return out, nil
}

func matches(s *stored, conds []cond) bool {
	for _, c := range conds {
		if c.typ == "tx" && c.key == "height" {
			if fmt.Sprint(s.height) != c.val {
				return false
			}
			continue
		}
		found := false
		for _, ev := range s.res.Events {
			if ev.Type != c.typ {
				continue
			}
			for _, a := range ev.Attributes {
				if a.Key == c.key && a.Value == c.val {
					found = true
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}
