package vm

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vmAsOf is the run clock the pre-#1013 sizing tests observe their fixtures
// at: the newest digest day. Those tests assert sizing math given a window, so
// they pin the window at the day it covers; the anchor itself is pinned in
// this file.
func vmAsOf(digests []Digest) time.Time {
	if len(digests) == 0 {
		return time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	}
	return latestVMDigest(digests).BucketDate
}

// #1013: a term window must end on the run date, not on the VM's newest digest
// day. Before the fix `filterVMDigestsByWindow` ended the window at
// `latestVMDigest(rows).BucketDate`, so a VM whose data stopped 20 days ago was
// still sized from a "7-day short_term window" and stamped `now`.
func TestVMRecommend_StaleDigests_Refused(t *testing.T) {
	now := time.Now().UTC().Truncate(24 * time.Hour)
	// 16 daily digests ending 20 days before the run date: enough days for
	// long_term's MinDataDays (15) when the window ends at the last digest,
	// but only the 10 that fall inside [now-29, now] under the fixed anchor.
	digests := vmDigestDays(now.AddDate(0, 0, -35), 16, nil)
	require.Equal(t, now.AddDate(0, 0, -20), latestVMDigest(digests).BucketDate)

	for _, term := range DefaultVMTermWindows() {
		rec, err := RecommendVM(digests, DefaultVMRecConfig(), term, vmEngineCost, nil, nil, nil, nil, now)
		require.NoError(t, err)
		assert.Nilf(t, rec,
			"%s: newest digest is 20 days older than the run date, so the window must contain none of it",
			term.Name)
	}
}

// The anchor is a recency rule, not a data-age cap: data observed inside the
// window still yields a recommendation on the same code path.
func TestVMRecommend_FreshDigests_StillRecommended(t *testing.T) {
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	digests := vmDigestDays(now.AddDate(0, 0, -2), 3, nil)

	rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost, nil, nil, nil, nil, now)
	require.NoError(t, err)
	require.NotNil(t, rec, "three digests ending on the run date fill short_term's MinDataDays")
	assert.Equal(t, 3, *rec.ExplDataDays)
}

// The window is [now-(lookback-1), now], day-granular: a digest on the cutoff
// day counts, one the day before does not.
func TestVMRecommend_WindowBoundary_IsRunDateMinusLookbackMinusOne(t *testing.T) {
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	digests := vmDigestDays(now.AddDate(0, 0, -7), 8, nil) // 5/13..5/20

	rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost, nil, nil, nil, nil, now)
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.Equal(t, 7, *rec.ExplDataDays, "5/13 is one day before the 5/14 cutoff and must be dropped")
}

// Shape (a) of #1013 keeps last_recommended_at as the run clock, and the run
// clock is now the anchor, so the stamp always describes the window just
// observed.
func TestVMRecommend_LastRecommendedAt_IsRunClock(t *testing.T) {
	now := time.Date(2026, 5, 20, 12, 34, 56, 0, time.UTC)
	digests := vmDigestDays(now.AddDate(0, 0, -2), 3, nil)

	rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost, nil, nil, nil, nil, now)
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.Equal(t, now, rec.LastRecommendedAt)
}
