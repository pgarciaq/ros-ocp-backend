package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestResolveClusterFilterUUID: the resolver maps a client cluster filter
// to the UUID the currency layer keys on (#790 review Important 2: the raw
// alias previously reached fetchClusterCurrency, failed the Koku cluster
// lookup, and silently fell back to USD for non-USD orgs).
func TestResolveClusterFilterUUID(t *testing.T) {
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() {
		database.DB = nil
		database.Pool = nil
	})
	ctx := context.Background()

	const orgID = "org-resolver-unit"
	const clusterB = "99999999-9999-9999-9999-999999999999"
	// clusterC carries hex letters on purpose: an all-digit UUID survives
	// strings.ToUpper unchanged, which would green the #951 assertion with the
	// bug still present (adversarial fixtures, docs/agents/adversarial-fixtures.md).
	const clusterC = "abcdef01-2345-4678-89ab-cdef01234567"
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	for _, cl := range []struct{ uuid, alias string }{
		{testutil.TestClusterUUID, "alpha-a"},
		{clusterB, "beta-b"},
		{clusterC, "gamma-g"},
	} {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $2, $1, $3, 'src-r', now()) ON CONFLICT DO NOTHING`, cl.uuid, orgID, cl.alias)
		require.NoError(t, err)
	}

	assert.Equal(t, clusterB, resolveClusterFilterUUID(ctx, pool, orgID, "beta-b"),
		"an alias resolves to its org-scoped cluster UUID (currency keys on the UUID, not the alias)")
	assert.Equal(t, clusterB, resolveClusterFilterUUID(ctx, pool, orgID, "BETA"),
		"partial/case-varied aliases resolve with the same ILIKE semantics as the predicate")
	assert.Equal(t, clusterB, resolveClusterFilterUUID(ctx, pool, orgID, clusterB),
		"a UUID filter passes through unchanged")
	assert.Equal(t, clusterC, resolveClusterFilterUUID(ctx, pool, orgID, strings.ToUpper(clusterC)),
		"a UUID filter is returned canonical — the downstream cluster lookup keys on the lowercase DB text (#951)")
	assert.Equal(t, "", resolveClusterFilterUUID(ctx, pool, orgID, "no-such-cluster"),
		"an unknown alias resolves to empty (org-level currency default)")
	assert.Equal(t, "", resolveClusterFilterUUID(ctx, pool, orgID, ""),
		"an empty filter resolves to empty")
	assert.Equal(t, "", resolveClusterFilterUUID(ctx, pool, "other-org", "beta-b"),
		"another org's alias does not resolve (org-scoped)")

	// A legitimate no-match is not a failure and must stay out of the log: an
	// unknown alias is a documented 200 + empty, and warning on it would make
	// the degradation warning (#953) useless noise.
	var buf bytes.Buffer
	prev := logging.GetLogger().Logger.Out
	if prev == nil {
		prev = os.Stderr
	}
	logging.SetOutput(&buf)
	t.Cleanup(func() { logging.SetOutput(prev) })
	assert.Equal(t, "", resolveClusterFilterUUID(ctx, pool, orgID, "no-such-alias"),
		"no match resolves to the default label")
	assert.NotContains(t, buf.String(), "did not resolve",
		"no match (pgx.ErrNoRows) is not a lookup failure and must not warn (#953)")

	// Nor is a client that hung up: the query is canceled, the response goes
	// nowhere, and warning on it would make every aborted request with a
	// cluster filter look like a currency-resolution failure.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	buf.Reset()
	assert.Equal(t, "", resolveClusterFilterUUID(canceled, pool, orgID, "team-a"),
		"a canceled request still degrades to the default label")
	assert.NotContains(t, buf.String(), "did not resolve",
		"a canceled request is not a lookup failure and must not warn (#953)")
}

// TestResolveClusterFilterUUIDs: the row-scope resolver returns EVERY match
// (#947), and a UUID filter comes back canonical (#951) — the set it is
// intersected with is lowercase cluster_uuid::text, so an uppercase filter
// would otherwise compare unequal in Go and silently return no rows.
func TestResolveClusterFilterUUIDs(t *testing.T) {
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() {
		database.DB = nil
		database.Pool = nil
	})
	ctx := context.Background()

	const orgID = "org-resolver-uuids"
	const clusterB = "99999999-9999-9999-9999-999999999999"
	const clusterC = "abcdef01-2345-4678-89ab-cdef01234567" // hex letters: ToUpper must change it
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	for _, cl := range []struct{ uuid, alias string }{
		{testutil.TestClusterUUID, "alpha-a"},
		{clusterB, "beta-b"},
		{clusterC, "gamma-g"},
	} {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $2, $1, $3, 'src-r', now()) ON CONFLICT DO NOTHING`, cl.uuid, orgID, cl.alias)
		require.NoError(t, err)
	}

	t.Run("uppercase UUID filter returns the canonical uuid", func(t *testing.T) {
		got, qErr := resolveClusterFilterUUIDs(ctx, pool, orgID, strings.ToUpper(clusterC))
		require.NoError(t, qErr)
		assert.Equal(t, []string{clusterC}, got,
			"an uppercase UUID filter must return the cluster, not no rows (#951)")
	})

	t.Run("alias substring returns every match", func(t *testing.T) {
		got, qErr := resolveClusterFilterUUIDs(ctx, pool, orgID, "a")
		require.NoError(t, qErr)
		assert.ElementsMatch(t, []string{testutil.TestClusterUUID, clusterB, clusterC}, got,
			"union semantics: every matching cluster, not the first (#947)")
	})

	t.Run("unknown alias resolves to nothing", func(t *testing.T) {
		got, qErr := resolveClusterFilterUUIDs(ctx, pool, orgID, "no-such-cluster")
		require.NoError(t, qErr)
		assert.Nil(t, got, "no match is not an error — the caller renders 200 + empty (#790)")
	})
}

