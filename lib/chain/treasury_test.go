package chain_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

const (
	tTreasury = "tst1treasury"
	tRcpt     = "cosmwasm1rcpt"
)

var salt16 = []byte("0123456789abcdef")

func payoutJSON(cents uint64, recipient string) []byte {
	return []byte(fmt.Sprintf(`{"amount_cents":%d,"amount":"%d0000","recipient":%q,"delegation_id":"del_1","time":"1796000000000000000"}`, cents, cents, recipient))
}

// setupPay returns a node whose treasury answers `payout` from the variable *answer ("null" until set).
func setupPay(t *testing.T) (*chaintest.Node, *chain.Client, *[]byte) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 0)
	answer := []byte("null")
	n.SetSmart(tTreasury, func(q []byte) ([]byte, error) {
		if !strings.Contains(string(q), `"payout":{"case_id":"case_42"}`) {
			return nil, errors.New("unexpected query " + string(q))
		}
		return answer, nil
	})
	return n, c, &answer
}

func TestPayCaseSubmitsOnceWhenUnpaid(t *testing.T) {
	n, c, _ := setupPay(t)
	ap := approval(t, 180.5)
	res, err := chain.PayCase(context.Background(), c, tTreasury, ap, tRcpt, salt16, "del_1")
	if err != nil || res.Adopted || len(res.TxRef) != 64 {
		t.Fatalf("%+v %v", res, err)
	}
	if txs := n.Submitted(); len(txs) != 1 || txs[0].Hash != res.TxRef {
		t.Fatalf("txs %d", len(txs))
	}
	if q := n.SmartQueries(); len(q) != 1 {
		t.Fatalf("queries: %v", q)
	}
}

func TestPayCaseAdoptsExistingMatchingPayout(t *testing.T) {
	n, c, answer := setupPay(t)
	ap := approval(t, 180.5)
	// The first attempt "times out": the node holds the transaction but does not report it.
	n.SetNeverInclude(true)
	_, err := chain.PayCase(context.Background(), c, tTreasury, ap, tRcpt, salt16, "del_1")
	var ni *chain.NotIncludedError
	if !errors.As(err, &ni) {
		t.Fatalf("first attempt: %v", err)
	}
	if len(n.Submitted()) != 1 {
		t.Fatal("first attempt did not submit")
	}
	first := n.Submitted()[0].Hash
	// The transaction lands late: the chain now shows the payout.
	n.SetNeverInclude(false)
	*answer = payoutJSON(18050, tRcpt)
	res, err := chain.PayCase(context.Background(), c, tTreasury, ap, tRcpt, salt16, "del_1")
	if err != nil || !res.Adopted || res.TxRef != first {
		t.Fatalf("retry: %+v %v (want ref %s)", res, err, first)
	}
	if len(n.Submitted()) != 1 {
		t.Fatalf("the retry submitted again: %d txs", len(n.Submitted()))
	}
}

// The transaction lands while PayCase is still waiting: the second look after the timeout finds it.
func TestPayCaseAdoptsAfterInclusionFailure(t *testing.T) {
	n, c, answer := setupPay(t)
	ap := approval(t, 180.5)
	n.SetNeverInclude(true)
	calls := 0
	n.SetSmart(tTreasury, func(q []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte("null"), nil
		}
		// by the second look the tx was included (called under the node's lock: set the field directly)
		n.NeverInclude = false
		*answer = payoutJSON(18050, tRcpt)
		return *answer, nil
	})
	res, err := chain.PayCase(context.Background(), c, tTreasury, ap, tRcpt, salt16, "del_1")
	if err != nil || !res.Adopted || res.TxRef != n.Submitted()[0].Hash || len(n.Submitted()) != 1 {
		t.Fatalf("%+v %v txs=%d", res, err, len(n.Submitted()))
	}
}

func TestPayCaseMismatchNeverSubmits(t *testing.T) {
	for name, existing := range map[string][]byte{
		"other recipient": payoutJSON(18050, "cosmwasm1someoneelse"),
		"other amount":    payoutJSON(18000, tRcpt),
	} {
		t.Run(name, func(t *testing.T) {
			n, c, answer := setupPay(t)
			*answer = existing
			_, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
			var me *chain.PayoutMismatchError
			if !errors.Is(err, chain.ErrPayoutMismatch) || !errors.As(err, &me) || me.WantCents != 18050 {
				t.Fatalf("err = %v", err)
			}
			if len(n.Submitted()) != 0 {
				t.Fatal("submitted despite a different payout on chain")
			}
		})
	}
}

