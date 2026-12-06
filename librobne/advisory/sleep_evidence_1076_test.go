package advisory

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/bhschedule"
)

func testScheduleWith(start, end string) bhschedule.Schedule {
	s := testSchedule()
	s.StartTime = start
	s.EndTime = end
	return s
}

// #1076: the CLI's sleep evidence omitted the hc:<id> and declared_tier:<value>
// entries the server's n_signals carries, so the same verdict could not be
// diffed across the two surfaces. One builder now serves both.
func TestSleepCandidate_EvidenceMatchesServerShape(t *testing.T) {
	now := time.Now()
	bh, off := bhFixture(now, 300, 0, 14)
	got := SleepCandidate("hc-drift", TierNonProd, SleepSums(bh, off), testSchedule(), DefaultSleepPolicy(), 2, nil, nil, now)
	require.NotNil(t, got)

	require.GreaterOrEqual(t, len(got.Evidence), 2)
	assert.Equal(t, "hc:hc-drift", got.Evidence[0], "the server's first n_signals entry")
	assert.Equal(t, "declared_tier:non-prod", got.Evidence[1], "the server's second n_signals entry")
	assert.Contains(t, got.Evidence,
		"bh_schedule:monday,tuesday,wednesday,thursday,friday 09:00-17:00 UTC",
		"one schedule rendering for both surfaces")
	assert.Contains(t, got.Evidence, "worker_nodes:2")
	assert.Contains(t, got.Evidence, "reclaim_node_hours_per_week:256")
}

// SleepScheduleMinutes is the single parse both surfaces use, so "9:00" and
// "09:00" render as one label.
func TestSleepScheduleLabel_ZeroPadsBounds(t *testing.T) {
	start, end := SleepScheduleMinutes(testScheduleWith("9:00", "17:00"))
	assert.Equal(t, 9*60, start)
	assert.Equal(t, 17*60, end)
	assert.Equal(t,
		SleepScheduleLabel([]string{"monday"}, 9*60, 17*60, "UTC"),
		"monday 09:00-17:00 UTC")
}
