package api

import (
	"fmt"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
)

// GetWorkloadTypes handles GET /recommendations/openshift/workload-types.
// Returns distinct workload_type values for the authenticated org.
func GetWorkloadTypes(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	ctx := c.Request().Context()
	pool := db.GetPool()

	userPerms := get_user_permissions(c)

	// #752: server-owned cluster scope (review-found org-only reader).
	wtQuery := `SELECT DISTINCT workload_type
		 FROM org_container_keys
		 WHERE org_id = $1 AND workload_type != ''`
	wtArgs := []any{orgID}
	allowedClusters, scoped, scopeErr := dataClusterScope(ctx, orgID, userPerms)
	if scopeErr != nil {
		hlog.Errorf("failed to resolve cluster scope: %v", scopeErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "failed to resolve cluster scope",
		})
	}
	if scoped {
		wtQuery += fmt.Sprintf(` AND cluster_uuid::text = ANY($%d)`, len(wtArgs)+1)
		wtArgs = append(wtArgs, allowedClusters)
	}
	// #1162: the catalog is container-grain (org_container_keys carries a
	// namespace), so a project grant narrows the vocabulary to its namespaces.
	// Before this, a project-only caller read every workload type in the org.
	var namespaceFilter []string
	if allowedNamespaces, nsScoped := dataProjectScope(userPerms); nsScoped {
		if len(allowedNamespaces) == 0 {
			return c.JSON(http.StatusOK, echo.Map{"data": []string{}})
		}
		namespaceFilter = allowedNamespaces
	}
	if namespaceFilter != nil {
		wtQuery += fmt.Sprintf(` AND namespace = ANY($%d::text[])`, len(wtArgs)+1)
		wtArgs = append(wtArgs, namespaceFilter)
	}
	wtQuery += ` ORDER BY workload_type`

	rows, err := pool.Query(ctx, wtQuery, wtArgs...)
	if err != nil {
		hlog.Errorf("failed to query workload types: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "failed to query workload types",
		})
	}
	defer rows.Close()

	var types []string
	for rows.Next() {
		var wt string
		if err := rows.Scan(&wt); err != nil {
			hlog.Errorf("failed to scan workload type row: %v", err)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "failed to read workload types",
			})
		}
		types = append(types, wt)
	}
	if err := rows.Err(); err != nil {
		hlog.Errorf("workload type rows iteration error: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "failed to read workload types",
		})
	}

	if types == nil {
		types = []string{}
	}

	return c.JSON(http.StatusOK, echo.Map{
		"data": types,
	})
}
