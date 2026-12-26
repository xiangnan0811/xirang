package handlers

import (
	"context"
	"strings"

	backuprepository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Only policy-generated tasks whose complete target is derived from the
// current policy and node are approved by a policy edit. A manually edited
// task is never promoted by an unrelated policy update.
func recordPolicyAutoLinks(ctx context.Context, tx *gorm.DB, p model.Policy, actorID uint) error {
	var tasks []model.Task
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("policy_id = ? AND source = ?", p.ID, "policy").Order("id").Find(&tasks).Error; err != nil {
		return err
	}
	var nodeIDs []uint
	if err := tx.Model(&model.PolicyNode{}).Where("policy_id = ?", p.ID).Pluck("node_id", &nodeIDs).Error; err != nil {
		return err
	}
	nodes := make(map[uint]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		nodes[id] = true
	}
	for _, task := range tasks {
		approved := actorID
		if !nodes[task.NodeID] || p.IsTemplate || task.ArchivedAt != nil || task.ExecutorType != "rsync" || strings.TrimSpace(task.ExecutorConfig) != "" || task.RsyncSource != p.SourcePath || task.RsyncTarget != policy.PolicyNodeTargetPath(p.TargetPath, p.ID, task.NodeID) {
			approved = 0
		}
		if err := backuprepository.SetAutoLinkGrantTx(ctx, tx, task.ID, approved); err != nil {
			return err
		}
	}
	return nil
}
