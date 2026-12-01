package chain

import "testing"

// lexemeCents is what an adopted payout is compared with: it must read exactly what AmountLexeme
// writes and must never wrap.
func TestLexemeCentsExactAndNeverWraps(t *testing.T) {
	for usd, want := range map[string]uint64{"0.01": 1, "0.1": 10, "0.29": 29, "4.35": 435, "19.99": 1999, "100": 10000, "499.99": 49999, "1000000000": 100000000000} {
		if got, err := lexemeCents(usd); err != nil || got != want {
			t.Errorf("%q: %d, %v; want %d", usd, got, err, want)
		}
	}
	for _, s := range []string{"184467440737095517", "99999999999999999999", "1844674407370955161.5", "184467440737095516.16", "1.234", "", ".", "1e3", "-1"} {
		if c, err := lexemeCents(s); err == nil {
			t.Errorf("%q must be refused, got %d", s, c)
		}
	}
	// the guard's boundary: the largest dollars part for which dollars*100+99 still fits in u64
	if c, err := lexemeCents("184467440737095515.99"); err != nil || c != 18446744073709551599 {
		t.Errorf("the largest accepted amount: %d, %v", c, err)
	}
	if c, err := lexemeCents("184467440737095516"); err == nil {
		t.Errorf("one dollar more must be refused, got %d", c)
	}
}
