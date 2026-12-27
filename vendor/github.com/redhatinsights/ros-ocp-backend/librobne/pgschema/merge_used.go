// Package pgschema builds the SQL fragments shared by quota presence writers.
// It is deliberately SQL-only: expressions are trusted repository fragments,
// never user input, and no database handle or product package is imported.
package pgschema

import (
	"fmt"
	"strings"
)

// UsedKnownExpr reports whether valueExpr is a known observation under the
// row's used-semantics marker. Presence-v1 treats every non-NULL value as
// known; legacy treats only positive values as known.
func UsedKnownExpr(valueExpr, semanticsExpr string) string {
	return fmt.Sprintf("((%[1]s = 1 AND %[2]s IS NOT NULL) OR (%[1]s = 0 AND %[2]s > 0))",
		semanticsExpr, valueExpr)
}

// MergeUsedExpr mirrors quota.MergeUsed in SQL. Unknown is absorbing: if
// either operand is unknown (legacy zero/NULL or presence-v1 NULL), the result
// is SQL NULL. Numeric max applies only when both operands are known.
func MergeUsedExpr(existingValue, incomingValue, existingSemantics, incomingSemantics string) string {
	existingKnown := UsedKnownExpr(existingValue, existingSemantics)
	incomingKnown := UsedKnownExpr(incomingValue, incomingSemantics)
	return fmt.Sprintf("CASE WHEN %s AND %s THEN GREATEST(%s, %s) ELSE NULL END",
		existingKnown, incomingKnown, existingValue, incomingValue)
}

// MergeUsedSemanticsExpr advances provenance from legacy to presence-v1. It
// is only valid for full-row writers whose value/mask assignments are emitted
// in the same statement.
func MergeUsedSemanticsExpr(existingSemantics, incomingSemantics string) string {
	return fmt.Sprintf("GREATEST(%s, %s)", existingSemantics, incomingSemantics)
}

// MergeUsedInputMaskExpr retains the union of per-resource applicability
// bits. Value and marker transitions must still be emitted in the same
// statement; this helper never substitutes an inferred mask for values.
func MergeUsedInputMaskExpr(existingMask, incomingMask string) string {
	return fmt.Sprintf("(%s | %s)", existingMask, incomingMask)
}

// UsedResourceBit maps one used-value SQL expression to its input-mask bit.
// The expressions are trusted repository fragments, never user input.
type UsedResourceBit struct {
	ValueExpr string
	Bit       int
}

// MergeUsedInputMaskWithLegacyPositiveExpr preserves per-resource
// applicability when an existing legacy row transitions to presence-v1.
// Legacy positive is evidence that the resource applied even when the value
// merge becomes unknown/NULL; legacy zero, NULL, and negative are not. The
// derivation is deliberately gated to existing semantics 0 -> incoming
// semantics 1. Other mask combinations remain the ordinary union.
//
// The caller must emit this expression in the same statement as the value and
// semantics transitions. No rows are read into Go and no second UPDATE is
// needed.
func MergeUsedInputMaskWithLegacyPositiveExpr(
	existingMask, incomingMask, existingSemantics, incomingSemantics string,
	resources []UsedResourceBit,
) string {
	legacyBits := make([]string, 0, len(resources))
	for _, resource := range resources {
		legacyBits = append(legacyBits, fmt.Sprintf(
			"CASE WHEN %s > 0 THEN %d ELSE 0 END",
			resource.ValueExpr, resource.Bit,
		))
	}
	derived := "0"
	if len(legacyBits) > 0 {
		derived = strings.Join(legacyBits, " | ")
	}
	return fmt.Sprintf(
		"CAST(%s | CASE WHEN %s = 0 AND %s = 1 THEN (%s) ELSE 0 END AS SMALLINT)",
		MergeUsedInputMaskExpr(existingMask, incomingMask),
		existingSemantics, incomingSemantics, derived,
	)
}
