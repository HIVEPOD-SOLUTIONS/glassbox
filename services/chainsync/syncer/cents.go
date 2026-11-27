package syncer

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"glassbox/lib"
)

// USDToCents converts a USD figure from a log record to the contract's integer cents EXACTLY. The
// figure is first written the way the record was signed (the shortest round-trip decimal, as
// lib.JSONNumber does), and that text must be a plain decimal with at most two fractional digits.
// So 180.5 is 18050 cents, while 0.1+0.2 (0.30000000000000004), 1e-7, 12.345, a negative or a NaN
// are refused rather than rounded: a cap that is silently a cent off is a different cap.
func USDToCents(f float64) (uint64, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, errors.New("not a finite number")
	}
	s, err := lib.JSONNumber(f)
	if err != nil {
		return 0, err
	}
	return ParseUSDCents(s)
}

// ParseUSDCents parses a plain decimal ("180", "180.5", "0.05") into cents. Signs, exponents,
// more than two fractional digits and overflow are errors.
func ParseUSDCents(s string) (uint64, error) {
	if s == "" || strings.ContainsAny(s, "eE+- ") {
		return 0, fmt.Errorf("%q is not a plain non-negative decimal", s)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" && frac == "" || len(frac) > 2 {
		return 0, fmt.Errorf("%q is not a decimal with at most 2 fractional digits (whole cents only)", s)
	}
	for len(frac) < 2 {
		frac += "0"
	}
	if whole == "" {
		whole = "0"
	}
	w, err := strconv.ParseUint(whole, 10, 64)
	if err != nil || w > (math.MaxUint64-99)/100 {
		return 0, fmt.Errorf("%q is not a decimal that fits", s)
	}
	f, err := strconv.ParseUint(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a decimal", s)
	}
	return w*100 + f, nil
}
