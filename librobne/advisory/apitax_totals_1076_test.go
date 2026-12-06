package advisory

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
)

// #1076: the server treats a (0,0) totals observation as "no baseline yet",
// so a fresh webhook (or a counter reset to zero) stays silent. The CLI used
// the true first observation as the baseline and could fire on the same rows.
// One accumulator now serves both.
func TestAPITaxTotals_ZeroBaselineDoesNotSeed(t *testing.T) {
	var zeroSeeded APITaxTotals
	zeroSeeded.Observe(0, 0)
	zeroSeeded.Observe(100, 10)
	assert.Zero(t, zeroSeeded.Rate(),
		"a (0,0) first pair is not a baseline: the server stays silent on it")

	var real APITaxTotals
	real.Observe(1000, 50)
	real.Observe(1100, 60)
	assert.InDelta(t, 0.10, real.Rate(), 1e-9,
		"a real baseline still measures the delta")

	var singleZero APITaxTotals
	singleZero.Observe(0, 0)
	assert.Zero(t, singleZero.Rate(), "one zero observation measures nothing")

	var none APITaxTotals
	assert.Zero(t, none.Rate(), "no observations measure nothing")
}

func TestAPITaxTotals_CounterResetUsesPostResetValue(t *testing.T) {
	var t0 APITaxTotals
	t0.Observe(1000, 20)
	t0.Observe(500, 10) // counter restarted
	assert.InDelta(t, 10.0/500.0, t0.Rate(), 1e-9,
		"a negative delta resolves to the post-reset totals, never a negative rate")
}

// taxWindowTotals builds two cumulative snapshots around windowStart with
// caller-chosen totals per snapshot. The bucket delta is quiet (1000 requests
// at LE 0.1), so only the rejected-rate leg can fire.
func taxWindowTotals(windowStart time.Time, totals [2][2]int64) []csv.APITaxRow {
	var rows []csv.APITaxRow
	for i, ws := range []time.Time{windowStart.Add(-time.Hour), windowStart} {
		scale := 1.0 + 0.05*float64(i)
		collected := ws.Add(50 * time.Minute)
		cum := int64(0)
		for _, le := range taxLEs {
			d := int64(1)
			if le == 0.1 {
				d = int64(1000 * scale)
			}
			cum += d
			row := csv.APITaxRow{
				WebhookName: "fresh.mutating.example",
				WindowStart: ws, WindowEnd: ws.Add(time.Hour),
				Le: le, BucketCount: cum,
				CollectedAt: collected, Source: "kubernetes",
			}
			if le == taxLEs[len(taxLEs)-1] {
				row.TotalCount = totals[i][0]
				row.HasTotal = true
				row.RejectedCount = totals[i][1]
				row.HasRejected = true
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func TestAPITax_ZeroBaselineIsSilent(t *testing.T) {
	now := time.Now()
	ws, we := taxFireWindow(now)
	rows := taxWindowTotals(ws, [2][2]int64{{0, 0}, {100, 10}})
	got := EvaluateAPITax(rows, ws, we, 30*time.Minute)
	assert.Nil(t, got,
		"the 10% delta begins at a (0,0) observation: it is counter setup, not a measured rejection rate")
}

// Positive control: the same shape with a real baseline still fires, so the
// silence above is the zero baseline and not a broken fixture.
func TestAPITax_RealBaselineStillFires(t *testing.T) {
	now := time.Now()
	ws, we := taxFireWindow(now)
	rows := taxWindowTotals(ws, [2][2]int64{{1000, 20}, {1100, 30}})
	got := EvaluateAPITax(rows, ws, we, 30*time.Minute)
	require.NotNil(t, got, "a measured 10% rejection rate still fires")
	assert.Equal(t, APITaxVerdict, got.Verdict)
	assert.InDelta(t, 0.10, got.Details["webhook_rejected_rate"], 1e-9)
}
