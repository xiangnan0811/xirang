package task

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"gorm.io/gorm"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// The task lock protects the configuration from validation through insertion
// of both the run and its complete source snapshot. Only nodes on which this
// execution may stop writers participate in the additional write boundary.
func taskSourceSnapshot(entity model.Task) ([]model.TaskRunSourceNode, error) {
	if !strings.EqualFold(strings.TrimSpace(entity.ExecutorType), backupsource.ExecutorType) {
		return nil, nil
	}
	cfg, err := backupsource.Decode(entity.BackupSourcesJSON)
	if err != nil {
		return nil, errTaskRunBackupBindingMismatch
	}
	if cfg.Version == 1 {
		return nil, nil
	}
	members := map[uint]bool{entity.NodeID: false}
	for _, source := range cfg.Sources {
		members[source.NodeID] = members[source.NodeID] || source.PauseWriters
	}
	rows := make([]model.TaskRunSourceNode, 0, len(members))
	for nodeID, pause := range members {
		rows = append(rows, model.TaskRunSourceNode{NodeID: nodeID, PauseWriters: pause})
	}
	slices.SortFunc(rows, func(a, b model.TaskRunSourceNode) int { return cmp.Compare(a.NodeID, b.NodeID) })
	return rows, nil
}

func taskWriteNodes(primary uint, rows []model.TaskRunSourceNode) []uint {
	if len(rows) == 0 {
		return []uint{primary}
	}
	ids := make([]uint, 0, len(rows))
	for _, row := range rows {
		if row.NodeID == primary || row.PauseWriters {
			ids = append(ids, row.NodeID)
		}
	}
	return ids
}

func (m *Manager) admitRunSources(ctx context.Context, tx *gorm.DB, entity model.Task, restore bool) ([]model.TaskRunSourceNode, error) {
	rows, err := taskSourceSnapshot(entity)
	if err != nil {
		return nil, err
	}
	writeNodes := taskWriteNodes(entity.NodeID, rows)
	if m.nodeWriteAdmission != nil {
		for _, id := range writeNodes {
			if err := m.nodeWriteAdmission.AdmitTaskTx(ctx, tx, id); err != nil {
				return nil, err
			}
		}
	}
	// Legacy restore holds a TaskRun rather than a recovery lease. Check both
	// directions while holding the same node rows as the reservation.
	if restore {
		var count int64
		if err := tx.Table("task_run_source_nodes AS src").Joins("JOIN task_runs AS active ON active.id = src.run_id").Where("src.node_id = ? AND src.pause_writers = ? AND active.status IN ?", entity.NodeID, true, model.TaskRunActiveStatuses()).Count(&count).Error; err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, ErrNodeWriteConflict
		}
	} else if len(rows) > 0 {
		var count int64
		if err := tx.Model(&model.TaskRun{}).Where("node_id_snapshot IN ? AND trigger_type = ? AND status IN ?", writeNodes, "restore", model.TaskRunActiveStatuses()).Count(&count).Error; err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, ErrNodeWriteConflict
		}
	}
	return rows, nil
}

func saveRunSources(tx *gorm.DB, runID uint, rows []model.TaskRunSourceNode) error {
	if len(rows) == 0 {
		return nil
	}
	for i := range rows {
		rows[i].RunID = runID
	}
	return tx.Create(&rows).Error
}

// Local compatibility markers are protected in the same order as durable
// admission. No caller waits for a worker while holding these locks.
type taskNodeLocks struct {
	locks     []*sync.Mutex
	restoring bool
}

func (group taskNodeLocks) Unlock() {
	for i := len(group.locks) - 1; i >= 0; i-- {
		group.locks[i].Unlock()
	}
}
func (m *Manager) lockTaskNodes(ctx context.Context, entity model.Task) (taskNodeLocks, error) {
	var group taskNodeLocks
	rows, err := taskSourceSnapshot(entity)
	if err != nil {
		return group, err
	}
	for _, id := range taskWriteNodes(entity.NodeID, rows) {
		mu := m.nodeLock(id)
		if !acquireLockWithContext(ctx, mu) {
			group.Unlock()
			return taskNodeLocks{}, ctx.Err()
		}
		group.locks = append(group.locks, mu)
		group.restoring = group.restoring || m.isNodeRestoring(id)
	}
	return group, nil
}
