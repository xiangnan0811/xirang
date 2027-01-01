package gorm

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xirang/backend/internal/apperr"
	"xirang/backend/internal/model"
	"xirang/backend/internal/nodeprobe"
	"xirang/backend/internal/policy"
	"xirang/backend/internal/repository"
)

var _ repository.NodeRepository = (*NodeRepository)(nil)

// NodeRepository implements repository.NodeRepository using GORM.
type NodeRepository struct {
	db *gorm.DB
}

// NewNodeRepository creates a new NodeRepository.
func NewNodeRepository(db *gorm.DB) *NodeRepository {
	return &NodeRepository{db: db}
}

// FindByID returns a node by its primary key.
func (r *NodeRepository) FindByID(ctx context.Context, id uint) (*model.Node, error) {
	var node model.Node
	if err := r.db.WithContext(ctx).First(&node, id).Error; err != nil {
		return nil, apperr.WrapDBError(err)
	}
	return &node, nil
}

// FindByIDWithSSHKey returns a node by its primary key with SSHKey preloaded.
func (r *NodeRepository) FindByIDWithSSHKey(ctx context.Context, id uint) (*model.Node, error) {
	var node model.Node
	if err := r.db.WithContext(ctx).Preload("SSHKey").First(&node, id).Error; err != nil {
		return nil, apperr.WrapDBError(err)
	}
	return &node, nil
}

// FindByHost returns a node by its host field.
func (r *NodeRepository) FindByHost(ctx context.Context, host string) (*model.Node, error) {
	var node model.Node
	if err := r.db.WithContext(ctx).Where("host = ?", host).First(&node).Error; err != nil {
		return nil, apperr.WrapDBError(err)
	}
	return &node, nil
}

// List returns all nodes.
func (r *NodeRepository) List(ctx context.Context) ([]model.Node, error) {
	var nodes []model.Node
	if err := r.db.WithContext(ctx).Find(&nodes).Error; err != nil {
		return nil, apperr.WrapDBError(err)
	}
	return nodes, nil
}

// Create inserts a new node.
func (r *NodeRepository) Create(ctx context.Context, node *model.Node) error {
	return r.withPinnedSSHKey(ctx, node, false, nil, func(tx *gorm.DB, _ *model.Node) error {
		return tx.Create(node).Error
	})
}

// withPinnedSSHKey locks the node before the selected key, and reads the
// trigger-updated response while those locks still protect the transaction.
func (r *NodeRepository) withPinnedSSHKey(ctx context.Context, node *model.Node, update bool, prepare func(*model.Node) error, write func(*gorm.DB, *model.Node) error) error {
	var options *sql.TxOptions
	if r.db.Name() == "postgres" {
		options = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		switch tx.Name() {
		case "postgres":
			if err := tx.Exec("LOCK TABLE nodes IN ROW EXCLUSIVE MODE").Error; err != nil {
				return err
			}
		case "sqlite":
			if err := tx.Exec("UPDATE nodes SET id = id WHERE 1 = 0").Error; err != nil {
				return err
			}
		}
		var existing model.Node
		if update {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&existing, node.ID).Error; err != nil {
				return err
			}
		}
		if prepare != nil {
			if err := prepare(&existing); err != nil {
				return err
			}
		}
		if node.SSHKeyID != nil && *node.SSHKeyID > 0 {
			var key model.SSHKey
			if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").First(&key, *node.SSHKeyID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return repository.ErrNodeSSHKeyNotFound
				}
				return err
			}
		}
		if err := write(tx, &existing); err != nil {
			return err
		}
		var saved model.Node
		if err := tx.Preload("SSHKey").First(&saved, node.ID).Error; err != nil {
			return err
		}
		// Migrated databases always populate the revision. AutoMigrate-only
		// fixtures do not have the probe state table or revision triggers.
		if update && saved.ConfigRevision != "" {
			nodes := []model.Node{saved}
			if _, err := nodeprobe.LoadEvidence(tx, nodes); err != nil {
				return err
			}
			saved = nodes[0]
		}
		*node = saved
		return nil
	}, options)
	return apperr.WrapDBError(err)
}

