package money

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// MoneyAmount is the structured monetary value returned by ROS API responses.
// Cents caches the integer cents value to avoid string→float64 round-trips
// during currency conversion; it is never serialized.
type MoneyAmount struct {
	Value string `json:"value"`
	Units string `json:"units"`
	Cents int64  `json:"-"`
}

// FormatCentsToAmount converts integer cents to a MoneyAmount with two decimal places.
// Formatting uses integer division and remainder only (no float64) to avoid rounding errors.
//
// Note: math.MinInt64 would overflow on negation (uint64(-MinInt64) wraps).
// This is safe in practice because savings values are bounded well below
// MaxInt64 (see CPUSavingsMicroCents worst-case test).
func FormatCentsToAmount(cents int64, currency string) MoneyAmount {
	if currency == "" {
		currency = DefaultCurrency
	}
	sign := ""
	magnitude := uint64(cents) //nolint:gosec // G115: negativity guarded by cents < 0 branch above
	if cents < 0 {
		sign = "-"
		magnitude = uint64(-cents)
	}
	dollars := magnitude / 100
	remainder := magnitude % 100
	return MoneyAmount{
		Value: fmt.Sprintf("%s%d.%02d", sign, dollars, remainder),
		Units: currency,
		Cents: cents,
	}
}

// FormatCentsToAmountPtr converts nullable cents to a MoneyAmount pointer.
func FormatCentsToAmountPtr(cents *int64, currency string) *MoneyAmount {
	if cents == nil {
		return nil
	}
	s := FormatCentsToAmount(*cents, currency)
	return &s
}

// FormatUSDToAmount converts a USD float (already in dollars) to a MoneyAmount.
//
// Value is derived from the rounded cents instead of formatting the float
// directly (#1079): fmt's %.2f rounds an exact half-cent tie to even while
// math.Round rounds it away from zero, so a tie produced a Value one cent away
// from the Cents the same MoneyAmount carried. One conversion now feeds both
// output forms, so they cannot disagree.
func FormatUSDToAmount(usd float64, currency string) MoneyAmount {
	return FormatCentsToAmount(int64(math.Round(usd*100)), currency)
}

// FormatUSDPtrToAmountPtr converts nullable float32 USD to a MoneyAmount pointer.
func FormatUSDPtrToAmountPtr(usd *float32, currency string) *MoneyAmount {
	if usd == nil {
		return nil
	}
	s := FormatUSDToAmount(float64(*usd), currency)
	return &s
}

// PatchUnits overwrites the Units field on a MoneyAmount pointer if non-nil.
func PatchUnits(m *MoneyAmount, currency string) {
	if m != nil && currency != "" {
		m.Units = currency
	}
}

// ParseCentsFromAmount returns the integer cents value for a MoneyAmount.
// When the Cents field was populated by a formatter (FormatCentsToAmount,
// FormatUSDToAmount), it is returned directly — avoiding a string→float64
// round-trip. For hand-built or deserialized MoneyAmounts where Cents is
// zero but Value is non-empty and non-zero, it falls back to parsing.
func ParseCentsFromAmount(m *MoneyAmount) int64 {
	if m == nil || m.Value == "" {
		return 0
	}
	if m.Cents != 0 {
		return m.Cents
	}
	f, err := strconv.ParseFloat(m.Value, 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(f * 100))
}

// SetAmountFromCents updates a MoneyAmount's Value and Cents from an int64 cents value.
func SetAmountFromCents(m *MoneyAmount, cents int64) {
	if m == nil {
		return
	}
	sign := ""
	magnitude := uint64(cents) //nolint:gosec // G115: negativity guarded by cents < 0 branch above
	if cents < 0 {
		sign = "-"
		magnitude = uint64(-cents)
	}
	dollars := magnitude / 100
	remainder := magnitude % 100
	m.Value = fmt.Sprintf("%s%d.%02d", sign, dollars, remainder)
	m.Cents = cents
}

// SplitDollarsAndCents splits a decimal dollars string ("12.34") into whole
// dollars and cents.
//
// The fraction is normalized to two digits, so "12.5" is (12, 50) — reading
// the fraction raw returns 5 and renders $12.05, a tenfold error on the
// fraction (#1079). More than two fraction digits is an error rather than a
// silent truncation or an undocumented rounding; non-numeric input is an error
// instead of a zero produced by an ignored ParseInt result.
//
// An optional leading sign belongs to the whole-dollar portion only: "+12.50"
// is (12, 50), and a negative value carries its sign on dollars (dollars = -12,
// remainder = 50 for "-12.50"). The fraction is digits only and the remainder
// is always non-negative, so a signed fraction such as "12.+5" is an error.
func SplitDollarsAndCents(value string) (dollars int64, remainder int64, err error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, 0, nil
	}
	parts := strings.SplitN(value, ".", 2)
	dollars, err = strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid dollars in %q: %w", value, err)
	}
	if len(parts) == 1 {
		return dollars, 0, nil
	}
	fraction := parts[1]
	if fraction == "" {
		return 0, 0, fmt.Errorf("invalid amount %q: empty fraction", value)
	}
	if strings.IndexFunc(fraction, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, 0, fmt.Errorf("invalid amount %q: fraction must contain digits only", value)
	}
	if len(fraction) > 2 {
		return 0, 0, fmt.Errorf(
			"invalid amount %q: more than two fraction digits has no rounding policy", value)
	}
	if len(fraction) == 1 {
		fraction += "0"
	}
	remainder, err = strconv.ParseInt(fraction, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid fraction in %q: %w", value, err)
	}
	return dollars, remainder, nil
}
