package quota

import (
	"bytes"
	"fmt"
	"strconv"
)

// UsedSemantics identifies how stored used values must be interpreted.
// The zero value is legacy: only positive values are known observations.
type UsedSemantics int16

const (
	UsedSemanticsLegacy     UsedSemantics = 0
	UsedSemanticsPresenceV1 UsedSemantics = 1
)

// UsedInputMask records which used inputs were applicable/present for a
// snapshot. Bits are independent: one resource may be present while another
// is absent.
type UsedInputMask uint16

const (
	UsedInputCPURequest UsedInputMask = 1 << iota
	UsedInputCPULimit
	UsedInputMemoryRequest
	UsedInputMemoryLimit
	UsedInputStorageRequest
	UsedInputPods
	UsedInputObjectCount // internal only
)

// Has reports whether every bit in bit is set in m.
func (m UsedInputMask) Has(bit UsedInputMask) bool {
	return m&bit == bit
}

// Any reports whether at least one used input bit is set.
func (m UsedInputMask) Any() bool {
	return m != 0
}

// Int16 returns the database representation of the mask. The schema constrains
// masks to the seven defined low bits (0..127), so the conversion cannot wrap.
func (m UsedInputMask) Int16() int16 {
	return int16(m) //nolint:gosec // G115: persisted masks are constrained to bits 0..6
}

// UsedInputMaskFromInt16 reconstructs a mask from its SMALLINT database
// representation. The schema check constraint bounds stored masks to 0..127.
func UsedInputMaskFromInt16(v int16) UsedInputMask {
	return UsedInputMask(v) //nolint:gosec // G115: chk_used_input_mask_range bounds v to 0..127
}

// With returns m with bit set. It is idempotent.
func (m UsedInputMask) With(bit UsedInputMask) UsedInputMask {
	return m | bit
}

// UsedValue is a used observation with explicit presence. The zero value is
// unknown; KnownUsed(0) is an observed zero. There is no -1 sentinel.
type UsedValue struct {
	Value int64
	Known bool
}

// KnownUsed returns an observed value, including an observed zero.
func KnownUsed(v int64) UsedValue {
	return UsedValue{Value: v, Known: true}
}

// UnknownUsed returns a used value with no observation.
func UnknownUsed() UsedValue {
	return UsedValue{}
}

// UsedFromStored interprets a stored used value using its row's semantics.
// PresenceV1 treats every non-NULL value (including zero) as known. Legacy
// treats only positive values as known; zero, NULL, and negative values are
// ambiguous and remain unknown.
func UsedFromStored(v *int64, semantics UsedSemantics) UsedValue {
	if v == nil {
		return UnknownUsed()
	}
	if semantics == UsedSemanticsPresenceV1 {
		return KnownUsed(*v)
	}
	if *v > 0 {
		return KnownUsed(*v)
	}
	return UnknownUsed()
}

// Ptr returns a pointer to the observed value, or nil when unknown.
func (u UsedValue) Ptr() *int64 {
	if !u.Known {
		return nil
	}
	v := u.Value
	return &v
}

// MarshalJSON emits null for unknown and a JSON integer for a known value.
func (u UsedValue) MarshalJSON() ([]byte, error) {
	if !u.Known {
		return []byte("null"), nil
	}
	return strconv.AppendInt(nil, u.Value, 10), nil
}

// UnmarshalJSON accepts only null (unknown) or a JSON integer (known).
// Strings, booleans, fractions, exponents, and trailing tokens are rejected.
func (u *UsedValue) UnmarshalJSON(data []byte) error {
	raw := bytes.TrimSpace(data)
	if bytes.Equal(raw, []byte("null")) {
		*u = UnknownUsed()
		return nil
	}
	if !isJSONInteger(raw) {
		return fmt.Errorf("quota: UsedValue must be null or a JSON integer, got %q", string(raw))
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("quota: invalid UsedValue integer %q: %w", string(raw), err)
	}
	*u = KnownUsed(v)
	return nil
}

func isJSONInteger(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	i := 0
	if raw[0] == '-' {
		i++
		if i == len(raw) {
			return false
		}
	}
	if raw[i] == '0' {
		return i+1 == len(raw)
	}
	if raw[i] < '1' || raw[i] > '9' {
		return false
	}
	for ; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

// MergeUsed merges two observations. Unknown is absorbing: if either operand
// is unknown the result is unknown. Numeric max applies only when both are
// known. The operation is commutative, associative, and idempotent.
func MergeUsed(a, b UsedValue) UsedValue {
	if !a.Known || !b.Known {
		return UnknownUsed()
	}
	if a.Value >= b.Value {
		return KnownUsed(a.Value)
	}
	return KnownUsed(b.Value)
}
