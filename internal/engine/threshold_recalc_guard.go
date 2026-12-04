package engine

// ADR-0086: Single-flight coalescing per (org_id, recommendation_type) on threshold recalc.
import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
)

var thresholdRecalcCoalescedTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "rosocp_threshold_recalc_coalesced_total",
		Help: "Threshold recalculation triggers coalesced because a job was already in-flight for the same org and recommendation type",
	},
	[]string{"recommendation_type"},
)

type thresholdRecalcFlight struct {
	mu      sync.Mutex
	running bool
	pending bool
	// done is closed when the run in flight drains, including a pending rerun.
	// A caller that must order work after this type waits on it (#1109).
	done chan struct{}
}

var thresholdRecalcFlights sync.Map // map[string]*thresholdRecalcFlight

func thresholdRecalcFlightKey(orgID, recType string) string {
	return orgID + "\x00" + recType
}

// resetThresholdRecalcFlightsForTest clears in-flight state between tests.
func resetThresholdRecalcFlightsForTest() {
	thresholdRecalcFlights = sync.Map{}
}

// triggerThresholdRecalcCoalesced runs one recalculation for the org and type,
// joining a run that is already in flight instead of starting a second. A
// joining caller returns only once that run has drained — including the rerun
// its own trigger requested — so a caller that dispatches dependent work after
// it (namespace after container/GPU, #1109) cannot read rows from before the
// rerun.
func triggerThresholdRecalcCoalesced(ctx context.Context, pool *pgxpool.Pool, orgID, recType string) {
	key := thresholdRecalcFlightKey(orgID, recType)
	flightIface, _ := thresholdRecalcFlights.LoadOrStore(key, &thresholdRecalcFlight{})
	flight := flightIface.(*thresholdRecalcFlight)

	flight.mu.Lock()
	if flight.running {
		flight.pending = true
		done := flight.done
		flight.mu.Unlock()
		thresholdRecalcCoalescedTotal.WithLabelValues(recType).Inc()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	flight.running = true
	flight.done = make(chan struct{})
	done := flight.done
	flight.mu.Unlock()

	for {
		RecalculateThresholdsForOrg(ctx, pool, orgID, recType)
		if hook := thresholdRecalcDoneHookFn(); hook != nil {
			hook(orgID, recType)
		}
		fleetsummary.InvalidateOrg(orgID)
		fleetheatmap.InvalidateOrg(orgID)
		clustercache.InvalidateOrg(orgID)

		flight.mu.Lock()
		if flight.pending {
			flight.pending = false
			flight.mu.Unlock()
			continue
		}
		flight.running = false
		close(done)
		flight.mu.Unlock()
		return
	}
}
