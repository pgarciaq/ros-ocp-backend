package api

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// termFamilyCallArg maps a call that names a settings family to the argument
// index that carries it.
//
// Every one of these is a way the recommendation handlers pick their term table,
// so a pin that is checked against only some of them would pass on a route whose
// family is named by another.
var termFamilyCallArg = map[string]int{
	"LoadTermConfigCached":  3, // engine.LoadTermConfigCached(ctx, pool, orgID, "<family>")
	"LoadTermConfig":        3, // engine.LoadTermConfig(ctx, pool, orgID, "<family>")
	"DefaultTermsForPlugin": 0, // engine.DefaultTermsForPlugin("<family>")
	"TermStorageName":       0, // queryparams.TermStorageName("<family>", term)
	"resolveHourlyDays":     4, // resolveHourlyDays(c, ctx, pool, orgID, "<family>")
}

// TestQueryVocabulary_TermFamilyPinMatchesHandler is #1193's guard C: the family
// a route pins in queryvocab.Rule.TermFamily is a family its handler really
// loads.
//
// What it adds to TestOpenAPI_TermFamiliesAreTermProviders (kept, as the cheap
// necessary condition): that test only checked that a pinned name is *some*
// registered TermProvider. Every family in the table is registered, so the check
// could not fail — and it did not notice /namespaces pinned to the container
// family while its handler loads the namespace table (#1193, finding S04-04).
// The pin was wrong and the guard agreed with it.
//
// The pin also records how it is provable, because five term routes load no term
// table at all: they select a term key the stored response already carries
// (Rule.TermFamilySource == "response"). For those the assertion is the opposite
// one — no family literal may be reachable — which is what stops a route from
// drifting from "selects a stored key" to "loads a table" without the pin being
// revisited.
//
// Mutation: change a pin to a family the handler does not load (for example
// /namespaces back to "container") — this names the route, the pin and the
// families the handler does load. Change a "response" route's pin to "handler" —
// the reverse assertion names the route.
func TestQueryVocabulary_TermFamilyPinMatchesHandler(t *testing.T) {
	src := loadHandlerSource(t)

	checked, verified := 0, 0
	var violations []string

	for _, key := range queryvocab.Keys() {
		method, path, ok := strings.Cut(key, " ")
		if !ok {
			continue
		}
		rule, found := queryvocab.Lookup(method, path)
		if !found || (rule.TermFamily == "" && rule.TermFamilySource == "") {
			continue
		}
		checked++
		op := method + " " + strings.Replace(path, "/api/cost-management/v1", "", 1)

		switch rule.TermFamilySource {
		case "handler", "response", "none":
		case "":
			violations = append(violations, fmt.Sprintf(
				"%s pins term family %q without TermFamilySource; say whether the handler loads the table (\"handler\") or selects a key the response carries (\"response\")",
				op, rule.TermFamily))
			continue
		default:
			violations = append(violations, fmt.Sprintf(
				"%s has TermFamilySource %q; the only understood values are \"handler\", \"response\" and \"none\"",
				op, rule.TermFamilySource))
			continue
		}

		handlers := src.exactHandlers(method, path)
		if len(handlers) == 0 {
			violations = append(violations, fmt.Sprintf(
				"%s pins term family %q but no source registers it as a route", op, rule.TermFamily))
			continue
		}

		// A route may register one branch per mode; the pin has to hold for the
		// branch that loads a table, so collect the union.
		loaded := map[string]bool{}
		for _, handler := range handlers {
			src.walkCalls(handler, true, func(_ string, _ *ast.File, call *ast.CallExpr) {
				idx, known := termFamilyCallArg[callName(call)]
				if !known || idx >= len(call.Args) {
					return
				}
				lit, isLit := call.Args[idx].(*ast.BasicLit)
				if !isLit || lit.Kind != token.STRING {
					return
				}
				if family, err := strconv.Unquote(lit.Value); err == nil && family != "" {
					loaded[family] = true
				}
			})
		}
		verified++

		families := joinSortedKeys(loaded)
		switch rule.TermFamilySource {
		case "handler":
			if !loaded[rule.TermFamily] {
				violations = append(violations, fmt.Sprintf(
					"%s pins term family %q, but its handler loads %s (handlers: %s)",
					op, rule.TermFamily, families, strings.Join(handlers, ", ")))
			}
		case "response":
			if len(loaded) > 0 {
				violations = append(violations, fmt.Sprintf(
					"%s says it only selects a term key the response carries, but its handler loads %s — either the handler started resolving a term table (pin it \"handler\" with that family) or the pin is wrong",
					op, families))
			}
		case "none":
			// #1199: the document teaches filter[term] here and the handler
			// reads none. The assertion is that neither half has moved
			// silently: if the handler starts resolving a family, the entry
			// must become "handler"; if the key leaves the document, the
			// document-side guard names the stale entry.
			if rule.TermFamily != "" {
				violations = append(violations, fmt.Sprintf(
					"%s records TermFamilySource \"none\" but pins family %q; an inert term resolves no family",
					op, rule.TermFamily))
			}
			if len(loaded) > 0 {
				violations = append(violations, fmt.Sprintf(
					"%s records TermFamilySource \"none\", but its handler loads %s — either pin \"handler\" with that family or close #1199 by removing the documented key",
					op, families))
			}
		}
	}

	// The table may not silently lose its pins: an empty walk must fail. The 42
	// pins are 21 "handler", 13 "response" and 8 "none"; a floor below the
	// "none" set keeps the inert-term assertion from being skipped whole.
	if checked < 40 {
		t.Fatalf("checked only %d pinned term routes; the vocabulary lost pins or the join collapsed", checked)
	}
	if verified < 15 {
		t.Fatalf("verified only %d pinned term routes against handler sources", verified)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("%d term-family pin(s) disagree with the handler source:\n  %s\n\n"+
			"The pin decides which settings family's windows a route's terms mean, so a wrong pin "+
			"serves another entity's windows. Fix the pin in internal/api/queryvocab/vocab.go, or fix "+
			"the handler (#1193).",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// callName returns the name a call expression invokes, without the receiver.
func callName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}