func TestPayCaseMismatchAfterFailureAndQueryErrors(t *testing.T) {
	// A payout for another recipient shows up after our attempt failed: distinct error.
	n, c, answer := setupPay(t)
	calls := 0
	n.SetSmart(tTreasury, func(q []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte("null"), nil
		}
		*answer = payoutJSON(18050, "cosmwasm1someoneelse")
		return *answer, nil
	})
	n.DeliverCode, n.DeliverLog = 5, "case case_42 has already been paid"
	_, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if !errors.Is(err, chain.ErrPayoutMismatch) || len(n.Submitted()) != 1 {
		t.Fatalf("%v txs=%d", err, len(n.Submitted()))
	}

	// The chain cannot be asked: do not submit.
	n2, c2, _ := setupPay(t)
	n2.SetSmart(tTreasury, func([]byte) ([]byte, error) { return nil, errors.New("node is down") })
	if _, err := chain.PayCase(context.Background(), c2, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1"); err == nil || len(n2.Submitted()) != 0 {
		t.Fatalf("%v txs=%d", err, len(n2.Submitted()))
	}
}

func TestPayCaseFailedInBlockUnpaidIsRetryable(t *testing.T) {
	n, c, _ := setupPay(t)
	n.DeliverCode, n.DeliverLog = 5, "approval has expired"
	_, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if err == nil || !strings.Contains(err.Error(), "approval has expired") || errors.Is(err, chain.ErrPayoutMismatch) {
		t.Fatalf("%v", err)
	}
}

