package model

// #1174 / V21-LEG1-S13-03: the keyset seek must use the ordering the page was
// sorted with.
//
// getNativeRecommendationsFromOrgKeys ordered with nativeContainerOrderHow(opts.OrderHow)
// — empty means DESC — and then built the seek from opts.OrderHow raw. An empty
// OrderHow therefore handed out a DESC page and, on the next request, seeked as
// if the page had been ASC (the DESC clause uses "<", the ASC clause uses ">"),
// so page 2 came back empty. ListAPIOptions defaults the value today, which is
// the only reason the divergence is latent; this test removes that accident from
// the evidence chain by calling the seek with the raw empty value.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
)

func dryRunDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		postgres.New(postgres.Config{DSN: "host=127.0.0.1 user=none dbname=none"}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true},
	)
	require.NoError(t, err)
	return db
}

func seekSQL(t *testing.T, orderHow string) string {
	t.Helper()
	opts := listoptions.ListOptions{
		HasCursor:                 true,
		AfterContainerSortPresent: true,
		AfterContainerSortValue:   42,
		AfterContainerClusterUUID: "11111111-1111-1111-1111-111111111111",
		AfterNamespace:            "ns",
		AfterWorkload:             "wl",
		AfterWorkloadType:         "deployment",
		AfterContainer:            "ctr",
		OrderHow:                  orderHow,
	}
	query := dryRunDB(t).Table("org_container_keys ock").
		Select("ock.namespace").
		Where("ock.org_id = ?", "1234567")
	query = applyNativeContainerKeysPageSeek(query, opts, "ock.estimated_savings_cents", nativeContainerOrderHow(orderHow))
	var out []map[string]interface{}
	tx := query.Find(&out)
	require.NoError(t, tx.Error)
	return tx.Statement.SQL.String()
}

func TestContainerKeysSeek_UsesTheDefaultedOrderHow(t *testing.T) {
	// The caller computes orderHow once with nativeContainerOrderHow and both the
	// page order and the seek read it, so an empty request value cannot make them
	// disagree.
	assert.Equal(t, listoptions.OrderDesc, nativeContainerOrderHow(""),
		"an absent order_how defaults to DESC")

	descending := seekSQL(t, "")
	assert.Contains(t, descending, "(ock.estimated_savings_cents) < $2",
		"a DESC page seeks with a strict less-than; rendered SQL: %s", descending)
	assert.NotContains(t, descending, "((ock.estimated_savings_cents) > ?",
		"the ASC comparison is the bug: it seeks the opposite direction from the page it follows; rendered SQL: %s", descending)

	ascending := seekSQL(t, listoptions.OrderAsc)
	assert.Contains(t, ascending, "(ock.estimated_savings_cents) > $2",
		"an explicit ASC page seeks with greater-than; rendered SQL: %s", ascending)
}
