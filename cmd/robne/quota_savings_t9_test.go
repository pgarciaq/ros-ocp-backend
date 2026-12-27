package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

func t9LoadRateCard(t *testing.T, body string) *rateCardFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rate-card.json")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	card := &rateCardFile{Clusters: map[string]clusterRates{}}
	require.NoError(t, mergeRateCardFile(card, path))
	return card
}

func t9CompleteNamespaceQuotaOneDayCSV(quotaName string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,quota_name," +
		"cpu_request_namespace_sum,cpu_limit_namespace_sum,cpu_usage_namespace_avg," +
		"memory_request_namespace_sum,memory_limit_namespace_sum,memory_usage_namespace_avg," +
		"cpu_request_namespace_used,cpu_limit_namespace_used," +
		"memory_request_namespace_used,memory_limit_namespace_used\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,app,%s,2.000,4.000,0.250,1073741824,2147483648,536870912,0.500,1.000,536870912,1073741824\n",
			start, end, quotaName)
	}
	return b.String()
}

func t9WriteQuotaPricingPayload(t *testing.T) string {
	t.Helper()
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(cwd, "ocp_ros_usage.csv"),
		[]byte(threeDayCSV()), 0o600,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(cwd, "ocp_ros_namespace_usage.csv"),
		[]byte(t9CompleteNamespaceQuotaOneDayCSV("compute-resources")), 0o600,
	))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)
	return cwd
}