// detailScopeFixture is one org with two aliased clusters, used by the
// single-object resolver tests.
type detailScopeFixture struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	orgID string
	alpha string
	beta  string
}

func newDetailScopeFixture(t *testing.T) detailScopeFixture {
	t.Helper()
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() {
		database.DB = nil
		database.Pool = nil
	})

	fx := detailScopeFixture{
		ctx:   context.Background(),
		pool:  pool,
		orgID: "org-detail-scope",
		alpha: testutil.TestClusterUUID,
		beta:  "99999999-9999-9999-9999-999999999999",
	}
	_, err := pool.Exec(fx.ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, fx.orgID)
	require.NoError(t, err)
	for _, cl := range []struct{ uuid, alias string }{
		{fx.alpha, "detail-team-a"},
		{fx.beta, "detail-team-b"},
	} {
		_, err = pool.Exec(fx.ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $2, $1, $3, 'src-detail', now()) ON CONFLICT DO NOTHING`, cl.uuid, fx.orgID, cl.alias)
		require.NoError(t, err)
	}
	return fx
}

func detailScopeRequest(params url.Values) echo.Context {
	req := httptest.NewRequest(http.MethodGet, "/?"+params.Encode(), nil)
	return echo.New().NewContext(req, httptest.NewRecorder())
}

// TestResolveDetailClusterScopeModes pins the single-object resolver (#977).
// The ten routes that render one object, or one per-cluster series, used to
// read a single spelling — so filter[exact:cluster] and exclude[cluster] were
// accepted by the query gate and then answered 200 with the unfiltered object.
// The contract is the list readers': identity, filter[cluster] and
// filter[exact:cluster] union, exclude subtracts, the grant narrows — and the
// grant semantics the removed single-value helper carried survive the
// refactor (#950/#753).
func TestResolveDetailClusterScopeModes(t *testing.T) {
	fx := newDetailScopeFixture(t)
	resolve := func(t *testing.T, identity string, allowed []string, unrestricted bool, params url.Values) (detailClusterScope, error) {
		t.Helper()
		return resolveDetailClusterScope(fx.ctx, fx.pool, fx.orgID, allowed, unrestricted, []string{identity}, detailScopeRequest(params))
	}
	requireUserErr := func(t *testing.T, err error, want string) {
		t.Helper()
		var pe *ParamError
		require.Error(t, err)
		require.True(t, errors.As(err, &pe) && pe.UserErr, "want the client-facing 400, got %v", err)
		assert.Contains(t, err.Error(), want)
	}

	t.Run("identity UUID binds without a cluster row when the grant is unrestricted", func(t *testing.T) {
		// A UUID is the cluster, so an unrestricted caller needs no lookup: a
		// cluster the `clusters` table does not list yet must still bind (#950).
		unregistered := "7c9e6679-7425-40de-944b-e07fc1f90ae7"
		got, gErr := resolve(t, unregistered, nil, true, url.Values{})
		require.NoError(t, gErr)
		assert.Equal(t, []string{unregistered}, got.Clusters)
		assert.True(t, got.Active, "an identity-only request is an active scope")
		assert.Equal(t, unregistered, got.Label)
	})

	t.Run("alias substring unions every match", func(t *testing.T) {
		got, gErr := resolve(t, "detail-team", nil, true, url.Values{})
		require.NoError(t, gErr)
		assert.ElementsMatch(t, []string{fx.alpha, fx.beta}, got.Clusters)
		assert.Equal(t, "detail-team", got.Label)
	})

	t.Run("exact is a whole case-insensitive alias, not a substring", func(t *testing.T) {
		one, gErr := resolve(t, "", nil, true, url.Values{"filter[exact:cluster]": {"DETAIL-TEAM-B"}})
		require.NoError(t, gErr)
		assert.Equal(t, []string{fx.beta}, one.Clusters)
		assert.Equal(t, "DETAIL-TEAM-B", one.Label)

		substr, gErr := resolve(t, "", nil, true, url.Values{"filter[exact:cluster]": {"detail-team"}})
		require.NoError(t, gErr)
		assert.Empty(t, substr.Clusters, "exact binds the alias literally; no alias is called detail-team")
	})

	t.Run("repeated includes are OR'd, not collapsed to the first", func(t *testing.T) {
		got, gErr := resolve(t, "", nil, true, url.Values{"filter[cluster]": {"detail-team-a", "detail-team-b"}})
		require.NoError(t, gErr)
		assert.ElementsMatch(t, []string{fx.alpha, fx.beta}, got.Clusters)
	})

	t.Run("identity, exact and exclude compose into one set", func(t *testing.T) {
		got, gErr := resolve(t, fx.alpha, nil, true, url.Values{
			"filter[exact:cluster]": {"detail-team-b"},
			"exclude[cluster]":      {"detail-team-a"},
		})
		require.NoError(t, gErr)
		assert.Equal(t, []string{fx.beta}, got.Clusters)
	})

	t.Run("ambiguity is judged after exclude subtracts", func(t *testing.T) {
		got, gErr := resolve(t, "detail-team", nil, true, url.Values{"exclude[cluster]": {"detail-team-b"}})
		require.NoError(t, gErr)
		assert.Equal(t, []string{fx.alpha}, got.Clusters,
			"the alias matched two clusters; excluding one leaves a deterministic single-cluster answer")
	})

	t.Run("keeping and dropping the same value is the shared 400", func(t *testing.T) {
		_, gErr := resolve(t, "detail-team-a", nil, true, url.Values{"exclude[cluster]": {"DETAIL-TEAM-A"}})
		requireUserErr(t, gErr, "exclude and include cannot share values for cluster")
	})

	t.Run("exclude colliding with exact keeps the ORM path's 400", func(t *testing.T) {
		_, gErr := resolve(t, "", nil, true, url.Values{
			"filter[exact:cluster]": {"detail-team-a"},
			"exclude[cluster]":      {"DETAIL-TEAM-A"},
		})
		requireUserErr(t, gErr, "exclude and exact cannot share values for cluster")
	})

	t.Run("restricted grant intersects the resolved set", func(t *testing.T) {
		got, gErr := resolve(t, "detail-team", []string{fx.beta}, false, url.Values{})
		require.NoError(t, gErr)
		assert.Equal(t, []string{fx.beta}, got.Clusters)
	})

	t.Run("restricted caller with an empty grant reads nothing", func(t *testing.T) {
		got, gErr := resolve(t, "detail-team", nil, false, url.Values{})
		require.NoError(t, gErr)
		assert.Empty(t, got.Clusters, "an absent grant is not unrestricted access (#753)")
	})

	t.Run("no match is an empty scope, not an error", func(t *testing.T) {
		got, gErr := resolve(t, "no-such-cluster", nil, true, url.Values{})
		require.NoError(t, gErr)
		assert.Empty(t, got.Clusters)
		assert.True(t, got.Active)
	})

	t.Run("label follows include, then exact, then identity", func(t *testing.T) {
		got, gErr := resolve(t, fx.alpha, nil, true, url.Values{
			"filter[cluster]":       {"detail-team-b"},
			"filter[exact:cluster]": {"detail-team-a"},
		})
		require.NoError(t, gErr)
		assert.Equal(t, "detail-team-b", got.Label,
			"the currency label is the plain include, as on the list readers")
	})
}

// TestResolveDetailClusterScopeReportsLookupFailure: a failed lookup must be
// reported, not flattened into "the filter matched nothing" (#953) — the caller
// answers 503, never an empty object.
func TestResolveDetailClusterScopeReportsLookupFailure(t *testing.T) {
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	dead, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?connect_timeout=2")
	require.NoError(t, err)
	defer dead.Close()

	_, gErr := resolveDetailClusterScope(context.Background(), dead, "org-1", nil, true, nil,
		detailScopeRequest(url.Values{"filter[cluster]": {"team-a"}}))
	require.Error(t, gErr, "a failed lookup must not be reported as 'nothing matched' (#953)")
	assert.Contains(t, gErr.Error(), "team-a",
		"the error names the filter it failed to resolve, so the log identifies the request (#953)")
}

// TestResolveClusterFilterUUIDsReportsLookupFailure: a failed lookup must be
// reported, not rendered as "nothing matched" (#953). A lazily-connected pool
// against a dead DSN fails at Query, so this needs no container.
func TestResolveClusterFilterUUIDsReportsLookupFailure(t *testing.T) {
	dead, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?connect_timeout=2")
	require.NoError(t, err)
	defer dead.Close()

	got, qErr := resolveClusterFilterUUIDs(context.Background(), dead, "org-1", "team-a")
	require.Error(t, qErr, "a failed lookup must not be reported as 'nothing matched' (#953)")
	assert.Nil(t, got)
	assert.Contains(t, qErr.Error(), "team-a",
		"the error names the filter it failed to resolve, so the log identifies the request (#953)")
}

// TestResolveClusterFilterUUIDFirstMatchIsDeterministic: a substring alias can
// match several clusters, and the currency label keys on the first one. With no
// ORDER BY that is heap order — the same request can be priced in different
// currencies across calls and replicas (#954a). The first match is pinned to
// the lowest canonical cluster UUID.
func TestResolveClusterFilterUUIDFirstMatchIsDeterministic(t *testing.T) {
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const orgID = "org-resolver-order"
	const small = "11111111-1111-4111-8111-111111111111"
	const large = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	// The LARGER uuid is inserted first and carries the alphabetically earlier
	// alias: both plausible plans (heap order, alias-ordered index) return it,
	// so the assertion fails pre-fix on this fixture instead of by luck.
	for _, cl := range []struct{ uuid, alias string }{
		{large, "cur-first"},
		{small, "cur-second"},
	} {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $2, $1, $3, 'src-r', now()) ON CONFLICT DO NOTHING`, cl.uuid, orgID, cl.alias)
		require.NoError(t, err)
	}

	assert.Equal(t, small, resolveClusterFilterUUID(ctx, pool, orgID, "cur-"),
		"first match is the lowest canonical UUID, not heap order (#954a)")
}

