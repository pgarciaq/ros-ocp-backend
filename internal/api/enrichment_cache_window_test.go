package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
)

// windowCostProvider is a CostDataProvider whose answer depends on the window
// it is asked for, so a request cache that ignores the window is observable.
type windowCostProvider struct {
	mu    sync.Mutex
	calls map[string]int
	rates map[string]*costdata.ClusterCostData
	errs  map[string]error
	// byCluster answers any window for a cluster, for tests that do not care
	// about the window (the per-cluster currency tests).
	byCluster map[string]*costdata.ClusterCostData
}

func windowDay(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

func (p *windowCostProvider) GetEffectiveRates(
	_ context.Context, _, clusterID string, start, _ time.Time,
) (*costdata.ClusterCostData, error) {
	key := windowDay(start)
	p.mu.Lock()
	p.calls[key]++
	p.mu.Unlock()
	if err := p.errs[key]; err != nil {
		return nil, err
	}
	if cd, ok := p.rates[key]; ok {
		return cd, nil
	}
	if cd, ok := p.byCluster[clusterID]; ok {
		return cd, nil
	}
	return nil, nil
}

func (p *windowCostProvider) GetUserCurrency(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (p *windowCostProvider) GetExchangeRate(_ context.Context, _, _, _ string) (int64, error) {
	return costdata.PPBIdentity, nil
}

func (p *windowCostProvider) totalCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, n := range p.calls {
		total += n
	}
	return total
}

// useWindowCostProvider installs provider as the process-wide GPU cost provider
// for the duration of the test. getGPUCostProvider only keeps a pre-set value
// when its base URL matches the configured Koku URL, hence the env setup.
func useWindowCostProvider(t *testing.T, provider costdata.CostDataProvider) {
	t.Helper()
	t.Cleanup(func() {
		ResetGPUCostProviderForTest()
		config.ResetForTest()
	})
	t.Setenv("KOKU_MASU_URL", "http://masu.example:5042")
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	config.ResetForTest()

	cfg := config.GetConfig()
	gpuCostProviderMu.Lock()
	gpuCostProvider = provider
	gpuCostProviderBase = cfg.KokuMasuURL
	gpuCostProviderMu.Unlock()
}

// The request-scoped cache must key effective rates by the window they were
// fetched for. #1000 established that the same cluster legitimately returns
// different rates per window (price list effective date + namespace aggregate
// denominator); this cache used to collapse them by cluster alone, so whichever
// window ran first answered every later caller.
func TestRequestScopedCostCache_SecondWindowIsNotServedFirstWindowRates(t *testing.T) {
	now := time.Now().UTC()
	longStart := now.AddDate(0, 0, -90)
	shortStart := now.AddDate(0, 0, -30)

	longRates := &costdata.ClusterCostData{ClusterID: "cluster-a", Currency: "EUR"}
	shortRates := &costdata.ClusterCostData{ClusterID: "cluster-a", Currency: "USD"}
	provider := &windowCostProvider{
		calls: map[string]int{},
		rates: map[string]*costdata.ClusterCostData{
			windowDay(longStart):  longRates,
			windowDay(shortStart): shortRates,
		},
	}
	useWindowCostProvider(t, provider)

	ctx := WithEnrichmentCache(context.Background(), "org1234567")

	assert.Same(t, longRates,
		GetCachedCostRates(ctx, "org1234567", "cluster-a", longStart, now),
		"the first window is served its own rate set")

	got := GetCachedCostRates(ctx, "org1234567", "cluster-a", shortStart, now)
	if assert.NotNil(t, got) {
		assert.Equal(t, shortRates.Currency, got.Currency,
			"a 30-day fetch must not be served the 90-day entry for the same cluster: %s",
			fmt.Sprintf("expected currency %q, got %q", shortRates.Currency, got.Currency))
	}
}

// Day granularity is the whole reason #1000 keyed by date: the same window
// expressed in another location, or computed a moment apart inside one day,
// must still share one entry rather than multiplying Koku calls.
func TestRequestScopedCostCache_SameWindowInAnotherZoneSharesOneEntry(t *testing.T) {
	now := time.Now().UTC()
	start := now.AddDate(0, 0, -30)

	rates := &costdata.ClusterCostData{ClusterID: "cluster-a", Currency: "USD"}
	provider := &windowCostProvider{
		calls: map[string]int{},
		rates: map[string]*costdata.ClusterCostData{windowDay(start): rates},
	}
	useWindowCostProvider(t, provider)

	ctx := WithEnrichmentCache(context.Background(), "org1234567")
	first := GetCachedCostRates(ctx, "org1234567", "cluster-a", start, now)
	otherZone := time.FixedZone("UTC+10", 10*60*60)
	second := GetCachedCostRates(ctx, "org1234567", "cluster-a", start.In(otherZone), now.In(otherZone))

	assert.Same(t, first, second, "the same instant in another zone is the same window")
	assert.Equal(t, 1, provider.totalCalls(),
		"two spellings of one date window must share one cache entry, not fetch twice")
}

// A failed fetch used to be memoized as a nil value under the cluster key, so
// the currency path's 30-day fetch was denied a retry and the response fell
// back to USD. Windows no longer share that entry.
func TestRequestScopedCostCache_FailedWindowDoesNotDenyAnotherWindow(t *testing.T) {
	now := time.Now().UTC()
	longStart := now.AddDate(0, 0, -90)

	provider := &windowCostProvider{
		calls:     map[string]int{},
		errs:      map[string]error{windowDay(longStart): errors.New("masu unavailable")},
		byCluster: map[string]*costdata.ClusterCostData{"cluster-a": {ClusterID: "cluster-a", Currency: "EUR"}},
	}
	useWindowCostProvider(t, provider)

	ctx := WithEnrichmentCache(context.Background(), "org1234567")

	assert.Nil(t, GetCachedCostRates(ctx, "org1234567", "cluster-a", longStart, now),
		"the failed window still reports no rates")
	assert.Equal(t, "EUR", GetCachedCurrency(ctx, "org1234567", "cluster-a"),
		"the 30-day currency fetch must run instead of inheriting the failed window's nil")
	assert.Equal(t, 2, provider.totalCalls(),
		"the failed long-window call and the 30-day currency fetch are independent entries")
}
