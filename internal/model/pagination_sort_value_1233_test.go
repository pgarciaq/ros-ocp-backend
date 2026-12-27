package model

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1233 D8: JSON integer cursor keys must stay exact. Decoding through
// float64 collapses adjacent integers above 2^53 and makes a keyset seek
// revisit or skip rows.
func TestTask10DecodePaginationSortValueIntegerFirst(t *testing.T) {
	const (
		above2p53     = int64(9007199254740993) // 2^53 + 1
		nextAbove2p53 = int64(9007199254740994) // 2^53 + 2
	)

	for _, tc := range []struct {
		name string
		raw  string
		want any
	}{
		{name: "small integer", raw: `42`, want: int64(42)},
		{name: "negative integer", raw: `-9007199254740993`, want: -above2p53},
		{name: "2^53 plus one", raw: `9007199254740993`, want: above2p53},
		{name: "2^53 plus two", raw: `9007199254740994`, want: nextAbove2p53},
		{name: "max int64", raw: `9223372036854775807`, want: int64(math.MaxInt64)},
		{name: "decimal keeps legacy float behavior", raw: `1.25`, want: float64(1.25)},
		{name: "exponent keeps legacy float behavior", raw: `1e3`, want: float64(1000)},
		{name: "timestamp string keeps time behavior", raw: `"2026-01-02T03:04:05Z"`, want: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{name: "plain string", raw: `"ns-a"`, want: "ns-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodePaginationSortValue(json.RawMessage(tc.raw))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.IsType(t, tc.want, got)
		})
	}

	for _, raw := range []string{
		`9223372036854775808`, // MaxInt64 + 1: an integer literal, not a float
		`-9223372036854775809`,
		`1e9999`,
	} {
		t.Run("reject out-of-range "+raw, func(t *testing.T) {
			_, err := DecodePaginationSortValue(json.RawMessage(raw))
			require.Error(t, err)
		})
	}
}
