package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// dateLayout is the report_date layout used on the wire and by pgx for DATE.
const dateLayout = "2006-01-02"

// hourlyWindow is the report_date window an hourly series was read with.
type hourlyWindow struct {
	Days  int
	Start string // inclusive lower bound, YYYY-MM-DD
	End   string // inclusive anchor, YYYY-MM-DD
	Stale bool   // End is the entity's newest report_date, not today
}

// newHourlyWindow builds a `days`-wide window anchored to anchor's UTC date.
func newHourlyWindow(days int, anchor time.Time) hourlyWindow {
	end := anchor.UTC().Truncate(24 * time.Hour)
	return hourlyWindow{
		Days:  days,
		Start: end.AddDate(0, 0, -days).Format(dateLayout),
		End:   end.Format(dateLayout),
	}
}

// hourlySeries is one entity's hourly rows with the window that produced them
// and the newest report_date the entity has ("" when it has none).
type hourlySeries[T any] struct {
	Rows   []T
	Window hourlyWindow
	Latest string
}

// readHourlySeries reads one entity's hourly rows for a `days`-wide window
// anchored to today.
//
// The window used to be wall-clock only (#1147): a cluster whose hourly write
// path stopped (a paused lab, an image predating the feature) put every row
// outside [today-days, today], and the heatmap rendered its empty state while
// the rows were still inside retention. When the anchored window is empty and
// the entity has older rows, the same-width window is re-anchored to the newest
// report_date; Window.Stale says so, so the caller can caption the series
// instead of presenting it as current.
//
// query reads rows for [since, until] with until "" meaning no upper bound,
// latest returns the entity's newest report_date or "" when it has none, and
// dateOf extracts a row's report_date. Rows must come back ordered by
// report_date ascending, so the last row is the newest.
func readHourlySeries[T any](
	ctx context.Context,
	days int,
	query func(ctx context.Context, since, until string) ([]T, error),
	latest func(ctx context.Context) (string, error),
	dateOf func(T) string,
) (hourlySeries[T], error) {
	window := newHourlyWindow(days, time.Now())

	rows, err := query(ctx, window.Start, "")
	if err != nil {
		return hourlySeries[T]{}, err
	}
	if len(rows) > 0 {
		return hourlySeries[T]{Rows: rows, Window: window, Latest: dateOf(rows[len(rows)-1])}, nil
	}

	// The window is empty. One probe decides between "no hourly rows at all" and
	// "rows exist, all older than the window".
	newest, err := latest(ctx)
	if err != nil {
		return hourlySeries[T]{}, err
	}
	if newest == "" {
		return hourlySeries[T]{Window: window}, nil
	}

	anchor, err := time.Parse(dateLayout, newest)
	if err != nil {
		return hourlySeries[T]{}, fmt.Errorf("parse newest hourly report_date: %w", err)
	}
	stale := newHourlyWindow(days, anchor)
	stale.Stale = true

	rows, err = query(ctx, stale.Start, stale.End)
	if err != nil {
		return hourlySeries[T]{}, err
	}
	if len(rows) == 0 {
		// The newest row is inside [anchor-days, anchor] by construction, so an
		// empty re-read means retention removed it between the probe and the
		// query. Report the anchored window rather than the empty one.
		return hourlySeries[T]{Window: stale, Latest: newest}, nil
	}
	return hourlySeries[T]{Rows: rows, Window: stale, Latest: dateOf(rows[len(rows)-1])}, nil
}

// resolveHourlyDays returns the window width for an hourly series request.
//
// An explicit days wins (flat or filter form). Otherwise a named term sets the
// width to that term's lookback, so the heatmap covers the same evidence the
// recommendation was computed from, with a one-week floor (minHourlyDays): the
// grid is day-of-week x hour, and the container family's 1-day short term would
// otherwise draw a single row of it (#1150). A request without a term keeps
// defaultHourlyDays. The result is capped at maxHourlyDays, which is also the
// hourly retention.
func resolveHourlyDays(c echo.Context, ctx context.Context, pool *pgxpool.Pool, orgID, recommendationType string) (int, error) {
	days, err := hourlyRequestedDays(c)
	if err != nil {
		return 0, err
	}
	term, err := hourlyRequestedTerm(c)
	if err != nil {
		return 0, err
	}
	if days == 0 {
		days = defaultHourlyDays
		if term != "" {
			if window, ok := hourlyTermWindowDays(ctx, pool, orgID, recommendationType, term); ok {
				days = window
				if days < minHourlyDays {
					days = minHourlyDays
				}
			}
		}
	}
	if days > maxHourlyDays {
		days = maxHourlyDays
	}
	return days, nil
}

