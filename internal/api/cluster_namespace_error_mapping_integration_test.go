package api_test

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
)

const namespaceRecommendationListBase = "/api/cost-management/v1/recommendations/openshift/namespaces"

func clusterNamespaceErrorApp() *echo.Echo {
	return permsApp(nil, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/clusters/:cluster", api.GetClusterDetail)
		v1.GET("/recommendations/openshift/namespaces", api.GetNamespaceRecommendationSetListWithFallback)
	})
}

// A malformed namespace-read parameter must have the same client-error meaning
// on cluster detail as it has on the namespaces list. Restoring the old
// flattened cluster-detail response fails this test with 503 on the detail leg.
func TestClusterDetailNamespaceParamErrorMatchesNamespaceList_Integration(t *testing.T) {
	fx, _ := seedClusterListFixture(t)
	app := clusterNamespaceErrorApp()

	params := "?start_date=abc"
	detailCode, detailBody := clusterGET(t, app, fx.orgID, clusterListBase+"/prod-east"+params)
	listCode, listBody := clusterGET(t, app, fx.orgID, namespaceRecommendationListBase+params)

	require.Equal(t, http.StatusBadRequest, listCode, "namespace list body: %s", listBody)
	require.Equal(t, listCode, detailCode, "cluster detail body: %s", detailBody)
	require.JSONEq(t, string(listBody), string(detailBody))
	require.JSONEq(t, `{"status":"error","message":"invalid start_date format, use YYYY-MM-DD"}`, string(detailBody))
}

// A genuine namespace-detail query failure is not a client error. Inject it at
// the GORM row boundary so the test proves the namespace read itself failed.
// Converting every namespace-read error to 400 fails this test.
func TestClusterDetailNamespaceLookupFailureIsNamespace503_Integration(t *testing.T) {
	fx, _ := seedClusterListFixture(t)
	app := clusterNamespaceErrorApp()
	gormDB := database.GetDB()
	require.NotNil(t, gormDB)

	const callbackName = "test:issue1225:namespace_detail_read_failure"
	var calls atomic.Int32
	require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.TableExpr.SQL != "namespace_recommendation_sets ns" {
			return
		}
		calls.Add(1)
		// AddError stores the failure on tx; its return value is that same error.
		_ = tx.AddError(errors.New("injected namespace detail read failure"))
	}))
	t.Cleanup(func() {
		_ = gormDB.Callback().Row().Remove(callbackName)
	})

	code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/prod-east")

	require.Equal(t, int32(1), calls.Load(), "the namespace detail query must be intercepted exactly once")
	require.Equal(t, http.StatusServiceUnavailable, code, "body: %s", body)
	require.JSONEq(t, `{"status":"error","message":"unable to fetch cluster namespaces"}`, string(body))
}