// TestResolveClusterFilterUUIDDegradesOnLookupFailure pins the deliberate
// asymmetry with resolveClusterFilterUUIDs (#953): the display-currency label
// is best-effort — it never fails the request — but the degradation must be
// VISIBLE, because an unlogged "" is indistinguishable from "no filter" when
// someone debugs a wrong currency.
func TestResolveClusterFilterUUIDDegradesOnLookupFailure(t *testing.T) {
	var buf bytes.Buffer
	// Capture the process logger, then restore whatever writer was there:
	// this package has parallel tests, and the default is not ours to assume.
	prev := logging.GetLogger().Logger.Out
	if prev == nil {
		prev = os.Stderr
	}
	logging.SetOutput(&buf)
	t.Cleanup(func() { logging.SetOutput(prev) })

	dead, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?connect_timeout=2")
	require.NoError(t, err)
	defer dead.Close()

	assert.Equal(t, "", resolveClusterFilterUUID(context.Background(), dead, "org-1", "team-a"),
		"the currency label degrades to the org default; it does not fail the request (#953)")
	out := buf.String()
	assert.Contains(t, out, "team-a",
		"the warning names the filter value that could not be resolved")
	assert.Contains(t, out, "currency",
		"the warning says what degraded, so the log does not read as a cluster-scope failure (#953)")
}
