package lib

import (
	"math"
	"testing"
)

// Every place an amount comes in from outside goes through WholeCents, so what it accepts and
// refuses is the boundary of what the system will count as money.
func TestWholeCents(t *testing.T) {
	ok := map[float64]int64{0.01: 1, 0.1: 10, 0.29: 29, 1: 100, 4.35: 435, 19.99: 1999, 100.01: 10001, 1234.56: 123456, 250.25: 25025, 1e9: 100000000000}
	for usd, want := range ok {
		if got, err := WholeCents(usd); err != nil || got != want {
			t.Errorf("%v: got %d, %v; want %d", usd, got, err, want)
		}
	}
	for _, usd := range []float64{0, 0.004, 0.005, 0.285, 1.005, 2.675, 100.005, 249.995, -1, -0.01, 1e9 + 1, 1e17, 9.3e16, 1e19, 1e300, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got, err := WholeCents(usd); err == nil {
			t.Errorf("%v must be refused, got %d", usd, got)
		}
	}
	// every whole number of cents up to a million dollars is accepted and exact
	for k := int64(1); k <= 100_000_000; k += 7919 {
		usd := float64(k) / 100
		if got, err := WholeCents(usd); err != nil || got != k {
			t.Fatalf("%d cents (%v): got %d, %v", k, usd, got, err)
		}
	}
}

// Cents is exact for every whole number of cents it will ever be given after WholeCents (and for
// the values the rules engine rounds to cents itself). Outside that it is not a validator.
func TestCentsIsExactForWholeCents(t *testing.T) {
	for k := int64(0); k <= 300_000_000; k += 104729 {
		if got := Cents(float64(k) / 100); got != k {
			t.Fatalf("%d cents: %d", k, got)
		}
	}
	for k := int64(0); k < 20000; k++ { // and every small amount, one by one
		if got := Cents(float64(k) / 100); got != k {
			t.Fatalf("%d cents: %d", k, got)
		}
	}
}
