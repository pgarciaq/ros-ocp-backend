package quota

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUsedValueZeroValueIsUnknown(t *testing.T) {
	var u UsedValue
	assert.False(t, u.Known, "zero UsedValue must be unknown, not observed zero")
	assert.Equal(t, int64(0), u.Value)
	assert.Nil(t, u.Ptr(), "unknown must not expose a pointer to zero")
	raw, err := json.Marshal(u)
	require.NoError(t, err)
	assert.Equal(t, "null", string(raw), "zero UsedValue must marshal as null, never 0")
}

func TestKnownUsedZeroIsObservedZero(t *testing.T) {
	u := KnownUsed(0)
	assert.True(t, u.Known)
	assert.Equal(t, int64(0), u.Value)
	ptr := u.Ptr()
	require.NotNil(t, ptr)
	assert.Equal(t, int64(0), *ptr)
	raw, err := json.Marshal(u)
	require.NoError(t, err)
	assert.Equal(t, "0", string(raw), "observed zero must be distinguishable from unknown")
}

func TestUsedInputMaskPerResource(t *testing.T) {
	bits := []UsedInputMask{
		UsedInputCPURequest,
		UsedInputCPULimit,
		UsedInputMemoryRequest,
		UsedInputMemoryLimit,
		UsedInputStorageRequest,
		UsedInputPods,
		UsedInputObjectCount,
	}
	var zero UsedInputMask
	assert.False(t, zero.Any())
	for i, bit := range bits {
		assert.NotZero(t, bit)
		assert.True(t, bit.Any())
		assert.True(t, bit.Has(bit))
		assert.Equal(t, bit, bit.With(bit), "With must be idempotent")
		for j, other := range bits {
			if i != j {
				assert.False(t, bit.Has(other), "resource bits must be independent")
			}
		}
	}
	combined := UsedInputCPURequest.With(UsedInputMemoryLimit).With(UsedInputObjectCount)
	assert.True(t, combined.Has(UsedInputCPURequest))
	assert.True(t, combined.Has(UsedInputMemoryLimit))
	assert.True(t, combined.Has(UsedInputObjectCount))
	assert.False(t, combined.Has(UsedInputPods))
	assert.Equal(t, combined, combined.With(UsedInputCPURequest))
}

func TestMergeUsedTruthTable(t *testing.T) {
	unknown := UnknownUsed()
	zero := KnownUsed(0)
	seven := KnownUsed(7)
	cases := []struct {
		name string
		a, b UsedValue
		want UsedValue
	}{
		{"unknown_unknown", unknown, unknown, unknown},
		{"unknown_zero", unknown, zero, unknown},
		{"zero_unknown", zero, unknown, unknown},
		{"unknown_seven", unknown, seven, unknown},
		{"seven_unknown", seven, unknown, unknown},
		{"zero_zero", zero, zero, zero},
		{"zero_seven", zero, seven, seven},
		{"seven_zero", seven, zero, seven},
		{"seven_seven", seven, seven, seven},
	}
	operands := []UsedValue{unknown, zero, seven}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeUsed(tc.a, tc.b)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, got, MergeUsed(tc.b, tc.a), "MergeUsed must be commutative")
		})
	}
	for _, x := range operands {
		assert.Equal(t, x, MergeUsed(x, x), "MergeUsed must be idempotent")
		for _, y := range operands {
			for _, z := range operands {
				left := MergeUsed(MergeUsed(x, y), z)
				right := MergeUsed(x, MergeUsed(y, z))
				assert.Equal(t, left, right, "MergeUsed must be associative")
			}
		}
	}
}

func TestMergeUsedDistinctValuesBothOrdersAndRetry(t *testing.T) {
	low, high := KnownUsed(3), KnownUsed(9)
	assert.Equal(t, high, MergeUsed(low, high))
	assert.Equal(t, high, MergeUsed(high, low))
	assert.Equal(t, high, MergeUsed(MergeUsed(low, high), high), "known retry must be idempotent")
	assert.Equal(t, low, MergeUsed(MergeUsed(low, low), low))

	unknown := UnknownUsed()
	assert.Equal(t, unknown, MergeUsed(MergeUsed(high, unknown), high),
		"a later known retry must not heal an unknown aggregate")
	assert.Equal(t, unknown, MergeUsed(high, MergeUsed(unknown, low)))
}

func TestMergeUsedNegativeKnownOperands(t *testing.T) {
	negThree, negSeven := KnownUsed(-3), KnownUsed(-7)
	assert.Equal(t, negThree, MergeUsed(negThree, negSeven),
		"both known: numeric max must not clamp negatives to zero")
	assert.Equal(t, negThree, MergeUsed(negSeven, negThree),
		"both known: numeric max must be order-independent for negatives")
	assert.Equal(t, negThree, MergeUsed(negThree, negThree),
		"negative known merge must be idempotent")
	assert.Equal(t, negSeven, MergeUsed(negSeven, negSeven),
		"negative known merge must be idempotent")
	assert.Equal(t, negThree, MergeUsed(MergeUsed(negThree, negSeven), negSeven),
		"retrying a negative max must remain idempotent")
}

