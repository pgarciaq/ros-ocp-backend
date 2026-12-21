package money

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatCentsToAmount(t *testing.T) {
	obj := FormatCentsToAmount(123456, "USD")
	assert.Equal(t, "1234.56", obj.Value)
	assert.Equal(t, "USD", obj.Units)
	assert.Equal(t, int64(123456), obj.Cents, "Cents field should be populated")
}

func TestFormatCentsToAmount_exactValues(t *testing.T) {
	obj := FormatCentsToAmount(199, "USD")
	assert.Equal(t, "1.99", obj.Value)
}

func TestFormatCentsToAmount_negative(t *testing.T) {
	obj := FormatCentsToAmount(-105, "USD")
	assert.Equal(t, "-1.05", obj.Value)
	assert.Equal(t, int64(-105), obj.Cents, "Cents field should preserve sign")
}

func TestFormatCentsToAmount_largeValueAvoidsFloatRounding(t *testing.T) {
	// 1999999999999 cents would lose precision with float64 division.
	obj := FormatCentsToAmount(1999999999999, "USD")
	assert.Equal(t, "19999999999.99", obj.Value)
}

func TestFormatCentsToAmount_singleCent(t *testing.T) {
	obj := FormatCentsToAmount(1, "USD")
	assert.Equal(t, "0.01", obj.Value)
}

func TestFormatCentsToAmount_negativeSingleCent(t *testing.T) {
	obj := FormatCentsToAmount(-1, "USD")
	assert.Equal(t, "-0.01", obj.Value)
}

func TestFormatUSDPtrToAmountPtr(t *testing.T) {
	v := float32(12.5)
	obj := FormatUSDPtrToAmountPtr(&v, "USD")
	require.NotNil(t, obj)
	assert.Equal(t, "12.50", obj.Value)
	assert.Equal(t, "USD", obj.Units)
	assert.Nil(t, FormatUSDPtrToAmountPtr(nil, "USD"))
}

func TestFormatCentsToAmount_zeroCents(t *testing.T) {
	obj := FormatCentsToAmount(0, "")
	assert.Equal(t, "0.00", obj.Value)
	assert.Equal(t, DefaultCurrency, obj.Units)
}

func TestFormatUSDToAmount(t *testing.T) {
	obj := FormatUSDToAmount(12.34, "EUR")
	assert.Equal(t, "12.34", obj.Value)
	assert.Equal(t, "EUR", obj.Units)
	assert.Equal(t, int64(1234), obj.Cents, "Cents field should be populated from float")
}

// #1079: the string form and the cents must come from one conversion. An exact
// half-cent tie is the row that used to split them: fmt's %.2f rounds to even
// ("12.12") while math.Round rounds away from zero (1213).
func TestFormatUSDToAmount_valueAgreesWithCents(t *testing.T) {
	tests := []struct {
		name  string
		usd   float64
		want  string
		cents int64
	}{
		{"half-cent tie", 12.125, "12.13", 1213},
		{"half-cent tie negative", -12.125, "-12.13", -1213},
		{"sub-cent tie rounds up", 0.005, "0.01", 1},
		{"below the tie", 12.344999, "12.34", 1234},
		{"one decimal", 12.5, "12.50", 1250},
		{"zero", 0, "0.00", 0},
		{"large value", 1234567.89, "1234567.89", 123456789},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatUSDToAmount(tc.usd, "USD")
			assert.Equal(t, tc.want, got.Value)
			assert.Equal(t, tc.cents, got.Cents)
			assert.Equal(t, got.Cents, ParseCentsFromAmount(&got),
				"the rendered Value must parse back to the Cents it carries")
			assert.Equal(t, FormatCentsToAmount(tc.cents, "USD").Value, got.Value,
				"Value must be the canonical formatting of Cents")
		})
	}
}

func TestPatchUnits(t *testing.T) {
	ma := &MoneyAmount{Value: "12.34", Units: "USD"}
	PatchUnits(ma, "EUR")
	assert.Equal(t, "EUR", ma.Units)
	assert.Equal(t, "12.34", ma.Value)
}

func TestPatchUnits_Nil(t *testing.T) {
	PatchUnits(nil, "EUR")
}

func TestPatchUnits_EmptyCurrency(t *testing.T) {
	ma := &MoneyAmount{Value: "1.00", Units: "USD"}
	PatchUnits(ma, "")
	assert.Equal(t, "USD", ma.Units)
}

