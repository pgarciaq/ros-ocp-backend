package api_test

import "time"

// monthToDateRecent returns now-ago, clamped to no earlier than the first
// minute of the current UTC month.
//
// The container and HCP list handlers default their window start to the first
// of the month (`mapContainerQueryParameters` -> `firstOfMonth`), so a fixture
// stamped "an hour ago" also carries an implicit assumption that the test does
// not run during the first hour of a month. It did on 2026-12-01 UTC: every
// list test expecting a seeded row went red with a month-to-date window that
// started after the row's monitoring_end_time. Clamping keeps the fixture
// inside [month start, now] at any clock time.
func monthToDateRecent(ago time.Duration) time.Time {
	now := time.Now().UTC()
	floor := time.Date(now.Year(), now.Month(), 1, 0, 1, 0, 0, time.UTC)
	t := now.Add(-ago)
	if t.Before(floor) {
		return floor
	}
	return t
}
