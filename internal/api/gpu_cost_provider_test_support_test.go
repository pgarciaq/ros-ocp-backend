package api

import (
	"context"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// flatCostProvider answers one fixed cluster cost block for every cluster, so a
// test can assert on savings without a Koku endpoint.
type flatCostProvider struct{ data *costdata.ClusterCostData }

func (p *flatCostProvider) GetEffectiveRates(
	context.Context, string, string, time.Time, time.Time,
) (*costdata.ClusterCostData, error) {
	return p.data, nil
}

func (p *flatCostProvider) GetUserCurrency(context.Context, string) (string, error) {
	return "", nil
}

func (p *flatCostProvider) GetExchangeRate(context.Context, string, string, string) (int64, error) {
	return costdata.PPBIdentity, nil
}

// InstallGPURateForTest makes the process-wide GPU cost provider answer a flat
// monthly rate per GPU (USD) for every cluster. The compute-at-read fallback
// derives savings from that rate, so this is what lets a test order rows by
// estimated_monthly_savings without standing up Koku (#1111).
//
// Exported for the external api_test package, where the node-list regression
// test lives.
func InstallGPURateForTest(t *testing.T, usdPerGPU float64) {
	t.Helper()
	microCents := int64(usdPerGPU * float64(engine.MicroCentsPerDollar))
	useWindowCostProvider(t, &flatCostProvider{data: &costdata.ClusterCostData{
		Currency: "USD",
		ConfiguredRates: map[string]costdata.RatePair{
			"gpu_cost_per_month": {Infrastructure: microCents},
		},
	}})
}
