package chainsim

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glassbox/lib/chain"
)

// feeFor is the smallest fee that meets the Hub's minimum gas price of 0.02 umec per gas.
func feeFor(gas uint64) string {
	n := new(big.Int).SetUint64(gas)
	n.Mul(n, big.NewInt(2))
	n.Add(n, big.NewInt(99))
	n.Div(n, big.NewInt(100))
	return n.String()
}

const committedDir = "../../../contracts/artifacts"

func artifact(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(committedDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// workingArtifacts is where the contract wasm comes from: GLASSBOX_ARTIFACTS_DIR if set, else the
// committed build in contracts/artifacts (made by contracts/build.sh). These are the binaries the
// real VM must accept, so the tests use them as they are.
func workingArtifacts(t testing.TB) string {
	t.Helper()
	if d := os.Getenv("GLASSBOX_ARTIFACTS_DIR"); d != "" {
		return d
	}
	if _, err := os.Stat(filepath.Join(committedDir, "checksums.txt")); err != nil {
		t.Skipf("contract wasm not built: run contracts/build.sh (%v)", err)
	}
	return committedDir
}

func workingArtifact(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(workingArtifacts(t), name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func clientFor(t testing.TB, c *Chain, name string, gas uint64) *chain.Client {
	t.Helper()
	return clientWithFee(t, c, name, gas, feeFor(gas))
}

func clientWithFee(t testing.TB, c *Chain, name string, gas uint64, fee string) *chain.Client {
	t.Helper()
	a, ok := c.Accounts[name]
	if !ok {
		t.Fatalf("no account %q", name)
	}
	cl, err := chain.NewClient(chain.Config{RESTURL: c.URL, ChainID: c.ChainID, Bech32Prefix: HubPrefix, FeeDenom: HubFeeDenom,
		FeeAmount: fee, GasLimit: gas, PrivateKey: a.Key, PollInterval: 20 * time.Millisecond, PollTimeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if cl.Address() != a.Addr {
		t.Fatalf("address mismatch %s %s", cl.Address(), a.Addr)
	}
	return cl
}

func ctx(t testing.TB) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return c
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(fmt.Sprint(err))
	}
	return v
}