// Update writes configuration fields without overwriting probe or backup results.
func (r *NodeRepository) Update(ctx context.Context, node *model.Node, options repository.NodeUpdateOptions) error {
	fields := []string{"Name", "Host", "Port", "Username", "AuthType", "SSHKeyID", "Tags", "BackupDir", "UseSudo", "Archived", "EscalationPolicyID", "UpdatedAt"}
	if options.UpdateStatus {
		fields = append(fields, "Status")
	}
	if options.UpdateBasePath {
		fields = append(fields, "BasePath")
	}
	prepare := func(existing *model.Node) error {
		if options.ExpectedRevision != nil && *options.ExpectedRevision != existing.ConfigRevision {
			return repository.ErrNodeRevisionConflict
		}
		start, end, expiry := captureNodeTime(existing.MaintenanceStart), captureNodeTime(existing.MaintenanceEnd), captureNodeTime(existing.ExpiryDate)
		password, privateKey := existing.Password, existing.PrivateKey
		if options.Merge != nil {
			if err := options.Merge(existing); err != nil {
				return err
			}
			*node = *existing
		}
		if options.ApplyTimes != nil {
			if err := options.ApplyTimes(existing); err != nil {
				return err
			}
			node.MaintenanceStart, node.MaintenanceEnd, node.ExpiryDate = existing.MaintenanceStart, existing.MaintenanceEnd, existing.ExpiryDate
		}
		if start.changed(existing.MaintenanceStart) {
			fields = append(fields, "MaintenanceStart")
		}
		if end.changed(existing.MaintenanceEnd) {
			fields = append(fields, "MaintenanceEnd")
		}
		if expiry.changed(existing.ExpiryDate) {
			fields = append(fields, "ExpiryDate")
		}
		if node.Password != password {
			fields = append(fields, "Password")
		}
		if node.PrivateKey != privateKey {
			fields = append(fields, "PrivateKey")
		}
		return nil
	}
	write := func(tx *gorm.DB, _ *model.Node) error {
		result := tx.Model(node).Select(fields).Updates(node)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	}
	return r.withPinnedSSHKey(ctx, node, true, prepare, write)
}

type nodeTimeSnapshot struct {
	value time.Time
	valid bool
}

func captureNodeTime(value *time.Time) nodeTimeSnapshot {
	if value == nil {
		return nodeTimeSnapshot{}
	}
	return nodeTimeSnapshot{value: *value, valid: true}
}

func (snapshot nodeTimeSnapshot) changed(value *time.Time) bool {
	return snapshot.valid != (value != nil) || (snapshot.valid && !snapshot.value.Equal(*value))
}

// Delete removes a node by its primary key.
func (r *NodeRepository) Delete(ctx context.Context, id uint) error {
	return apperr.WrapDBError(r.db.WithContext(ctx).Delete(&model.Node{}, id).Error)
}

// ExistsByID returns true if a node with the given id exists.
func (r *NodeRepository) ExistsByID(ctx context.Context, id uint) (bool, error) {
	var count int64
	if err := r.db.WithContext(ctx).Model(&model.Node{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return false, apperr.WrapDBError(err)
	}
	return count > 0, nil
}

// DeleteWithAssociations deletes a node and its associated PolicyNode, Task,
// and Alert records in a single transaction.
func (r *NodeRepository) DeleteWithAssociations(ctx context.Context, id uint) error {
	var options *sql.TxOptions
	if r.db.Name() == "postgres" {
		options = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockNodeDeletionSpace(tx); err != nil {
			return err
		}
		var node model.Node
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&node, id).Error; err != nil {
			return err
		}
		if err := checkNodeDrillTargets(tx, []uint{id}); err != nil {
			return err
		}
		if err := lockNodeDeletionTasks(tx, []uint{id}); err != nil {
			return err
		}
		if err := checkNodeDeletionDependencies(tx, []uint{id}); err != nil {
			return err
		}
		if err := tx.Where("node_id = ?", id).Delete(&model.PolicyNode{}).Error; err != nil {
			return err
		}
		if err := tx.Where("node_id = ?", id).Delete(&model.Task{}).Error; err != nil {
			return err
		}
		if err := tx.Where("node_id = ?", id).Delete(&model.Alert{}).Error; err != nil {
			return err
		}
		return tx.Delete(&model.Node{}, id).Error
	}, options)
}

