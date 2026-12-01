package lib

import (
	"math"
	"strconv"
	"strings"
)

// RoundCents rounds a dollar amount to whole cents, half up, on the amount's shortest decimal form
// (the digits a person would read, e.g. 1.005 is 1.01), not on the float product x*100, which turns
// 1.005 into 100.49999999999999 and rounds it down. Negative amounts round away from zero. NaN and
// infinities come back unchanged. web/src/lib/round-cents.ts does the same, and the two are tested
// against the same table (the golden cases in roundcents_test.go and round-cents.test.ts).
func RoundCents(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || x == 0 {
		return x
	}
	neg := x < 0
	s := strconv.FormatFloat(math.Abs(x), 'f', -1, 64) // shortest decimal that reads back as x; never an exponent
	whole, frac, _ := strings.Cut(s, ".")
	for len(frac) < 3 {
		frac += "0"
	}
	cents, err := strconv.ParseUint(whole+frac[:2], 10, 64)
	if err != nil {
		return x // too large to hold in cents: leave it for the maximum check to refuse
	}
	if frac[2] >= '5' {
		cents++
	}
	out := float64(cents) / 100
	if neg && cents != 0 { // never -0, which would print as "-0"
		out = -out
	}
	return out
}
