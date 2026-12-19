// Thin W5 webhook rule (#724 robne parity; server rule
// internal/engine/correlate/apitax.go).
//
// Per uploading cluster with API tax evidence in the window: compute
// per-webhook p99 from bucket deltas (the same WindowP99/Quantile path
// as the H leg) and the rejected rate from totals deltas. Fire
// tune_noisy_webhook for the hottest webhook when the p99 is grossly
// high or rejections are material.
//
// Thresholds are consts with rationale (precision-first: advisories must
// be rare and credible; tune after live observation, not before):
//   - p99 >= 2.0s: admission webhook p99s live in ms; 2s is unambiguous pain.
//   - rejected_rate >= 5%: material rejection share, not background noise.
//
// Shared-plane webhooks deliberately carry an EMPTY hc_cluster_id: a
// management-plane webhook serves N hosted clusters and naming one would
// be misattribution. Webhook identity + evidence ride the signals;
// readers join cluster to HCs themselves.
//
// Offline shape (ADR-0350): the rows are the PRIMARY payload's api-tax
// CSVs — the run's cluster identity. Per-source coherence is preserved:
// a webhook's snapshots from different Prometheus jobs never mix into
// one histogram (the SLO amendment lesson).
package advisory

import (
	"fmt"
	"sort"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
)

// APITaxVerdict is the W5 noisy-webhook advisory verdict (#717's serving
// contract).
const APITaxVerdict = "tune_noisy_webhook"

// APITaxP99ThresholdS and APITaxRejectedRateGate are the precision-first
// consts (the server's consts, not knobs).
const (
	APITaxP99ThresholdS    = 2.0
	APITaxRejectedRateGate = 0.05
)

// APITaxTotals accumulates a webhook's first/last totals-carrying observations
// and derives the window's rejected-request share. ONE implementation serves the
// server and the robne CLI (#1076): the two had drifted, so a webhook whose
// first totals row read total=0, rejected=0 (fresh webhook or counter reset)
// fired in the CLI and stayed silent on the server.
//
// A (0,0) pair does NOT establish the baseline — that is the server's
// long-standing behavior and therefore the shared contract: the first non-zero
// pair seeds the window, and the last observed pair closes it. A single (0,0)
// observation yields rate 0 (nothing measured) rather than a division by zero.
type APITaxTotals struct {
	first [2]float64
	last  [2]float64
	seen  bool
}

// Observe records one totals-carrying observation.
func (t *APITaxTotals) Observe(total, rejected int64) {
	pair := [2]float64{float64(total), float64(rejected)}
	if t.first == [2]float64{} {
		t.first = pair
	}
	t.last = pair
	t.seen = true
}

// Rate returns the rejected share of requests between the first and last
// observation. A counter reset (a negative delta) resolves to the post-reset
// totals instead of a negative rate.
func (t *APITaxTotals) Rate() float64 {
	if !t.seen {
		return 0
	}
	dTot, dRej := t.last[0]-t.first[0], t.last[1]-t.first[1]
	if dTot < 0 || dRej < 0 {
		dTot, dRej = t.last[0], t.last[1]
	}
	if dTot > 0 {
		return dRej / dTot
	}
	return 0
}

// EvaluateAPITax fires at most one advisory per cluster: the hottest
// webhook by p99-or-rejected gate. Unknown anywhere is silence. The
// window and minSpan come from the caller (the server shares HWindowHours
// and HMinDataMinutes with the headroom rule; offline the headroom_advisory
// config carries them).
func EvaluateAPITax(rows []csv.APITaxRow, windowStart, windowEnd time.Time, minSpan time.Duration) *Advisory {
	if len(rows) == 0 {
		return nil
	}
	// Per-source, per-webhook coherence: group first by source, then by
	// webhook — snapshots from different jobs never form one histogram.
	bySource := map[string]map[string][]csv.APITaxRow{}
	for _, r := range rows {
		if bySource[r.Source] == nil {
			bySource[r.Source] = map[string][]csv.APITaxRow{}
		}
		bySource[r.Source][r.WebhookName] = append(bySource[r.Source][r.WebhookName], r)
	}
	sources := make([]string, 0, len(bySource))
	for s := range bySource {
		sources = append(sources, s)
	}
	sort.Strings(sources)

	// The server reads rollups in [windowStart-2h, windowEnd] and orders
	// them by webhook, le, collected_at (loadAPITaxSamples). Reproduce both
	// here: filtering feeds the histogram and totals, and the ordering makes
	// the first/last totals pair independent of CSV row order.
	rangeStart := windowStart.Add(-2 * time.Hour)

	// Totals pairs (first/last per webhook, reset-aware) — the server
	// scans each source's rows in collected order.
	type hot struct {
		webhook      string
		p99          float64
		rejectedRate float64
	}
	var hottest *hot
	for _, source := range sources {
		byWebhook := bySource[source]
		webhooks := make([]string, 0, len(byWebhook))
		for w := range byWebhook {
			webhooks = append(webhooks, w)
		}
		sort.Strings(webhooks)
		for _, webhook := range webhooks {
			sub := byWebhook[webhook]
			// Canonical order: le, then collected_at. The grouping loop
			// built sub as a fresh slice, so this does not reorder the
			// caller's rows.
			sort.SliceStable(sub, func(i, j int) bool {
				if sub[i].Le != sub[j].Le {
					return sub[i].Le < sub[j].Le
				}
				return sub[i].CollectedAt.Before(sub[j].CollectedAt)
			})
			samples := make([]Sample, 0, len(sub))
			var totals APITaxTotals
			for _, r := range sub {
				// Same rollup-range predicate as the server's
				// loadAPITaxSamples: window_start >= from AND
				// window_end <= to. Out-of-range rows feed neither the
				// histogram nor the totals accumulator.
				if r.WindowStart.Before(rangeStart) || r.WindowEnd.After(windowEnd) {
					continue
				}
				samples = append(samples, Sample{Group: r.WebhookName, LE: r.Le, Count: float64(r.BucketCount), Collected: r.CollectedAt})
				if r.HasTotal && r.HasRejected {
					totals.Observe(r.TotalCount, r.RejectedCount)
				}
			}
			groups, ok := WindowP99(samples, windowStart, windowEnd, minSpan)
			if !ok {
				continue
			}
			p99, ok := groups[webhook]
			if !ok {
				continue
			}
			rejectedRate := totals.Rate()
			if p99 >= APITaxP99ThresholdS || rejectedRate >= APITaxRejectedRateGate {
				if hottest == nil || p99 > hottest.p99 {
					hottest = &hot{webhook, p99, rejectedRate}
				}
			}
		}
	}
	if hottest == nil {
		return nil
	}
	return &Advisory{
		HostedClusterID: "",
		Verdict:         APITaxVerdict,
		Confidence:      "high",
		WindowStart:     windowStart,
		WindowEnd:       windowEnd,
		Details: map[string]any{
			"webhook_p99_seconds":           hottest.p99,
			"webhook_p99_threshold_seconds": APITaxP99ThresholdS,
			"webhook_rejected_rate":         hottest.rejectedRate,
			"webhook":                       hottest.webhook,
		},
		Evidence: []string{
			"webhook:" + hottest.webhook,
			fmt.Sprintf("p99:%.3f", hottest.p99),
			fmt.Sprintf("rejected_rate:%.4f", hottest.rejectedRate),
		},
	}
}