// Lock ownership before nodes and fence rotation before taking node row locks.
func lockNodeDeletionSpace(tx *gorm.DB) error {
	if err := policy.LockTargetOwnershipSpace(tx); err != nil {
		return err
	}
	if tx.Name() == "postgres" {
		return tx.Exec("LOCK TABLE nodes IN ROW EXCLUSIVE MODE").Error
	}
	return nil
}

// Batch retry locks tasks before nodes. Do not wait on its task rows while
// holding nodes, or the two paths can deadlock.
func lockNodeDeletionTasks(tx *gorm.DB, ids []uint) error {
	if tx.Name() != "postgres" {
		return nil
	}
	var tasks []model.Task
	return tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}).
		Select("id").Where("node_id IN ?", ids).Order("id").Find(&tasks).Error
}

// TriggerDrill and the drill scanner use drill_enabled independently of the
// policy's enabled/template flags. Disabled drills may retain legacy targets.
func checkNodeDrillTargets(tx *gorm.DB, ids []uint) error {
	var count int64
	if err := tx.Model(&model.Policy{}).Where("drill_enabled = ? AND drill_target_node_id IN ?", true, ids).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return repository.ErrNodeDrillTargetInUse
	}
	return nil
}

// checkNodeDeletionDependencies runs after the node and task locks and before
// any mutation. A point's frozen node is provenance, not a deletion reference:
// its producing task may have moved while the point remains readable.
func checkNodeDeletionDependencies(tx *gorm.DB, ids []uint) error {
	var source struct{ NodeID, TaskID uint }
	result := tx.Table("task_backup_source_nodes AS s").
		Select("s.node_id, s.task_id").
		Joins("JOIN tasks AS t ON t.id = s.task_id").
		Where("s.node_id IN ? AND t.node_id NOT IN ?", ids, ids).
		Order("s.node_id, s.task_id").Limit(1).Scan(&source)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		return &repository.NodeDeletionDependency{NodeID: source.NodeID, TaskID: source.TaskID, Kind: "task_source"}
	}

	var pausedSource struct{ NodeID, TaskID uint }
	result = tx.Table("task_run_source_nodes AS s").
		Select("s.node_id, r.task_id").
		Joins("JOIN task_runs AS r ON r.id = s.run_id").
		Where("s.node_id IN ? AND s.pause_writers = ? AND r.status IN ?", ids, true, model.TaskRunActiveStatuses()).
		Order("s.node_id, r.id").Limit(1).Scan(&pausedSource)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		return &repository.NodeDeletionDependency{NodeID: pausedSource.NodeID, TaskID: pausedSource.TaskID, Kind: "active_task_run"}
	}

	var point struct {
		ID     string
		NodeID uint
		TaskID uint
	}
	now := time.Now().UTC()
	result = tx.Table("recovery_points AS p").
		Select("p.id, t.id AS task_id, t.node_id").
		Joins("LEFT JOIN task_runs AS r ON r.id = p.producing_task_run_id").
		Joins("JOIN tasks AS t ON t.id = p.producing_task_id OR t.id = r.task_id").
		Where("t.node_id IN ?", ids).
		Where(`(p.state IN ? OR EXISTS (SELECT 1 FROM recovery_point_lifecycle_attempts a WHERE a.recovery_point_id = p.id AND a.phase <> ?) OR EXISTS (SELECT 1 FROM recovery_point_leases l WHERE l.recovery_point_id = p.id AND l.status = ? AND l.lease_expires_at > ? AND l.absolute_deadline > ?))`,
			[]string{"observed", "preparing", "verifying", "committed", "degraded", "expiring", "purge_blocked"}, "complete", "active", now, now).
		Order("t.node_id, p.id").Limit(1).Scan(&point)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		return &repository.NodeDeletionDependency{NodeID: point.NodeID, TaskID: point.TaskID, PointID: point.ID, Kind: "recovery_point"}
	}

	binding, err := retainedBindingDependency(tx, ids)
	if err != nil {
		return err
	}
	if binding != nil {
		return binding
	}

	var run struct{ NodeID, TaskID uint }
	result = tx.Table("task_runs AS r").
		Select("CASE WHEN t.node_id IN ? THEN t.node_id ELSE r.node_id_snapshot END AS node_id, r.task_id", ids).
		Joins("JOIN tasks AS t ON t.id = r.task_id").
		Where("(t.node_id IN ? OR r.node_id_snapshot IN ?) AND r.status IN ?", ids, ids, model.TaskRunActiveStatuses()).
		Order("r.id").Limit(1).Scan(&run)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		return &repository.NodeDeletionDependency{NodeID: run.NodeID, TaskID: run.TaskID, Kind: "active_task_run"}
	}

	var drill struct{ NodeID, TaskID uint }
	result = tx.Table("restore_drill_evidences AS e").Select("e.sandbox_node_id AS node_id, e.task_id").
		Joins("LEFT JOIN task_runs AS r ON r.id = e.task_run_id").
		Where("e.sandbox_node_id IN ? AND (e.status IN ? OR r.status IN ?)", ids, model.TaskRunActiveStatuses(), model.TaskRunActiveStatuses()).
		Order("e.id").Limit(1).Scan(&drill)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 0 {
		return &repository.NodeDeletionDependency{NodeID: drill.NodeID, TaskID: drill.TaskID, Kind: "active_drill"}
	}

	for _, ref := range []struct{ table, column, kind string }{
		{"backup_asset_recovery_plans", "target_node_id", "recovery_plan"},
		{"backup_asset_recovery_plans", "database_target_node_id", "recovery_plan"},
		{"backup_asset_recovery_preflights", "target_node_id", "recovery_preflight"},
		{"backup_asset_recovery_jobs", "target_node_id", "recovery_job"},
		{"backup_asset_recovery_node_leases", "node_id", "recovery_node_lease"},
		{"backup_asset_recovery_node_leases", "database_node_id", "recovery_node_lease"},
	} {
		var node struct{ NodeID uint }
		result := tx.Table(ref.table).Select(ref.column+" AS node_id").Where(ref.column+" IN ?", ids).Order(ref.column).Limit(1).Scan(&node)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 0 {
			return &repository.NodeDeletionDependency{NodeID: node.NodeID, Kind: ref.kind}
		}
	}
	return nil
}