func TestParseCentsFromAmount(t *testing.T) {
	tests := []struct {
		name  string
		input *MoneyAmount
		want  int64
	}{
		{"nil", nil, 0},
		{"empty value", &MoneyAmount{Value: ""}, 0},
		{"zero", &MoneyAmount{Value: "0.00"}, 0},
		{"positive", &MoneyAmount{Value: "12.34"}, 1234},
		{"negative", &MoneyAmount{Value: "-5.67"}, -567},
		{"single cent", &MoneyAmount{Value: "0.01"}, 1},
		{"no decimal", &MoneyAmount{Value: "100"}, 10000},
		{"large", &MoneyAmount{Value: "99999.99"}, 9999999},
		{"invalid", &MoneyAmount{Value: "abc"}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ParseCentsFromAmount(tc.input))
		})
	}
}

func TestParseCentsFromAmount_usesCache(t *testing.T) {
	m := FormatCentsToAmount(4567, "USD")
	assert.Equal(t, int64(4567), ParseCentsFromAmount(&m),
		"should return cached Cents without parsing")
}

func TestParseCentsFromAmount_fallbackForHandBuilt(t *testing.T) {
	m := &MoneyAmount{Value: "45.67", Units: "USD"}
	assert.Equal(t, int64(0), m.Cents, "hand-built MoneyAmount has zero Cents")
	assert.Equal(t, int64(4567), ParseCentsFromAmount(m),
		"should fall back to string parsing when Cents is 0")
}

func TestParseCentsFromAmount_zeroValueZeroCents(t *testing.T) {
	m := FormatCentsToAmount(0, "USD")
	assert.Equal(t, int64(0), ParseCentsFromAmount(&m))
}

func TestSetAmountFromCents_updatesCentsField(t *testing.T) {
	m := &MoneyAmount{Value: "0.00", Units: "USD"}
	SetAmountFromCents(m, 999)
	assert.Equal(t, "9.99", m.Value)
	assert.Equal(t, int64(999), m.Cents)
}

func TestSetAmountFromCents(t *testing.T) {
	tests := []struct {
		name  string
		cents int64
		want  string
	}{
		{"zero", 0, "0.00"},
		{"positive", 1234, "12.34"},
		{"negative", -567, "-5.67"},
		{"single cent", 1, "0.01"},
		{"large", 9999999, "99999.99"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &MoneyAmount{Value: "0.00", Units: "USD"}
			SetAmountFromCents(m, tc.cents)
			assert.Equal(t, tc.want, m.Value)
		})
	}
}

func TestSetAmountFromCents_Nil(t *testing.T) {
	SetAmountFromCents(nil, 100)
}

func BenchmarkParseCentsFromAmount_cached(b *testing.B) {
	m := FormatCentsToAmount(123456, "USD")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ParseCentsFromAmount(&m)
	}
}

func BenchmarkParseCentsFromAmount_fallback(b *testing.B) {
	m := &MoneyAmount{Value: "1234.56", Units: "USD"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ParseCentsFromAmount(m)
	}
}

// #1079: a one-digit fraction is 10x too small when parsed raw ("12.5" used to
// be remainder 5, i.e. $12.05), and malformed input used to read as zero
// because the ParseInt error was dropped.
func TestSplitDollarsAndCents(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		dollars int64
		cents   int64
		wantErr bool
	}{
		{"two digits", "12.34", 12, 34, false},
		{"one digit is fifty cents", "12.5", 12, 50, false},
		{"zero-padded fraction", "12.05", 12, 5, false},
		{"no fraction", "100", 100, 0, false},
		{"zero", "0.00", 0, 0, false},
		{"surrounding space", " 12.5 ", 12, 50, false},
		{"positive sign stays on dollars", "+12.50", 12, 50, false},
		{"negative keeps the sign on dollars", "-12.50", -12, 50, false},
		{"empty is zero", "", 0, 0, false},
		{"three fraction digits", "12.345", 0, 0, true},
		{"bare decimal point", "12.", 0, 0, true},
		{"non-numeric fraction", "12.x", 0, 0, true},
		{"plus in fraction", "12.+5", 0, 0, true},
		{"minus in fraction", "12.-5", 0, 0, true},
		{"plus zero fraction", "12.+0", 0, 0, true},
		{"minus zero fraction", "12.-0", 0, 0, true},
		{"non-numeric dollars", "abc", 0, 0, true},
		{"two decimal points", "12.3.4", 0, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dollars, cents, err := SplitDollarsAndCents(tc.input)
			if tc.wantErr {
				assert.Error(t, err, "malformed input must be rejected, not read as zero")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.dollars, dollars)
			assert.Equal(t, tc.cents, cents)
		})
	}
}
