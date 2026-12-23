package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hourlyWindowContext(rawQuery string) echo.Context {
	e := echo.New()
	target := "/"
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	return e.NewContext(req, httptest.NewRecorder())
}

// A present-but-unusable days value must not fall through to the default or
// term-derived window. Each case names the exact 400 message the caller needs.
func TestResolveHourlyDaysRejectsInvalidSuppliedValues(t *testing.T) {
	const valid = " (valid: positive integer >= 1; values above 90 are capped at 90)"

	tests := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "flat non-numeric",
			query: "days=abc",
			want:  `invalid days value: "abc"` + valid,
		},
		{
			name:  "flat zero",
			query: "days=0",
			want:  `invalid days value: "0"` + valid,
		},
		{
			name:  "flat negative",
			query: "days=-3",
			want:  `invalid days value: "-3"` + valid,
		},
		{
			name:  "flat fractional",
			query: "days=1.5",
			want:  `invalid days value: "1.5"` + valid,
		},
		{
			name:  "flat empty",
			query: "days=",
			want:  `invalid days value: ""` + valid,
		},
		{
			name:  "flat bare key",
			query: "days",
			want:  `invalid days value: ""` + valid,
		},
		{
			name:  "flat whitespace",
			query: "days=%20%20",
			want:  `invalid days value: "  "` + valid,
		},
		{
			name:  "flat comma list is not a scalar integer",
			query: "days=7,14",
			want:  `invalid days value: "7,14"` + valid,
		},
		{
			name:  "flat empty first repeated value",
			query: "days=&days=7",
			want:  `invalid days value: ""` + valid,
		},
		{
			name:  "filter non-numeric",
			query: "filter[days]=abc",
			want:  `invalid filter[days] value: "abc"` + valid,
		},
		{
			name:  "filter zero",
			query: "filter[days]=0",
			want:  `invalid filter[days] value: "0"` + valid,
		},
		{
			name:  "filter negative",
			query: "filter[days]=-3",
			want:  `invalid filter[days] value: "-3"` + valid,
		},
		{
			name:  "filter fractional",
			query: "filter[days]=1.5",
			want:  `invalid filter[days] value: "1.5"` + valid,
		},
		{
			name:  "filter whitespace",
			query: "filter[days]=%20%20",
			want:  `invalid filter[days] value: "  "` + valid,
		},
		{
			name:  "filter comma list is not a scalar integer",
			query: "filter[days]=7,14",
			want:  `invalid filter[days] value: "7,14"` + valid,
		},
		{
			name:  "filter empty",
			query: "filter[days]=",
			want:  `invalid filter[days] value: ""` + valid,
		},
		{
			name:  "filter empty first repeated value",
			query: "filter[days]=&filter[days]=7",
			want:  `invalid filter[days] value: ""` + valid,
		},
		{
			name:  "filter bare key",
			query: "filter[days]",
			want:  `invalid filter[days] value: ""` + valid,
		},
		{
			name:  "invalid bracket value is not hidden by valid flat winner",
			query: "days=7&filter[days]=abc",
			want:  `invalid filter[days] value: "abc"` + valid,
		},
		{
			name:  "invalid flat value is not hidden by valid bracket value",
			query: "days=abc&filter[days]=7",
			want:  `invalid days value: "abc"` + valid,
		},
		{
			name:  "empty flat value is not hidden by valid bracket value",
			query: "days=&filter[days]=7",
			want:  `invalid days value: ""` + valid,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := hourlyWindowContext(tt.query)
			_, err := resolveHourlyDays(c, context.Background(), nil, "org-test", "vm")
			require.Error(t, err)
			assert.Equal(t, tt.want, err.Error())
		})
	}
}

// Valid values keep their existing meaning, including the flat spelling's
// precedence and the separate 90-day clamp.
func TestResolveHourlyDaysValidValuesAndPrecedence(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  int
	}{
		{name: "absent keeps default", query: "", want: 14},
		{name: "flat", query: "days=7", want: 7},
		{name: "filter", query: "filter[days]=7", want: 7},
		{name: "flat wins over filter", query: "days=7&filter[days]=30", want: 7},
		{name: "flat wins when wider", query: "days=30&filter[days]=7", want: 30},
		{name: "flat cap", query: "days=999", want: 90},
		{name: "filter cap", query: "filter[days]=999", want: 90},
		{
			name:  "positive integer larger than the platform int still caps",
			query: "days=9999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999",
			want:  90,
		},
		{name: "surrounding whitespace", query: "days=%207%20", want: 7},
		{name: "first repeated flat value", query: "days=7&days=abc", want: 7},
		{name: "first repeated filter value", query: "filter[days]=7&filter[days]=abc", want: 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := hourlyWindowContext(tt.query)
			days, err := resolveHourlyDays(c, context.Background(), nil, "org-test", "vm")
			require.NoError(t, err)
			assert.Equal(t, tt.want, days)
		})
	}
}
