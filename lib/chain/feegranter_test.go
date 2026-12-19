package chain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

func fieldsOf(b []byte) map[protowire.Number][][]byte {
	out := map[protowire.Number][][]byte{}
	for len(b) > 0 {
		num, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			break
		}
		b = b[l:]
		var v []byte
		if typ == protowire.BytesType {
			v, l = protowire.ConsumeBytes(b)
		} else {
			l = protowire.ConsumeFieldValue(num, typ, b)
		}
		if l < 0 {
			break
		}
		out[num] = append(out[num], v)
		b = b[l:]
	}
	return out
}

func testClient(t *testing.T, rest, granter string) *Client {
	t.Helper()
	k := make([]byte, 32)
	k[31] = 7
	c, err := NewClient(Config{RESTURL: rest, ChainID: "c-1", Bech32Prefix: "tst", FeeDenom: "utok", FeeAmount: "10000", GasLimit: 400000, PrivateKey: k, FeeGranter: granter})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func otherTstAddr(t *testing.T) string {
	t.Helper()
	k := make([]byte, 32)
	k[31] = 9
	c, err := NewClient(Config{RESTURL: "http://x", ChainID: "c-1", Bech32Prefix: "tst", FeeDenom: "utok", FeeAmount: "1", GasLimit: 1, PrivateKey: k})
	if err != nil {
		t.Fatal(err)
	}
	return c.Address()
}

// The fee in a transaction's AuthInfo names the granter (Fee field 4) only when one is set: that is what makes the chain charge the grant.
func TestATransactionNamesItsFeeGranterOnlyWhenThereIsOne(t *testing.T) {
	granter := otherTstAddr(t)
	feeOf := func(c *Client) map[protowire.Number][][]byte {
		raw, err := c.BuildSignedTx("tst1contract", []byte(`{"x":{}}`), nil, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		auth := fieldsOf(fieldsOf(raw)[2][0])
		return fieldsOf(auth[2][0])
	}
	if f := feeOf(testClient(t, "http://x", "")); len(f[4]) != 0 {
		t.Fatalf("a granter appeared with none set: %q", f[4])
	}
	f := feeOf(testClient(t, "http://x", granter))
	if len(f[4]) != 1 || string(f[4][0]) != granter {
		t.Fatalf("granter field %q, want %q", f[4], granter)
	}
	if len(f[1]) != 1 || len(f[2]) != 1 {
		t.Fatalf("the fee amount and gas limit are still signed: %v", f)
	}
}

func TestFeeGranterIsValidated(t *testing.T) {
	k := make([]byte, 32)
	k[31] = 7
	base := Config{RESTURL: "http://x", ChainID: "c-1", Bech32Prefix: "tst", FeeDenom: "utok", FeeAmount: "1", GasLimit: 1, PrivateKey: k}
	for name, g := range map[string]string{"not an address": "nope", "wrong prefix": "me1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"} {
		cfg := base
		cfg.FeeGranter = g
		if _, err := NewClient(cfg); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	self := testClient(t, "http://x", "").Address()
	cfg := base
	cfg.FeeGranter = self
	if _, err := NewClient(cfg); err == nil || !strings.Contains(err.Error(), "itself") {
		t.Errorf("a client was its own granter: %v", err)
	}
	c := testClient(t, "http://x", "")
	if _, err := c.WithFeeGranter("nope"); err == nil {
		t.Error("WithFeeGranter accepted a bad address")
	}
	d, err := c.WithFeeGranter(otherTstAddr(t))
	if err != nil || d.cfg.FeeGranter == "" || c.cfg.FeeGranter != "" {
		t.Fatalf("WithFeeGranter: %v (original changed: %q)", err, c.cfg.FeeGranter)
	}
}

func TestFeeAllowanceReadsABasicGrantAndAMissingOneIsNil(t *testing.T) {
	granter, grantee := otherTstAddr(t), testClient(t, "http://x", "").Address()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cosmos/feegrant/v1beta1/allowance/" + granter + "/" + grantee:
			w.Write([]byte(`{"allowance":{"granter":"` + granter + `","grantee":"` + grantee + `","allowance":{"@type":"/cosmos.feegrant.v1beta1.BasicAllowance","spend_limit":[{"denom":"utok","amount":"250000"}],"expiration":"2027-03-01T10:00:00Z"}}}`))
		default:
			w.WriteHeader(500)
			w.Write([]byte(`{"code":2,"message":"fee-grant not found: unknown request"}`))
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL, "")
	a, err := c.FeeAllowance(context.Background(), granter, grantee)
	if err != nil || a == nil || a.SpendLimit.Amount != "250000" || a.SpendLimit.Denom != "utok" || !a.Expires.Equal(time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("allowance %+v %v", a, err)
	}
	a, err = c.FeeAllowance(context.Background(), grantee, granter)
	if err != nil || a != nil {
		t.Fatalf("a missing grant should be nil, nil: %+v %v", a, err)
	}
}
