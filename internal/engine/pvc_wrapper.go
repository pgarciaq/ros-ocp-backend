package engine

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/core"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/pvc"
)

// RecommendPVCs resolves org-level PVC threshold settings and notification
// thresholds, then delegates to pvc.RecommendPVCs.
func RecommendPVCs(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, terms []core.TermConfig) ([]pvc.PVCRec, error) {
	pvcSettings, err := ResolvePVCThresholdSettings(ctx, pool, orgID)
	if err != nil {
		return nil, fmt.Errorf("load pvc thresholds: %w", err)
	}
	settings := pvc.ThresholdSettings{
		OversizedThreshold:        pvcSettings.OversizedThreshold,
		NearFullThreshold:         pvcSettings.NearFullThreshold,
		MinTrendDays:              pvcSettings.MinTrendDays,
		RecommendedSizeMultiplier: pvcSettings.RecommendedSizeMultiplier,
		MinRecommendedGiB:         pvcSettings.MinRecommendedGiB,
		DaysToFullAlert:           pvcSettings.DaysToFullAlert,
	}
	notifTh, err := pvcNotificationThresholds(ctx, pool, orgID)
	if err != nil {
		return nil, err
	}
	return pvc.RecommendPVCs(ctx, pool, orgID, clusterUUID, terms, settings, notifTh)
}

// pvcNotificationThresholds resolves the notification thresholds PVC
// evaluation runs with. It must be the org's resolved container thresholds:
// PVC recommendations are per-workload memory/CPU assessments, so a tenant's
// low_confidence_threshold / sparse_data_threshold override is supposed to
// reach them the way it reaches container and namespace notifications. The
// platform defaults used here before meant the same override produced two
// different notification sets depending on the recommendation type (#1068).
func pvcNotificationThresholds(ctx context.Context, pool *pgxpool.Pool, orgID string) (core.NotificationThresholds, error) {
	sizing, err := ResolveContainerSizingThresholds(ctx, pool, orgID)
	if err != nil {
		return core.NotificationThresholds{}, fmt.Errorf("load container thresholds for pvc notifications: %w", err)
	}
	return core.NotificationThresholdsFromSizing(sizing), nil
}
