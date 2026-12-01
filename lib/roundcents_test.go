package lib

import (
	"math"
	"testing"
)

// The same table is in web/src/lib/round-cents.test.ts: the engine and the browser preview must round
// every amount to the same cent.
var roundCentsCases = []struct{ in, want float64 }{
	{1.005, 1.01}, {2.675, 2.68}, {1.0049999, 1.00}, {0.1 + 0.2, 0.3}, {285.00000000000006, 285},
	{249.995, 250}, {0.004, 0}, {0.005, 0.01}, {1e-7, 0}, {123456789.125, 123456789.13}, {100, 100},
	{4.35, 4.35}, {19.99, 19.99}, {0.285 * 1000, 285}, {1.015, 1.02}, {8.345, 8.35}, {0, 0},
	{-1.005, -1.01}, {-0.004, 0},
}

func TestRoundCentsIsDecimalHalfUp(t *testing.T) {
	for _, c := range roundCentsCases {
		if got := RoundCents(c.in); got != c.want && !(c.want == 0 && got == 0) {
			t.Errorf("RoundCents(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	// the float product the engine used before rounds these down
	if math.Round(1.005*100)/100 == 1.01 {
		t.Log("platform computes 1.005*100 exactly; the old form would agree here")
	}
	for _, x := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := RoundCents(x); !(math.IsNaN(got) && math.IsNaN(x)) && got != x {
			t.Errorf("RoundCents(%v) = %v, want it unchanged", x, got)
		}
	}
	if got := RoundCents(1e300); got != 1e300 {
		t.Errorf("a value too large for cents must come back unchanged, got %v", got)
	}
	// every whole-cent amount is a fixed point
	for c := 0; c <= 200000; c++ {
		x := float64(c) / 100
		if RoundCents(x) != x {
			t.Fatalf("a whole-cent amount changed: %v -> %v", x, RoundCents(x))
		}
	}
}
