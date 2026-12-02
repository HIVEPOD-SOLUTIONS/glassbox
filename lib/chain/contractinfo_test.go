package chain_test

import (
	"context"
	"errors"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

func TestContractInfo(t *testing.T) {
	n, cl, _ := setupPay(t)
	n.SetContractInfo("tst1contract", chaintest.ContractInfoFact{CodeID: 66, Creator: "tst1creator", Admin: "tst1multisig", Label: "glassbox-treasury"})
	got, err := cl.ContractInfo(context.Background(), "tst1contract")
	if err != nil || got.CodeID != 66 || got.Admin != "tst1multisig" || got.Label != "glassbox-treasury" || got.Creator != "tst1creator" {
		t.Fatalf("%+v %v", got, err)
	}
	// a contract with no admin reads as empty, not as an error
	n.SetContractInfo("tst1immutable", chaintest.ContractInfoFact{CodeID: 7})
	if got, err = cl.ContractInfo(context.Background(), "tst1immutable"); err != nil || got.Admin != "" {
		t.Fatalf("%+v %v", got, err)
	}
	var qe *chain.QueryError
	if _, err = cl.ContractInfo(context.Background(), "tst1nothing"); !errors.As(err, &qe) {
		t.Fatalf("an unknown contract must be a query error: %v", err)
	}
	if _, err = cl.ContractInfo(context.Background(), ""); err == nil {
		t.Fatal("an empty address must be refused")
	}
}
