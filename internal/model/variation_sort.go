package model

import "fmt"

// variationPin names the term/engine row a per-term variation order-by reads.
// The alias encodes both (#844, #852), so the sort value must come from that
// row and no other.
//
// The pin is built only by nativeContainerSortExpr and nativeNSSortExpr, from
// the alias regex plus fixed term/engine maps — never from raw request input.
type variationPin struct {
	Term   string
	Engine string
}

// onClause renders the predicate that pins a LEFT JOINed recommendation row to
// the alias's term/engine. It belongs inside the JOIN's ON clause, never in a
// WHERE: a WHERE on the left-joined table evaluates to NULL for keys without
// that row, which turns the LEFT JOIN back into an inner join and silently
// drops them while the count still includes them (#996).
func (p *variationPin) onClause(alias string) (string, []interface{}) {
	return fmt.Sprintf("%s.term = ? AND %s.engine = ?", alias, alias),
		[]interface{}{p.Term, p.Engine}
}

// caseExpr renders a sort value that is non-NULL only on the pinned row.
//
// DISTINCT ON paths cannot filter rows — they must keep keys without the pin —
// so they order by this expression with NULLS LAST: the pinned row sorts first
// on every direction, DISTINCT ON picks it, and a key without the pinned row
// gets a NULL sort value instead of disappearing (#996).
func (p *variationPin) caseExpr(alias, col string) string {
	return fmt.Sprintf(
		"CASE WHEN %s.term = '%s' AND %s.engine = '%s' THEN %s END",
		alias, p.Term, alias, p.Engine, col,
	)
}