// hourlyRequestedDays validates every supplied spelling of the explicit days
// parameter and returns the effective one, or 0 when the caller set neither.
// The flat spelling wins when both are valid; that is the effective behavior of
// the queryparams readers, not the historical filter-first comment this
// replaces. A present but unusable value is an error rather than an absent one:
// silently falling back would answer 200 with a different window (#1220).
func hourlyRequestedDays(c echo.Context) (int, error) {
	params := c.QueryParams()
	days := 0

	_, flatSet := params["days"]
	if flatSet {
		parsed, err := parseHourlyDays("days", c.QueryParam("days"))
		if err != nil {
			return 0, err
		}
		days = parsed
	}

	_, filterSet := params[queryparams.BracketKey("days")]
	if filterSet {
		// QueryParam is url.Values.Get, so repeated keys keep first-value
		// behavior; the map lookup above is what distinguishes a present empty
		// value from an absent parameter. The literal call also lets the OpenAPI
		// source join see that this handler reads filter[days].
		parsed, err := parseHourlyDays("filter[days]", c.QueryParam("filter[days]"))
		if err != nil {
			return 0, err
		}
		if !flatSet {
			days = parsed
		}
	}

	return days, nil
}

func parseHourlyDays(spelling, raw string) (int, error) {
	parsed, err := strconv.Atoi(strings.TrimSpace(raw))
	// A positive integer too large for the platform int is still above the
	// 90-day cap, so report the cap rather than misclassifying it as malformed.
	// A negative overflow remains an error below.
	if errors.Is(err, strconv.ErrRange) && parsed > 0 {
		return maxHourlyDays, nil
	}
	if err != nil || parsed < 1 {
		return 0, fmt.Errorf(
			"invalid %s value: %q (valid: positive integer >= 1; values above %d are capped at %d)",
			spelling, raw, maxHourlyDays, maxHourlyDays,
		)
	}
	return parsed, nil
}

// hourlyRequestedTerm normalizes the request's term (flat or filter form) to
// the DB spelling short/medium/long, and rejects an unknown value with the
// shared message.
func hourlyRequestedTerm(c echo.Context) (string, error) {
	term := strings.TrimSpace(c.QueryParam("term"))
	if term == "" {
		term = strings.TrimSpace(queryparams.FirstFilter(c, "term"))
	}
	return queryparams.NormalizeRecommendationTermFilter(term)
}

// hourlyTermWindowDays returns the lookback the engine uses for term, so the
// heatmap can cover the evidence the recommendation was computed from.
// Resolved names carry the plugin's own spelling — "short_term" for VM,
// "short" for the container family (ADR-0346) — so compare the normalized stem.
func hourlyTermWindowDays(ctx context.Context, pool *pgxpool.Pool, orgID, recommendationType, term string) (int, bool) {
	terms, err := engine.LoadTermConfigCached(ctx, pool, orgID, recommendationType)
	if err != nil {
		return 0, false
	}
	for _, tc := range terms {
		if strings.TrimSuffix(tc.Name, "_term") == term {
			return tc.WindowDays, true
		}
	}
	return 0, false
}

// HourlyWindowMeta is the metadata every hourly series reports: the row count,
// the window width, the window the rows were read with, the newest report_date
// the entity has, and whether the window was re-anchored to it.
type HourlyWindowMeta struct {
	Count            int     `json:"count"`
	Days             int     `json:"days"`
	WindowStart      string  `json:"window_start"`
	WindowEnd        string  `json:"window_end"`
	LatestReportDate *string `json:"latest_report_date"`
	Stale            bool    `json:"stale"`
}

// newHourlyWindowMeta builds the response metadata for a series.
func newHourlyWindowMeta(window hourlyWindow, latest string, count int) HourlyWindowMeta {
	meta := HourlyWindowMeta{
		Count:       count,
		Days:        window.Days,
		WindowStart: window.Start,
		WindowEnd:   window.End,
		Stale:       window.Stale,
	}
	if latest != "" {
		value := latest
		meta.LatestReportDate = &value
	}
	return meta
}
