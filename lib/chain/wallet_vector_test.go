package chain

import (
	"crypto/sha512"
	"testing"

	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
	"golang.org/x/crypto/pbkdf2"
)

// walletVectors pins the browser wallet generator (web/src/lib/wallet.ts) to this independent
// implementation: BIP39 seed, BIP44 path m/44'/118'/0'/0/<index> (the ME docs' account standard),
// secp256k1, address = bech32("me", ripemd160(sha256(compressed pubkey))). web/src/lib/wallet.test.ts
// holds the same table; if either side changes, both tests must change together.
var walletVectors = []struct {
	mnemonic string
	index    uint32
	address  string
}{
	{"abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", 0, "me19rl4cm2hmr8afy4kldpxz3fka4jguq0a0nq5az"},
	{"abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", 1, "me1jrkmdcwgq94uaamx6zax2luewlhf7u4k0ttc54"},
	{"legal winner thank year wave sausage worth useful legal winner thank yellow", 0, "me1avgyh77ycn997ja45q5q8ss8y9mr424jnf06hk"},
}

func deriveME(t *testing.T, mnemonic string, index uint32) string {
	t.Helper()
	seed := pbkdf2.Key([]byte(mnemonic), []byte("mnemonic"), 2048, 64, sha512.New)
	k, err := hdkeychain.NewMaster(seed, &chaincfg.MainNetParams)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []uint32{hdkeychain.HardenedKeyStart + 44, hdkeychain.HardenedKeyStart + 118, hdkeychain.HardenedKeyStart, 0, index} {
		if k, err = k.Derive(n); err != nil {
			t.Fatal(err)
		}
	}
	pub, err := k.ECPubKey()
	if err != nil {
		t.Fatal(err)
	}
	addr, err := AddressFromPubKey("me", pub.SerializeCompressed())
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestWalletDerivationVectors(t *testing.T) {
	for _, v := range walletVectors {
		got := deriveME(t, v.mnemonic, v.index)
		if got != v.address {
			t.Errorf("%q #%d: got %s want %s", v.mnemonic, v.index, got, v.address)
		}
	}
}
