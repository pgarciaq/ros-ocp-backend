package config

import (
	"strings"
	"testing"
)

// #1117: docs-site/architecture/requirements.md §NFR-6 proposes a three-pool
// connection split with a read replica and publishes five ROS_DB_* settings in
// the same `| name | default | purpose |` shape, and in the same table, as the
// settings that do ship. None of the five is read by the service: connection
// sizing is the single knob ROS_DB_MAX_CONNS, and there is no read-replica code
// path at all. A reader cannot tell a proposal from a live knob, so the page now
// marks all ten rows (the config table and the section's own table) and the
// section itself, and this guard holds the marking in both directions: removing
// a marker while the name is still unread fails, and implementing one of the
// names without saying so fails too.

const (
	requirementsDoc = "../../docs-site/architecture/requirements.md"

	// nfr6PlannedMarker is the per-row qualifier. It is deliberately the whole
	// claim: "planned" on its own could be read as "planned default", which is
	// still config an operator would set.
	nfr6PlannedMarker = "**(planned, not implemented)**"

	// nfr6StatusMarker is the section-level banner, shorter than the row marker
	// so a reader scanning the prose meets the status before the tables.
	nfr6StatusMarker = "Status: planned, not implemented"
)

// nfr6UnboundNames is the §NFR-6 proposal surface. Every name here must be
// unread (proven by this test, not asserted by the docs page) and marked.
var nfr6UnboundNames = []string{
	"ROS_DB_POOL_INGESTION_MAX",
	"ROS_DB_POOL_COMPUTE_MAX",
	"ROS_DB_POOL_API_MAX",
	"ROS_DB_REPLICA_DSN",
	"ROS_DB_CONN_MAX_LIFETIME",
}

func TestNFR6ProposalsAreMarkedPlanned(t *testing.T) {
	bound := boundEnvNamesForDocs(t)
	for name := range directEnvReads(t) {
		bound[name] = true
	}

	raw := readDocsFile(t, requirementsDoc)
	lines := strings.Split(string(raw), "\n")

	rowsMarked := 0
	for _, name := range nfr6UnboundNames {
		if bound[name] {
			t.Errorf("%s is now read by the service, so §NFR-6 is no longer a proposal: "+
				"drop the planned marker from its row and from the section status, and move the "+
				"name to the live knob reference (#1117)", name)
		}

		rows := 0
		for i, line := range lines {
			if !strings.HasPrefix(strings.TrimSpace(line), "|") || !strings.Contains(line, name) {
				continue
			}
			rows++
			if !strings.Contains(line, nfr6PlannedMarker) {
				t.Errorf("%s:%d publishes %s as operative config without the %q marker; "+
					"§NFR-6 is a proposal, and an operator who sets this variable changes nothing (#1117)",
					requirementsDoc, i+1, name, nfr6PlannedMarker)
			}
			rowsMarked++
		}
		if rows == 0 {
			t.Errorf("%s no longer documents %s in a table; this guard is checking nothing for "+
				"that name — if the proposal was deleted, delete it from nfr6UnboundNames too (#1117)",
				requirementsDoc, name)
		}
	}

	// Both tables carry the five names: the config reference near the top and the
	// one that closes §NFR-6. One table marked and the other not is the exact
	// half-fix that makes the page read as authoritative in the wrong place.
	if rowsMarked < 2*len(nfr6UnboundNames) {
		t.Errorf("%s marks %d row(s) for %d name(s); expected both tables marked (#1117)",
			requirementsDoc, rowsMarked, len(nfr6UnboundNames))
	}

	section, start := nfr6Section(t, lines)
	if !strings.Contains(section, nfr6StatusMarker) {
		t.Errorf("%s:%d §NFR-6 no longer opens with %q, so the prose that describes three pools, a "+
			"read replica and a replica failover reads as shipped design (#1117)",
			requirementsDoc, start, nfr6StatusMarker)
	}
}

// nfr6Section returns the §NFR-6 body up to the next heading, with the line it
// starts on so a failure points at the page rather than at the test.
func nfr6Section(t *testing.T, lines []string) (string, int) {
	t.Helper()
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "### NFR-6:") {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("%s has no §NFR-6 heading; the page was restructured and this guard needs re-pointing (#1117)",
			requirementsDoc)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "### ") || strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), start + 1
}
