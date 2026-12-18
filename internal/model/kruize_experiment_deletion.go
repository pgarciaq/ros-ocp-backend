package model

import (
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// KruizeExperimentDeletion is one Kruize experiment a destroyed cluster still
// owes a delete for (#1183).
//
// The names come from the cluster's `workloads` rows, and the analytics cleanup
// deletes exactly those rows in its last step. Resolving them before the cleanup
// (#1008) only helps the attempt that resolved them; a failure partway through
// the batched deletes, or a process death before the delete loop, lost the slice
// with the attempt. Staging makes the names survive so the replayed destroy can
// finish the deletes.
type KruizeExperimentDeletion struct {
	ID             uint      `gorm:"primaryKey;not null;autoIncrement"`
	OrgId          string    `gorm:"column:org_id;type:text;not null;uniqueIndex:kruize_experiment_deletions_scope,priority:1"`
	ClusterUUID    string    `gorm:"column:cluster_uuid;type:text;not null;uniqueIndex:kruize_experiment_deletions_scope,priority:2"`
	ExperimentName string    `gorm:"column:experiment_name;type:text;not null;uniqueIndex:kruize_experiment_deletions_scope,priority:3"`
	StagedAt       time.Time `gorm:"column:staged_at;not null"`
}

func (KruizeExperimentDeletion) TableName() string {
	return "kruize_experiment_deletions"
}

// StageKruizeExperimentDeletions records the experiments a destroyed cluster
// owes a delete for. Re-staging the same list is a no-op, so every replay of the
// Sources destroy event can call it unconditionally.
//
// Names are sorted before the insert: the unique index is
// (org_id, cluster_uuid, experiment_name), and a multi-row ON CONFLICT insert
// takes its row locks in statement order, so a deterministic order keeps two
// concurrent destroys of the same cluster from deadlocking
// (docs/agents/db-upsert-safety.md).
func StageKruizeExperimentDeletions(db *gorm.DB, orgID, clusterUUID string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	ordered := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		ordered = append(ordered, name)
	}
	if len(ordered) == 0 {
		return nil
	}
	slices.Sort(ordered)

	stagedAt := time.Now().UTC()
	rows := make([]KruizeExperimentDeletion, 0, len(ordered))
	for _, name := range ordered {
		rows = append(rows, KruizeExperimentDeletion{
			OrgId:          orgID,
			ClusterUUID:    clusterUUID,
			ExperimentName: name,
			StagedAt:       stagedAt,
		})
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 500).Error
}

// ListKruizeExperimentDeletions returns every experiment still owed a delete for
// a cluster, in staging order. It is read AFTER the analytics cleanup, so it —
// not the workloads rows — is what a replayed attempt deletes from.
func ListKruizeExperimentDeletions(db *gorm.DB, orgID, clusterUUID string) ([]string, error) {
	var rows []KruizeExperimentDeletion
	err := db.
		Where("org_id = ? AND cluster_uuid = ?", orgID, clusterUUID).
		Order("id").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.ExperimentName)
	}
	return names, nil
}

// ClearKruizeExperimentDeletions drops the cluster's staged rows once the
// experiment deletes have run.
func ClearKruizeExperimentDeletions(db *gorm.DB, orgID, clusterUUID string) error {
	return db.
		Where("org_id = ? AND cluster_uuid = ?", orgID, clusterUUID).
		Delete(&KruizeExperimentDeletion{}).Error
}
