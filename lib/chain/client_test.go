package chain_test

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

const (
	chainID = "test-chain-1"
	prefix  = "tst"
	denom   = "utok"
	feeAmt  = "2500"
	gas     = uint64(300000)
)

var testKey = func() []byte {
	b, _ := hex.DecodeString("c9afa9d845ba75166b5c215767b1d6934e50c3db36e89b127b8a622b120f6721")
	return b
}()

func setup(t *testing.T) (*chaintest.Node, *chain.Client) {
	t.Helper()
	n := chaintest.New(chainID, prefix, denom, feeAmt, gas)
	t.Cleanup(n.Close)
	c, err := chain.NewClient(chain.Config{RESTURL: n.URL + "/", ChainID: chainID, Bech32Prefix: prefix, FeeDenom: denom, FeeAmount: feeAmt, GasLimit: gas,
		PrivateKey: testKey, PollInterval: 5 * time.Millisecond, PollTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return n, c
}

func TestAddress(t *testing.T) {
	_, c := setup(t)
	if !strings.HasPrefix(c.Address(), prefix+"1") || len(c.Address()) != len(prefix)+1+32+6 {
		t.Fatalf("address %s", c.Address())
	}
	other, _ := chain.NewClient(chain.Config{RESTURL: "http://x", ChainID: "c", Bech32Prefix: "other", FeeDenom: "d", FeeAmount: "1", GasLimit: 1, PrivateKey: testKey})
	if !strings.HasPrefix(other.Address(), "other1") {
		t.Fatal(other.Address())
	}
}

func TestExecute(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 77, 5)
	msg := []byte(`{"revoke":{"id":"del_1"}}`)
	hash, err := c.Execute(context.Background(), "tst1contract", msg, []chain.Coin{{Denom: denom, Amount: "10"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != 64 || hash != strings.ToUpper(hash) {
		t.Fatalf("hash %q", hash)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatalf("node found problems: %v", p)
	}
	txs := n.Submitted()
	if len(txs) != 1 {
		t.Fatalf("%d txs", len(txs))
	}
	tx := txs[0]
	if tx.Hash != hash || tx.Sender != c.Address() || tx.Contract != "tst1contract" || string(tx.Msg) != string(msg) ||
		tx.AccountNumber != 77 || tx.Sequence != 5 || tx.GasLimit != gas || len(tx.Funds) != 1 || tx.Funds[0].Amount != "10" {
		t.Fatalf("decoded tx: %+v", tx)
	}
	// The next transaction uses the next sequence.
	if _, err := c.Execute(context.Background(), "tst1contract", msg, nil); err != nil {
		t.Fatal(err)
	}
	if got := n.Submitted()[1].Sequence; got != 6 {
		t.Fatalf("second sequence %d", got)
	}
}

func TestExecuteWaitsForInclusion(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 0)
	n.PollsBefore = 4
	if _, err := c.Execute(context.Background(), "tst1c", []byte(`{}`), nil); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteFailures(t *testing.T) {
	t.Run("broadcast rejected", func(t *testing.T) {
		n, c := setup(t)
		n.AddAccount(c.Address(), 1, 0)
		n.BroadcastCode, n.BroadcastLog = 13, "insufficient fee"
		_, err := c.Execute(context.Background(), "tst1c", []byte(`{}`), nil)
		if err == nil || !strings.Contains(err.Error(), "insufficient fee") || !strings.Contains(err.Error(), "13") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("failed in block", func(t *testing.T) {
		n, c := setup(t)
		n.AddAccount(c.Address(), 1, 0)
		n.DeliverCode, n.DeliverLog = 5, "failed to execute message: unauthorized"
		_, err := c.Execute(context.Background(), "tst1c", []byte(`{}`), nil)
		if err == nil || !strings.Contains(err.Error(), "unauthorized") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("never included", func(t *testing.T) {
		n, c := setup(t)
		n.AddAccount(c.Address(), 1, 0)
		n.NeverInclude = true
		_, err := c.Execute(context.Background(), "tst1c", []byte(`{}`), nil)
		if err == nil || !strings.Contains(err.Error(), "not included") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("unknown account", func(t *testing.T) {
		_, c := setup(t)
		_, err := c.Execute(context.Background(), "tst1c", []byte(`{}`), nil)
		if !errors.Is(err, chain.ErrAccountNotFound) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("context cancelled", func(t *testing.T) {
		n, c := setup(t)
		n.AddAccount(c.Address(), 1, 0)
		n.NeverInclude = true
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if _, err := c.Execute(ctx, "tst1c", []byte(`{}`), nil); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("node expects different chain id", func(t *testing.T) {
		n, c := setup(t)
		n.ChainID = "another-chain"
		n.AddAccount(c.Address(), 1, 0)
		_, err := c.Execute(context.Background(), "tst1c", []byte(`{}`), nil)
		if err == nil || !strings.Contains(err.Error(), "signature verification failed") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("bad inputs", func(t *testing.T) {
		n, c := setup(t)
		n.AddAccount(c.Address(), 1, 0)
		if _, err := c.Execute(context.Background(), "tst1c", []byte(`{nope`), nil); err == nil {
			t.Fatal("invalid JSON accepted")
		}
		if _, err := c.Execute(context.Background(), "", []byte(`{}`), nil); err == nil {
			t.Fatal("empty contract accepted")
		}
	})
}

func TestConfigValidationAndNoKeyLeak(t *testing.T) {
	good := chain.Config{RESTURL: "http://x", ChainID: "c", Bech32Prefix: "p", FeeDenom: "d", FeeAmount: "1", GasLimit: 1, PrivateKey: testKey}
	for name, mut := range map[string]func(*chain.Config){
		"RESTURL": func(c *chain.Config) { c.RESTURL = "" }, "ChainID": func(c *chain.Config) { c.ChainID = "" },
		"Bech32Prefix": func(c *chain.Config) { c.Bech32Prefix = "" }, "FeeDenom": func(c *chain.Config) { c.FeeDenom = "" },
		"FeeAmount": func(c *chain.Config) { c.FeeAmount = "1.5" }, "GasLimit": func(c *chain.Config) { c.GasLimit = 0 },
		"short key": func(c *chain.Config) { c.PrivateKey = testKey[:31] }, "zero key": func(c *chain.Config) { c.PrivateKey = make([]byte, 32) },
		"key >= N": func(c *chain.Config) { c.PrivateKey = []byte(strings.Repeat("\xff", 32)) },
	} {
		cfg := good
		mut(&cfg)
		_, err := chain.NewClient(cfg)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), hex.EncodeToString(testKey)) {
			t.Errorf("%s: error leaks key", name)
		}
	}
	c, err := chain.NewClient(good)
	if err != nil {
		t.Fatal(err)
	}
	keyHex := hex.EncodeToString(testKey)
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%v", good), fmt.Sprintf("%#v", good)} {
		if strings.Contains(s, keyHex) || strings.Contains(s, fmt.Sprint(testKey)) {
			t.Fatalf("key printed: %s", s)
		}
	}
}