func TestUsedFromStoredLegacyAndPresenceV1(t *testing.T) {
	neg := int64(-3)
	zero := int64(0)
	pos := int64(12)
	cases := []struct {
		name string
		v    *int64
		sem  UsedSemantics
		want UsedValue
	}{
		{"LegacyNil", nil, UsedSemanticsLegacy, UnknownUsed()},
		{"LegacyNegative", &neg, UsedSemanticsLegacy, UnknownUsed()},
		{"LegacyZero", &zero, UsedSemanticsLegacy, UnknownUsed()},
		{"LegacyPositive", &pos, UsedSemanticsLegacy, KnownUsed(12)},
		{"PresenceNil", nil, UsedSemanticsPresenceV1, UnknownUsed()},
		{"PresenceNegative", &neg, UsedSemanticsPresenceV1, KnownUsed(-3)},
		{"PresenceZero", &zero, UsedSemanticsPresenceV1, KnownUsed(0)},
		{"PresencePositive", &pos, UsedSemanticsPresenceV1, KnownUsed(12)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := UsedFromStored(tc.v, tc.sem)
			assert.Equal(t, tc.want, got)
		})
	}
	assert.False(t, UsedFromStored(&zero, UsedSemanticsLegacy).Known,
		"legacy zero is ambiguous and must not become observed zero")
	assert.Equal(t, KnownUsed(0), UsedFromStored(&zero, UsedSemanticsPresenceV1),
		"presence-v1 zero is an observed zero")
}

func TestUsedValueJSONPresence(t *testing.T) {
	var nilOwner *UsedValue
	b, err := json.Marshal(nilOwner)
	require.NoError(t, err)
	assert.Equal(t, "null", string(b))

	b, err = json.Marshal(UnknownUsed())
	require.NoError(t, err)
	assert.Equal(t, "null", string(b), "non-nil unknown must be null, never 0")

	b, err = json.Marshal(KnownUsed(0))
	require.NoError(t, err)
	assert.Equal(t, "0", string(b))

	b, err = json.Marshal(KnownUsed(9))
	require.NoError(t, err)
	assert.Equal(t, "9", string(b))

	type owner struct {
		Used *UsedValue `json:"used,omitempty"`
	}
	b, err = json.Marshal(owner{Used: nil})
	require.NoError(t, err)
	assert.Equal(t, `{}`, string(b), "nil owner with omitempty must be omitted")

	unknown := UnknownUsed()
	b, err = json.Marshal(owner{Used: &unknown})
	require.NoError(t, err)
	assert.Equal(t, `{"used":null}`, string(b), "non-nil unknown must be explicit null")

	zero := KnownUsed(0)
	b, err = json.Marshal(owner{Used: &zero})
	require.NoError(t, err)
	assert.Equal(t, `{"used":0}`, string(b), "known zero must be explicit 0")
}

func TestUsedValueJSONRoundTrip(t *testing.T) {
	values := []UsedValue{
		UnknownUsed(),
		KnownUsed(0),
		KnownUsed(9),
		KnownUsed(-9),
		KnownUsed(math.MaxInt64),
		KnownUsed(math.MinInt64),
	}
	for _, want := range values {
		raw, err := json.Marshal(want)
		require.NoError(t, err)
		var got UsedValue
		require.NoError(t, json.Unmarshal(raw, &got))
		assert.Equal(t, want, got)
	}

	var u UsedValue
	require.NoError(t, json.Unmarshal([]byte("null"), &u))
	assert.Equal(t, UnknownUsed(), u)
	require.NoError(t, json.Unmarshal([]byte("0"), &u))
	assert.Equal(t, KnownUsed(0), u)

	rejected := []string{
		`"1"`, `true`, `false`, `1.5`, `1e3`, `{}`, `[]`, `1 2`, `01`, `+1`, `-`, ``, " \n", `null null`,
	}
	for _, raw := range rejected {
		t.Run("reject_"+raw, func(t *testing.T) {
			var got UsedValue
			err := json.Unmarshal([]byte(raw), &got)
			assert.Error(t, err, "must reject %q", raw)
		})
	}

	var direct UsedValue
	assert.Error(t, direct.UnmarshalJSON([]byte("1 2")), "trailing tokens must fail")
	assert.Error(t, direct.UnmarshalJSON([]byte("1.5")), "fractions must fail")
	assert.Error(t, direct.UnmarshalJSON([]byte(`"1"`)), "strings must fail")
}
