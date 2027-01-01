package backupsource

import (
	"fmt"
	"sort"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SyncCredentials validates and replaces all source references in the caller's
// transaction. Credential rows are locked in ascending order before writing.
func SyncCredentials(tx *gorm.DB, taskID uint, config Config) error {
	ids := make(map[uint]struct{})
	for _, source := range config.Sources {
		if source.Kind == KindPostgres {
			ids[source.CredentialID] = struct{}{}
		}
	}
	ordered := make([]uint, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	for _, id := range ordered {
		var credential struct {
			ID   uint
			Type string
		}
		result := tx.Table("app_credentials").Select("id", "type").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Take(&credential)
		if result.Error != nil {
			return fmt.Errorf("invalid source credential: %w", result.Error)
		}
		if credential.Type != "postgres" && credential.Type != "docker-postgres" {
			return fmt.Errorf("invalid source credential type")
		}
	}
	if err := tx.Exec("DELETE FROM task_backup_source_credentials WHERE task_id = ?", taskID).Error; err != nil {
		return err
	}
	for _, id := range ordered {
		if err := tx.Table("task_backup_source_credentials").Create(map[string]any{"task_id": taskID, "credential_id": id}).Error; err != nil {
			return err
		}
	}
	if config.Version == 2 {
		ids := make(map[uint]struct{}, len(config.Sources))
		for _, source := range config.Sources {
			if source.NodeID == 0 {
				return fmt.Errorf("invalid source node")
			}
			ids[source.NodeID] = struct{}{}
		}
		if len(ids) == 0 {
			return fmt.Errorf("invalid source nodes")
		}
		orderedNodes := make([]uint, 0, len(ids))
		for id := range ids {
			orderedNodes = append(orderedNodes, id)
		}
		sort.Slice(orderedNodes, func(i, j int) bool { return orderedNodes[i] < orderedNodes[j] })
		if err := ClearNodes(tx, taskID); err != nil {
			return err
		}
		for _, id := range orderedNodes {
			if err := tx.Table("task_backup_source_nodes").Create(map[string]any{"task_id": taskID, "node_id": id}).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// ClearNodes removes v2 references during a transition back to v1.
// Call in the same transaction as the task update.
func ClearNodes(tx *gorm.DB, taskID uint) error {
	return tx.Exec("DELETE FROM task_backup_source_nodes WHERE task_id = ?", taskID).Error
}