func TestPayCasePaidButTxNotFound(t *testing.T) {
	n, c, answer := setupPay(t)
	*answer = payoutJSON(18050, tRcpt) // paid, but this node has no transaction with the event
	res, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	// The payout is real (the treasury's own record says so), only its transaction is not known:
	// that is a payment adopted, never an error that would leave the case unpaid in the books.
	if err != nil || !res.Adopted || !res.TxUnknown || res.TxRef != "" || len(n.Submitted()) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

// paidOnChain makes the node hold a successful Pay transaction for case_42 and answer the payout
// query with it, as the chain would after the transaction was included.
func paidOnChain(t *testing.T, n *chaintest.Node, c *chain.Client, answer *[]byte) string {
	t.Helper()
	hash, err := c.Execute(context.Background(), tTreasury, []byte(`{"pay":{"case_id":"case_42","recipient":"`+tRcpt+`"}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	*answer = payoutJSON(18050, tRcpt)
	return hash
}

func TestPayCaseFindsThePayoutByTheCaseIDAttribute(t *testing.T) {
	n, c, answer := setupPay(t)
	first := paidOnChain(t, n, c, answer)
	// many unrelated executions of the treasury must not matter to the lookup
	for i := 0; i < 7; i++ {
		if _, err := c.Execute(context.Background(), tTreasury, []byte(fmt.Sprintf(`{"pay":{"case_id":"other_%d","recipient":"r"}}`, i)), nil); err != nil {
			t.Fatal(err)
		}
	}
	before := len(n.Submitted())
	res, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if err != nil || !res.Adopted || res.TxRef != first || len(n.Submitted()) != before {
		t.Fatalf("%+v %v", res, err)
	}
	// exactly one indexed search, in the form the SDK 0.47 gateway accepts, and no scan
	if got := n.SearchLog(); len(got) != 1 || got[0] != "wasm.case_id=case_42" {
		t.Fatalf("searches: %v", got)
	}
}

func TestPayCaseFallsBackToScanningForAnOldInstance(t *testing.T) {
	n, c, answer := setupPay(t)
	n.OldTreasury = true // no case_id attribute on the wasm event
	first := paidOnChain(t, n, c, answer)
	res, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if err != nil || !res.Adopted || res.TxRef != first {
		t.Fatalf("%+v %v", res, err)
	}
	got := n.SearchLog()
	if len(got) != 2 || got[0] != "wasm.case_id=case_42" || got[1] != "execute._contract_address="+tTreasury {
		t.Fatalf("searches: %v", got)
	}
}

// Any contract may emit a `wasm` event with a case_id attribute: only the treasury's counts.
func TestPayoutLookupIgnoresOtherContractsAttributes(t *testing.T) {
	n, c, answer := setupPay(t)
	if _, err := c.Execute(context.Background(), "tst1other", []byte(`{"pay":{"case_id":"case_42","recipient":"x"}}`), nil); err != nil {
		t.Fatal(err)
	}
	*answer = payoutJSON(18050, tRcpt) // paid on chain, but only the other contract's tx carries the attribute
	res, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if err != nil || !res.TxUnknown || len(n.Submitted()) != 1 {
		t.Fatalf("%+v %v txs=%d", res, err, len(n.Submitted()))
	}
}

func TestFindPayoutTxsWithACaseIDTheSearchCannotExpress(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 0)
	n.OldTreasury = true
	hash, err := c.Execute(context.Background(), tTreasury, []byte(`{"pay":{"case_id":"case 1","recipient":"r"}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	txs, err := chain.FindPayoutTxs(context.Background(), c, tTreasury, "case 1")
	if err != nil || len(txs) != 1 || txs[0].Hash != hash {
		t.Fatalf("%v %v", txs, err)
	}
	// the value never reached the REST search; only the scan ran
	if got := n.SearchLog(); len(got) != 1 || got[0] != "execute._contract_address="+tTreasury {
		t.Fatalf("searches: %v", got)
	}
}

// What a failed or slow payment means for the books. Only "this transaction failed and the treasury
// has no payout for the case" may be recorded as a failed payout; every other outcome is unknown,
// because the transaction may still land.
func TestPayCaseOutcomeClasses(t *testing.T) {
	ctx := context.Background()

	t.Run("refused at broadcast, case unpaid: definitely not paid", func(t *testing.T) {
		n, c, _ := setupPay(t)
		n.BroadcastCode, n.BroadcastLog = 4, "signature verification failed"
		_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
		var f *chain.TxFailedError
		if err == nil || errors.Is(err, chain.ErrPayUncertain) || !errors.As(err, &f) || !f.Rejected {
			t.Fatalf("%v", err)
		}
	})

	t.Run("the account cannot be read, so nothing was sent: definitely not paid", func(t *testing.T) {
		n, c, _ := setupPay(t)
		delete(n.Accounts, c.Address())
		_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
		var ns *chain.NotSentError
		if err == nil || errors.Is(err, chain.ErrPayUncertain) || !errors.As(err, &ns) || len(n.Submitted()) != 0 {
			t.Fatalf("%v txs=%d", err, len(n.Submitted()))
		}
	})

	t.Run("failed in a block, case unpaid: definitely not paid", func(t *testing.T) {
		n, c, _ := setupPay(t)
		n.DeliverCode, n.DeliverLog = 5, "approval has expired"
		_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
		var f *chain.TxFailedError
		if err == nil || errors.Is(err, chain.ErrPayUncertain) || !errors.As(err, &f) || f.Rejected {
			t.Fatalf("%v", err)
		}
	})

	t.Run("not included in time: unknown, it may still land", func(t *testing.T) {
		n, c, _ := setupPay(t)
		n.SetNeverInclude(true)
		_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
		if !errors.Is(err, chain.ErrPayUncertain) {
			t.Fatalf("a transaction that was not seen in a block must be uncertain, got %v", err)
		}
	})

	t.Run("failed in a block but the chain cannot then be asked: unknown", func(t *testing.T) {
		n, c, _ := setupPay(t)
		calls := 0
		n.SetSmart(tTreasury, func([]byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte("null"), nil
			}
			return nil, errors.New("node is down")
		})
		n.DeliverCode, n.DeliverLog = 5, "case case_42 has already been paid" // an earlier, slow attempt may have paid it
		_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
		if !errors.Is(err, chain.ErrPayUncertain) {
			t.Fatalf("%v", err)
		}
	})

	t.Run("a cancelled call: unknown", func(t *testing.T) {
		_, c, _ := setupPay(t)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := chain.PayCase(cctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
		if err == nil {
			t.Fatal("a cancelled call cannot have succeeded")
		}
		if errors.Is(err, chain.ErrPayUncertain) {
			return
		}
		// Cancelled before anything was asked or submitted: not submitting is the right outcome too,
		// as long as it is not a failure the caller could record as "not paid".
		var f *chain.TxFailedError
		if errors.As(err, &f) {
			t.Fatalf("a cancelled call is not a failed transaction: %v", err)
		}
	})
}

// A refusal at broadcast says nothing about an EARLIER attempt for the same payment that is still
// waiting in the pool (a resume or a retry makes that likely): "already in cache" and "account
// sequence mismatch" are exactly what a second attempt sees while the first is pending. Recording
// the payout as failed then would free its money, and the first attempt can still land.
func TestPayCaseAmbiguousBroadcastRefusalsAreUncertain(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		code      uint32
		log       string
		uncertain bool
	}{
		{19, "tx already exists in cache", true},
		{32, "account sequence mismatch, expected 8, got 7", true},
		{20, "mempool is full", true},
		{13, "insufficient fee", false},
		{5, "insufficient funds", false},
		{4, "signature verification failed", false},
	} {
		t.Run(tc.log, func(t *testing.T) {
			n, c, _ := setupPay(t)
			n.BroadcastCode, n.BroadcastLog = tc.code, tc.log
			_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
			if err == nil {
				t.Fatal("a refused payment cannot have succeeded")
			}
			var f *chain.TxFailedError
			isFailed := errors.As(err, &f) && !f.Ambiguous()
			switch {
			case tc.uncertain && (!errors.Is(err, chain.ErrPayUncertain) || isFailed):
				t.Fatalf("code %d is ambiguous and must be uncertain, got %v", tc.code, err)
			case !tc.uncertain && (errors.Is(err, chain.ErrPayUncertain) || !isFailed):
				t.Fatalf("code %d is definite and must be a failure, got %v", tc.code, err)
			}
		})
	}
}

// failingFind makes the transaction search fail while everything else works.
type failingFind struct{ chain.ChainQuerier }

func (failingFind) FindContractTxs(context.Context, string, string, string, string) ([]*chain.TxResult, error) {
	return nil, errors.New("search is down")
}
func (failingFind) FindTxsByEvent(context.Context, string, string, string, int, int) ([]*chain.TxResult, int, error) {
	return nil, 0, errors.New("search is down")
}

// The treasury's own record says the case is paid: that is the end of the question, and not being
// able to search for the transaction right now must not turn into "failed".
func TestPayCasePaidButSearchDownIsUncertainNotFailed(t *testing.T) {
	_, c, answer := setupPay(t)
	*answer = payoutJSON(18050, tRcpt)
	_, err := chain.PayCase(context.Background(), failingFind{c}, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if !errors.Is(err, chain.ErrPayUncertain) {
		t.Fatalf("a payment known to have happened must never read as failed: %v", err)
	}
}

// With the chain unreachable, an earlier attempt may have landed: not submitting is right, and
// saying "failed" is not.
func TestPayCaseChainUnreachableBeforeSubmitIsUncertain(t *testing.T) {
	n, c, _ := setupPay(t)
	n.SetSmart(tTreasury, func([]byte) ([]byte, error) { return nil, errors.New("node is down") })
	_, err := chain.PayCase(context.Background(), c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if !errors.Is(err, chain.ErrPayUncertain) || len(n.Submitted()) != 0 {
		t.Fatalf("%v txs=%d", err, len(n.Submitted()))
	}
}

// ChainUnpaid tells a caller that the chain was asked and showed nothing, which is what lets it
// stop waiting after a very long time (never sooner than any transaction could land).
func TestPayCaseUncertainErrorSaysWhetherTheChainWasAsked(t *testing.T) {
	ctx := context.Background()
	n, c, _ := setupPay(t)
	n.SetNeverInclude(true)
	_, err := chain.PayCase(ctx, c, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	var u *chain.PayUncertainError
	if !errors.As(err, &u) || !u.ChainUnpaid {
		t.Fatalf("not included, chain answered 'no payout': want ChainUnpaid, got %+v (%v)", u, err)
	}
	n2, c2, _ := setupPay(t)
	calls := 0
	n2.SetSmart(tTreasury, func([]byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte("null"), nil
		}
		return nil, errors.New("node is down")
	})
	n2.SetNeverInclude(true)
	_, err = chain.PayCase(ctx, c2, tTreasury, approval(t, 180.5), tRcpt, salt16, "del_1")
	if !errors.As(err, &u) || u.ChainUnpaid {
		t.Fatalf("the chain could not be asked afterwards: ChainUnpaid must be false, got %+v (%v)", u, err)
	}
}

// The treasury contract signs its own address and the chain id into the bytes it checks, so an
// approval without that domain, or for another treasury, can never verify there. PayCase refuses it
// before a fee is spent.
func TestPayCaseRefusesAnApprovalWithTheWrongDomainBeforeSending(t *testing.T) {
	n, c, _ := setupPay(t)
	noDomain := approval(t, 180.5)
	noDomain.ChainID, noDomain.Treasury = "", ""
	if _, err := chain.PayCase(context.Background(), c, tTreasury, noDomain, tRcpt, salt16, "del_1"); !errors.Is(err, chain.ErrApprovalNoDomain) {
		t.Fatalf("no domain: %v", err)
	}
	other := approval(t, 180.5)
	other.Treasury = "cosmwasm1someothertreasury"
	if _, err := chain.PayCase(context.Background(), c, tTreasury, other, tRcpt, salt16, "del_1"); !errors.Is(err, chain.ErrApprovalOtherDomain) {
		t.Fatalf("other treasury: %v", err)
	}
	if len(n.Submitted()) != 0 {
		t.Fatalf("%d transactions were sent for an approval that cannot verify", len(n.Submitted()))
	}
}

// An approval from before domain separation, for a case that did get paid, is still adopted: the
// payment is on chain, so there is nothing to sign.
func TestPayCaseStillAdoptsAPaymentForAnOldFormatApproval(t *testing.T) {
	n, c, answer := setupPay(t)
	old := approval(t, 180.5)
	old.ChainID, old.Treasury = "", ""
	*answer = payoutJSON(18050, tRcpt)
	res, err := chain.PayCase(context.Background(), c, tTreasury, old, tRcpt, salt16, "del_1")
	if err != nil || !res.Adopted {
		t.Fatalf("%+v %v", res, err)
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("something was sent for a case the chain shows as paid")
	}
}