// BatchDeleteWithAssociations deletes multiple nodes and their associated
// records. Returns the number of deleted nodes and IDs that were not found.
func (r *NodeRepository) BatchDeleteWithAssociations(ctx context.Context, ids []uint) (int64, []uint, error) {
	var deleted int64
	var notFound []uint

	var options *sql.TxOptions
	if r.db.Name() == "postgres" {
		options = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockNodeDeletionSpace(tx); err != nil {
			return err
		}
		ordered := append([]uint(nil), ids...)
		sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
		var existingIDs []uint
		for i, id := range ordered {
			if i > 0 && ordered[i-1] == id {
				continue
			}
			var node model.Node
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&node, id).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			existingIDs = append(existingIDs, node.ID)
		}

		existSet := make(map[uint]struct{}, len(existingIDs))
		for _, eid := range existingIDs {
			existSet[eid] = struct{}{}
		}
		for _, id := range ids {
			if _, ok := existSet[id]; !ok {
				notFound = append(notFound, id)
			}
		}

		if len(existingIDs) == 0 {
			return nil
		}
		if err := checkNodeDrillTargets(tx, existingIDs); err != nil {
			return err
		}
		if err := lockNodeDeletionTasks(tx, existingIDs); err != nil {
			return err
		}
		if err := checkNodeDeletionDependencies(tx, existingIDs); err != nil {
			return err
		}

		if err := tx.Where("node_id IN ?", existingIDs).Delete(&model.PolicyNode{}).Error; err != nil {
			return err
		}
		if err := tx.Where("node_id IN ?", existingIDs).Delete(&model.Task{}).Error; err != nil {
			return err
		}
		if err := tx.Where("node_id IN ?", existingIDs).Delete(&model.Alert{}).Error; err != nil {
			return err
		}

		result := tx.Where("id IN ?", existingIDs).Delete(&model.Node{})
		if result.Error != nil {
			return result.Error
		}
		deleted = result.RowsAffected
		return nil
	}, options)
	if err != nil {
		return 0, nil, err
	}
	return deleted, notFound, nil
}

// FindSSHKeyByID looks up an SSH key by its primary key.
func (r *NodeRepository) FindSSHKeyByID(ctx context.Context, id uint) (*model.SSHKey, error) {
	var key model.SSHKey
	if err := r.db.WithContext(ctx).First(&key, id).Error; err != nil {
		return nil, apperr.WrapDBError(err)
	}
	return &key, nil
}