func TestQuotaSavingsFractionalRateCardParity(t *testing.T) {
	t.Run("decimal half ties round once per rate", func(t *testing.T) {
		card := t9LoadRateCard(t, `{
			"currency": "USD",
			"markup_percent": 12.345,
			"clusters": {
				"cluster-a": {
					"markup_percent": 12.345,
					"cpu": {"default_dollars_per_core_hour": 0.000004995},
					"memory": {"default_dollars_per_gib_hour": 0.000000015},
					"storage": {"default_dollars_per_gib_month": 0.000000145}
				}
			}
		}`)
		rates, err := quotaSavingsRatesForCluster(card, "cluster-a")
		require.NoError(t, err)
		assert.Equal(t, int64(500), rates.CPUCoreHourMicroCents)
		assert.Equal(t, int64(2), rates.MemoryGiBHourMicroCents)
		assert.Equal(t, int64(15), rates.StorageGiBMonthMicroCents)

		recs := []quota.QuotaRec{{
			CapacityComplete:         true,
			PublicRecommendationType: quota.QuotaRecTypeTighten,
			RecommendationType:       quota.QuotaRecTypeTighten,
			CapacityFreed: quota.QuotaCapacityFreed{
				CPUMillicores: 1_000,
				MemoryBytes:   1_000 * (1 << 30),
				StorageBytes:  1_000 * (1 << 30),
			},
		}}
		quota.ApplyQuotaSavings(recs, rates, 672)
		expected := types.MicroCentsToCents(types.QuotaTightenSavingsMicroCents(
			1_000, 1_000*(1<<30), 1_000*(1<<30),
			types.RateMicroCentsPerMCHourFromCoreHour(500), 2, 15, 672,
		))
		require.NotNil(t, recs[0].PricedSavingsCents())
		assert.Equal(t, expected, recs[0].EstimatedSavingsCents)
	})

	t.Run("eligible zero is priced and public raise is unpriced", func(t *testing.T) {
		rates := quota.QuotaSavingsRates{
			CPUCoreHourMicroCents:     500,
			MemoryGiBHourMicroCents:   2,
			StorageGiBMonthMicroCents: 15,
		}
		recs := []quota.QuotaRec{
			{
				CapacityComplete:         true,
				PublicRecommendationType: quota.QuotaRecTypeTighten,
				RecommendationType:       quota.QuotaRecTypeTighten,
				EstimatedSavingsCents:    999,
			},
			{
				CapacityComplete:         true,
				PublicRecommendationType: quota.QuotaRecTypeRaise,
				RecommendationType:       quota.QuotaRecTypeRaise,
				EstimatedSavingsCents:    999,
			},
		}
		quota.ApplyQuotaSavings(recs, rates, 744)
		require.NotNil(t, recs[0].PricedSavingsCents())
		assert.Equal(t, int64(0), recs[0].EstimatedSavingsCents)
		assert.Nil(t, recs[1].PricedSavingsCents())
		assert.Equal(t, int64(0), recs[1].EstimatedSavingsCents)
	})

	t.Run("quota-only invocation loads and applies the rate card", func(t *testing.T) {
		cwd := t9WriteQuotaPricingPayload(t)
		cardPath := filepath.Join(cwd, "rates.json")
		require.NoError(t, os.WriteFile(cardPath, []byte(`{
			"currency": "USD",
			"markup_percent": 12.345,
			"clusters": {
				"cluster-a": {
					"markup_percent": 12.345,
					"cpu": {"default_dollars_per_core_hour": 0.02},
					"memory": {"default_dollars_per_gib_hour": 0.01},
					"storage": {"default_dollars_per_gib_month": 0.10}
				}
			}
		}`), 0o600))
		result, err := computeRecommendations(commonFlags{
			inputs:       []string{cwd},
			plugins:      "quota",
			noUserConfig: true,
			now:          "2026-08-04T02:00:00Z",
			rateCardPath: cardPath,
		})
		require.NoError(t, err)
		assert.Empty(t, result.Recs, "quota-only must not emit container recommendations")
		require.NotEmpty(t, result.QuotaRecs)
		assert.True(t, result.QuotaRecs[0].SavingsPriced)
		require.NotNil(t, result.QuotaRecs[0].PricedSavingsCents())
		assert.Positive(t, result.QuotaRecs[0].EstimatedSavingsCents)
	})

	t.Run("markup does not change quota savings", func(t *testing.T) {
		plain := t9LoadRateCard(t, `{"clusters":{"cluster-a":{
			"cpu":{"default_dollars_per_core_hour":0.02},
			"memory":{"default_dollars_per_gib_hour":0.01},
			"storage":{"default_dollars_per_gib_month":0.10}}}}`)
		marked := t9LoadRateCard(t, `{"markup_percent":12.345,"clusters":{"cluster-a":{
			"markup_percent":12.345,
			"cpu":{"default_dollars_per_core_hour":0.02},
			"memory":{"default_dollars_per_gib_hour":0.01},
			"storage":{"default_dollars_per_gib_month":0.10}}}}`)
		makeRecs := func() []quota.QuotaRec {
			return []quota.QuotaRec{{
				CapacityComplete:         true,
				PublicRecommendationType: quota.QuotaRecTypeTighten,
				RecommendationType:       quota.QuotaRecTypeTighten,
				CapacityFreed: quota.QuotaCapacityFreed{
					CPUMillicores: 2_000,
					MemoryBytes:   2 << 30,
					StorageBytes:  3 << 30,
				},
			}}
		}
		plainRecs, markedRecs := makeRecs(), makeRecs()
		require.NoError(t, applyQuotaSavingsForInvocation(&recommendResult{QuotaRecs: plainRecs}, plain, "cluster-a",
			time.Date(2026, 8, 4, 2, 0, 0, 0, time.UTC)))
		require.NoError(t, applyQuotaSavingsForInvocation(&recommendResult{QuotaRecs: markedRecs}, marked, "cluster-a",
			time.Date(2026, 8, 4, 2, 0, 0, 0, time.UTC)))
		assert.Equal(t, plainRecs[0].EstimatedSavingsCents, markedRecs[0].EstimatedSavingsCents)
		assert.Equal(t, plainRecs[0].SavingsPriced, markedRecs[0].SavingsPriced)
	})

	t.Run("UTC month wins over the host zone", func(t *testing.T) {
		card := t9LoadRateCard(t, `{"clusters":{"cluster-a":{
			"cpu":{"default_dollars_per_core_hour":0.000004995}}}}`)
		recs := []quota.QuotaRec{{
			CapacityComplete:         true,
			PublicRecommendationType: quota.QuotaRecTypeTighten,
			RecommendationType:       quota.QuotaRecTypeTighten,
			CapacityFreed:            quota.QuotaCapacityFreed{CPUMillicores: 100_000},
		}}
		// 00:30 at UTC+02 is still February in UTC: 672 hours, not March's 744.
		now := time.Date(2026, 3, 1, 0, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60))
		require.NoError(t, applyQuotaSavingsForInvocation(&recommendResult{QuotaRecs: recs}, card, "cluster-a", now))
		require.NotNil(t, recs[0].PricedSavingsCents())
		assert.Equal(t, int64(67), recs[0].EstimatedSavingsCents)
		assert.Equal(t, int64(672), types.HoursInMonth(now.UTC().Year(), now.UTC().Month()))
	})

	t.Run("malformed and unmatched explicit cards fail", func(t *testing.T) {
		malformed := filepath.Join(t.TempDir(), "bad-rate-card.json")
		require.NoError(t, os.WriteFile(malformed, []byte(`{"clusters":`), 0o600))
		_, err := loadInvocationRateCard(commonFlags{rateCardPath: malformed, noUserConfig: true})
		require.Error(t, err)

		card := t9LoadRateCard(t, `{"clusters":{"other":{}}}`)
		err = applyQuotaSavingsForInvocation(&recommendResult{}, card, "cluster-a",
			time.Date(2026, 8, 4, 2, 0, 0, 0, time.UTC))
		require.Error(t, err)
		assert.Contains(t, err.Error(), `rate card has no cluster "cluster-a"`)
	})
}

func TestQuotaSavingsFractionalRateCardParityCosts(t *testing.T) {
	// Keep the fixture arithmetic visible: this test protects the integer
	// micro-cent adapter, not a reformatted float price string.
	rates := quota.QuotaSavingsRates{CPUCoreHourMicroCents: 500}
	got := types.MicroCentsToCents(types.CPUSavingsMicroCents(1_000, types.RateMicroCentsPerMCHourFromCoreHour(rates.CPUCoreHourMicroCents), 672, 1))
	assert.Equal(t, int64(1), got)
	assert.Equal(t, "0.000004995", fmt.Sprintf("%0.9f", 0.000004995))
}
