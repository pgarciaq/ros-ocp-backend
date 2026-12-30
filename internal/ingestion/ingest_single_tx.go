package ingestion

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
)

// commitContainerDigestsInSingleTx is the EOF fast path for small files: the
// container digests commit in one transaction instead of chunked batches.
//
// It deliberately carries container digests only. GPU/node digests used to
// ride this transaction, which meant an auxiliary write failure rolled the
// container data back and failed the whole file (#1009, ADR-0102). The
// auxiliary flushes now run after this commit, non-fatally.
func commitContainerDigestsInSingleTx(
	ctx context.Context,
	pool *pgxpool.Pool,
	grouped map[DigestKey][]metricSample,
	scheduleCache *bhschedule.Cache,
	orgID, clusterUUID string,
) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin ingest tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := db.SetLocalIngestStatementTimeout(ctx, tx); err != nil {
		return fmt.Errorf("set ingest statement timeout: %w", err)
	}

	skips := 0
	if len(grouped) > 0 {
		skips, err = upsertContainerDigestsOnSender(ctx, tx, grouped, scheduleCache)
		if err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit ingest tx: %w", err)
	}
	// Counted after the commit (#1231): a rolled-back attempt refuses
	// nothing, and this path has no retry to double-count.
	if skips > 0 {
		metrics.IncDigestShrinkSkips("container", skips)
		logging.ForOrg(orgID, clusterUUID).Warnf(
			"ProcessCSVToDigests: refused %d less-complete digest delivery day(s) (sample_count shrink, #1231)", skips)
	}
	logging.ForOrg(orgID, clusterUUID).Infof("ProcessCSVToDigests: committed container digests in single tx")
	return nil
}
