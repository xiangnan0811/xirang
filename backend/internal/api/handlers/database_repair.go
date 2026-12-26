package handlers

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"xirang/backend/internal/backupasset"
	repository "xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/cronutil"
	"xirang/backend/internal/middleware"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
	"xirang/backend/internal/profile"
	"xirang/backend/internal/rsyncconfinement"
	"xirang/backend/internal/task"
)

type DatabaseRepairHandler struct {
	DB           *gorm.DB
	Repositories BackupRepositoryService
	Runner       TaskRunner
	Live         func() (bool, error)
}

type databaseCopyStatus struct {
	Status               string    `json:"status"`
	Size                 int64     `json:"size"`
	RunID                uint      `json:"run_id,omitempty"`
	Location             string    `json:"location,omitempty"`
	CheckedAt            time.Time `json:"checked_at"`
	Integrity            string    `json:"integrity"`
	ConfigurationChanged bool      `json:"configuration_changed"`
}

type repairView struct {
	CurrentHosts         map[uint]string     `json:"current_hosts,omitempty"`
	TaskID               uint                `json:"task_id"`
	Revision             string              `json:"revision"`
	State                string              `json:"state"`
	Reason               string              `json:"reason"`
	BackupScope          string              `json:"backup_scope"`
	AppProfile           string              `json:"app_profile"`
	SourceType           string              `json:"source_type"`
	TargetType           string              `json:"target_type"`
	OldCopy              *databaseCopyStatus `json:"old_copy,omitempty"`
	NewLocation          string              `json:"new_location,omitempty"`
	CanRepair            bool                `json:"can_repair"`
	ConfigurationChanged bool                `json:"configuration_changed"`
	CanResume            bool                `json:"can_resume"`
	Affected             []uint              `json:"affected_task_ids,omitempty"`
	ResumableTaskIDs     []uint              `json:"resumable_task_ids,omitempty"`
}

type databaseChange struct {
	task   model.Task
	record model.DatabaseBackupRepair
}

type repairPlan struct {
	view    repairView
	changes []databaseChange
}

func (p *repairPlan) block(reason string) {
	p.view.State = "blocked"
	p.view.Reason = reason
	p.view.CanRepair = false
}

type databaseArtifactRegistrar interface {
	RegisterDatabaseBackupArtifact(context.Context, uint) (model.DatabaseBackupArtifact, error)
}

// RegisterArtifact godoc
// @Summary 核实并接入旧版数据库副本供安全下载
// @Tags tasks
// @Security Bearer
// @Param id path int true "任务 ID"
// @Success 200 {object} handlers.Response
// @Router /tasks/{id}/database-repair/artifact [post]
func (h *DatabaseRepairHandler) RegisterArtifact(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var request struct{}
	if decodeStrictBackupRepositoryJSON(c, &request) != nil {
		respondBadRequest(c, "请求参数不合法")
		return
	}
	registrar, ok := h.Repositories.(databaseArtifactRegistrar)
	if !ok || !h.live() {
		respondServiceUnavailable(c, "备份资产服务尚未就绪")
		return
	}
	artifact, err := registrar.RegisterDatabaseBackupArtifact(c.Request.Context(), id)
	if err != nil {
		respondConflict(c, "历史副本无法核验或暂时无法接入")
		return
	}
	respondOK(c, gin.H{"artifact_id": artifact.ID})
}

// Preview godoc
// @Summary 查看数据库备份修复建议和旧副本状态
// @Tags tasks
// @Security Bearer
// @Param id path int true "任务 ID"
// @Success 200 {object} handlers.Response{data=repairView}
// @Router /tasks/{id}/database-repair [get]
func (h *DatabaseRepairHandler) Preview(c *gin.Context) { h.read(c, false) }

// Verify godoc
// @Summary 按原始清单核验旧数据库文件
// @Tags tasks
// @Security Bearer
// @Param id path int true "任务 ID"
// @Success 200 {object} handlers.Response{data=repairView}
// @Router /tasks/{id}/database-repair/verify [post]
func (h *DatabaseRepairHandler) Verify(c *gin.Context) { h.read(c, true) }

func (h *DatabaseRepairHandler) read(c *gin.Context, verify bool) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	admin := middleware.CurrentRole(c) == "admin"
	db := h.DB.WithContext(c.Request.Context())
	plan, err := loadRepairPlan(db, id, admin, false)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		respondNotFound(c, "任务不存在")
		return
	}
	if err != nil {
		respondServiceUnavailable(c, "暂时无法检查备份状态")
		return
	}
	view := plan.view
	if view.CanRepair && !h.live() && !canPrepareWithoutBinding(db, plan.changes) {
		view.CanRepair = false
		view.Reason = "binding_required"
		view.State = "blocked"
	}
	if verify && admin && view.OldCopy != nil {
		f, run, _, err := policy.OpenVerifiedDatabaseCopy(c.Request.Context(), db, id)
		if err == nil {
			err = f.Close()
		}
		if err == nil && run.ID == view.OldCopy.RunID {
			view.OldCopy.Integrity = "passed"
		} else if view.OldCopy.RunID != 0 {
			view.OldCopy.Integrity = "failed"
			if view.CanRepair {
				view.CanRepair = false
				view.State = "blocked"
				view.Reason = "copy_unavailable"
			}
		}
	}
	respondOK(c, view)
}
func canPrepareWithoutBinding(db *gorm.DB, changes []databaseChange) bool {
	for _, change := range changes {
		allowed, err := repository.CanPrepareUnlinkedDatabaseTarget(db.Statement.Context, db, change.task)
		if err != nil || !allowed {
			return false
		}
	}
	return len(changes) > 0
}

func (h *DatabaseRepairHandler) live() bool {
	if h.Live == nil || h.Repositories == nil {
		return false
	}
	live, err := h.Live()
	return err == nil && live
}

func inspectOldCopy(db *gorm.DB, t model.Task, r model.DatabaseBackupRepair, admin bool) (*databaseCopyStatus, error) {
	path := t.RsyncTarget
	if r.TaskID != 0 {
		path = r.OldTarget
	}
	if path == "" {
		return nil, nil
	}
	copy := &databaseCopyStatus{Status: "unavailable", Integrity: "unchecked", CheckedAt: time.Now().UTC()}
	run, e, err := policy.DatabaseCopyEvidence(db, t, r)
	if err == nil {
		copy.RunID = run.ID
		copy.ConfigurationChanged = r.TaskID == 0 && run.BackupConfigFingerprint != model.TaskRunBackupConfigFingerprint(t)
	} else if !errors.Is(err, policy.ErrDatabaseCopyEvidence) && !errors.Is(err, policy.ErrDatabaseCopyConflict) {
		return nil, err
	}
	if admin {
		copy.Location = path
	}
	f, err := policy.OpenDatabaseTarget(path, false)
	if errors.Is(err, os.ErrNotExist) {
		copy.Status = "missing"
		return copy, nil
	}
	if err != nil {
		return copy, nil
	}
	info, err := f.Stat()
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return copy, nil
	}
	if !info.Mode().IsRegular() {
		copy.Status = "changed"
		return copy, nil
	}
	copy.Size = info.Size()
	copy.Status = "present"
	if copy.RunID != 0 && e.Size != copy.Size {
		copy.Status = "changed"
	}
	return copy, nil
}

// A policy is the unit of scope change. Never apply one node's evidence to
// another. Recompute the complete set inside the ownership lock on submit.
func loadRepairPlan(db *gorm.DB, id uint, admin, lock bool) (repairPlan, error) {
	plan := repairPlan{view: repairView{TaskID: id, Revision: "0", State: "not_applicable", SourceType: "unknown", TargetType: "unknown"}}
	v := &plan.view
	var selected model.Task
	if err := db.Where("archived_at IS NULL").First(&selected, id).Error; err != nil {
		return plan, err
	}
	if selected.Source != "policy" || selected.PolicyID == nil || selected.ExecutorType != "rsync" {
		return plan, nil
	}
	query := db
	if lock {
		query = db.Clauses(clause.Locking{Strength: "UPDATE"}).Session(&gorm.Session{})
	}
	var p model.Policy
	if err := query.First(&p, *selected.PolicyID).Error; err != nil {
		return plan, err
	}
	v.AppProfile = p.AppProfile
	legacy := p.BackupScope == "" && profile.LegacyExportSource(p.AppProfile, p.SourcePath)
	var saved model.DatabaseBackupRepair
	if err := query.Where("task_id = ?", id).Limit(1).Find(&saved).Error; err != nil {
		return plan, err
	}
	if saved.TaskID != 0 && saved.State == "ready" {
		v.BackupScope = p.BackupScope
		v.State = "ready"
		v.TargetType = "directory"
		v.SourceType = "none"
		if selected.RsyncSource != "" {
			v.SourceType = "directory"
		}
		if selected.NodeID != saved.NodeID || p.ID != saved.PolicyID || selected.RsyncTarget != saved.NewTarget || checkDatabaseDestination(saved) != nil {
			plan.block("config_changed")
		}
		if admin {
			v.NewLocation = saved.NewTarget
		}
		if saved.OldTarget != "" && selected.NodeID == saved.NodeID && p.ID == saved.PolicyID {
			old, err := inspectOldCopy(db, selected, saved, admin)
			if err != nil {
				return plan, err
			}
			v.OldCopy = old
		}
		return plan, nil
	}
	if !legacy && p.BackupScope != "database_only" {
		return plan, nil
	}
	v.BackupScope = p.BackupScope
	v.SourceType = "none"
	v.TargetType = "directory"
	v.State = "available"
	v.Reason = "unlinked_target"
	if legacy {
		v.SourceType = "single_file"
		v.TargetType = "file"
		v.Reason = "legacy_export_source"
	}
	var tasks []model.Task
	if err := query.Preload("Node").Where("policy_id = ? AND source = 'policy' AND archived_at IS NULL", p.ID).Order("id").Find(&tasks).Error; err != nil {
		return plan, err
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%d:%d:%d", id, p.ID, p.UpdatedAt.UnixNano())
	found := false
	for _, t := range tasks {
		t.Policy = &p
		var r model.DatabaseBackupRepair
		if err := query.Where("task_id = ?", t.ID).Limit(1).Find(&r).Error; err != nil {
			return plan, err
		}
		if t.ID == id {
			found = true
			if legacy || r.OldTarget != "" {
				old, err := inspectOldCopy(db, t, r, admin)
				if err != nil {
					return plan, err
				}
				v.OldCopy = old
			}
			if admin {
				v.NewLocation = r.NewTarget
			}
		}
		if r.State == "ready" && !legacy {
			continue
		}
		config, err := task.ParseRsyncPublicationConfigV1(t.ExecutorConfig)
		if err != nil || config.PublicationMode != backupasset.PublicationLegacyMutable || t.ExecutorType != "rsync" || t.Node.Host == "" || t.RsyncSource != p.SourcePath || !policy.IsCoreLocalTarget(t.ExecutorType, t.RsyncTarget) {
			plan.block("manual_review")
			continue
		}
		var n int64
		if err := db.Model(&model.PolicyNode{}).Where("policy_id = ? AND node_id = ?", p.ID, t.NodeID).Count(&n).Error; err != nil {
			return plan, err
		}
		if n != 1 {
			plan.block("manual_review")
			continue
		}
		if err := db.Model(&model.TaskRun{}).Where("task_id = ? AND status IN ?", t.ID, model.TaskRunActiveStatuses()).Count(&n).Error; err != nil {
			return plan, err
		}
		if n != 0 || model.IsActiveTaskRunStatus(t.Status) && t.Status != "pending" {
			plan.block("busy")
			continue
		}
		if r.TaskID == 0 {
			if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", t.ID).Count(&n).Error; err != nil {
				return plan, err
			}
			if n != 0 {
				plan.block("manual_review")
				continue
			}
			r = model.DatabaseBackupRepair{TaskID: t.ID, PolicyID: p.ID, NodeID: t.NodeID, WasEnabled: t.Enabled, NewTarget: t.RsyncTarget, State: "reserved"}
			if legacy {
				run, entry, err := policy.DatabaseCopyEvidence(db, t, model.DatabaseBackupRepair{})
				if err != nil {
					switch {
					case errors.Is(err, policy.ErrDatabaseCopyEvidence):
						plan.block("evidence_missing")
					case errors.Is(err, policy.ErrDatabaseCopyConflict):
						plan.block("evidence_conflict")
					default:
						return plan, err
					}
					continue
				}
				if run.BackupConfigFingerprint != model.TaskRunBackupConfigFingerprint(t) {
					v.ConfigurationChanged = true
				}
				info, err := os.Lstat(t.RsyncTarget)
				if err != nil || !info.Mode().IsRegular() || info.Size() != entry.Size {
					plan.block("copy_unavailable")
					continue
				}
				_, _ = fmt.Fprintf(hash, "/original:%d:%s:%s:%d:%d", run.ID, run.BackupConfigFingerprint, entry.SHA256, entry.Size, info.ModTime().UnixNano())
				r.OldTarget = t.RsyncTarget
				r.OriginalProfile = p.AppProfile
				r.RunID = run.ID
				r.NewTarget = fmt.Sprintf("%s.database-%d", t.RsyncTarget, t.ID)
			}
			canonical, err := policy.CanonicalTargetPath(r.NewTarget)
			if err != nil || canonical != r.NewTarget || len(canonical) > 512 {
				plan.block("invalid_target")
				continue
			}
			// A crash between mkdir and commit can leave an unowned directory.
			// Offer a new sibling in the next preview. Never adopt or remove it.
			candidate, err := availableDatabaseDirectory(r.NewTarget)
			if err != nil {
				plan.block("target_conflict")
				continue
			}
			r.NewTarget = candidate
		} else {
			if r.State != "connecting" || r.NodeID != t.NodeID || r.PolicyID != p.ID || r.NewTarget != t.RsyncTarget || legacy {
				plan.block("config_changed")
				continue
			}
			if v.State != "blocked" {
				v.State = "preparing"
				v.Reason = "binding_required"
			}
		}
		if t.ID == id && admin {
			v.NewLocation = r.NewTarget
		}
		if admin {
			v.Affected = append(v.Affected, t.ID)
			if v.CurrentHosts == nil {
				v.CurrentHosts = make(map[uint]string)
			}
			v.CurrentHosts[t.ID] = t.Node.Host
		}
		if r.WasEnabled && t.CronSpec != "" && p.Enabled {
			v.CanResume = true
			if admin {
				v.ResumableTaskIDs = append(v.ResumableTaskIDs, t.ID)
			}
		}
		_, _ = fmt.Fprintf(hash, "/%d:%d:%s:%d:%s:%s", t.ID, t.UpdatedAt.UnixNano(), model.TaskRunBackupConfigFingerprint(t), r.RunID, r.NewTarget, r.State)
		plan.changes = append(plan.changes, databaseChange{task: t, record: r})
	}
	eligible, err := policy.DatabaseExportEligible(db, p)
	if err != nil {
		return plan, err
	}
	if !found || !eligible {
		plan.block("manual_review")
	}
	v.Revision = fmt.Sprintf("%x", hash.Sum(nil))
	v.CanRepair = admin && v.State != "blocked" && len(plan.changes) > 0
	return plan, nil
}

var errRepairConflict = errors.New("database backup configuration changed")

type databaseRepairRequest struct {
	Revision string `json:"revision"`
	Resume   *bool  `json:"resume_schedule"`
}

// Apply godoc
// @Summary 确认修复数据库备份并保留原文件
// @Tags tasks
// @Security Bearer
// @Param id path int true "任务 ID"
// @Param body body databaseRepairRequest true "修复预览标识及调度选择"
// @Success 200 {object} handlers.Response{data=repairView}
// @Failure 409 {object} handlers.Response
// @Failure 503 {object} handlers.Response
// @Router /tasks/{id}/database-repair [post]
func (h *DatabaseRepairHandler) Apply(c *gin.Context) {
	id, ok := parseID(c, "id")
	if !ok {
		return
	}
	var payload databaseRepairRequest
	if decodeStrictBackupRepositoryJSON(c, &payload) != nil || payload.Revision == "" || payload.Resume == nil {
		respondBadRequest(c, "请先预览备份修复方案")
		return
	}
	connect := h.live()
	ctx := c.Request.Context()
	db := h.DB.WithContext(ctx)
	before, err := loadRepairPlan(db, id, true, false)
	if err != nil || !before.view.CanRepair || payload.Revision != before.view.Revision || *payload.Resume && !before.view.CanResume {
		respondConflict(c, "任务状态已变化，请刷新修复方案")
		return
	}
	if !connect && !canPrepareWithoutBinding(db, before.changes) {
		respondServiceUnavailable(c, "当前写入保护要求先接入备份资产服务")
		return
	}
	// No hashing, network requests or provider probes inside a database lock.
	for _, change := range before.changes {
		if change.record.OldTarget == "" {
			continue
		}
		f, run, _, err := policy.OpenVerifiedDatabaseCopy(ctx, db, change.task.ID)
		if err == nil {
			err = f.Close()
		}
		if err != nil || run.ID != change.record.RunID {
			respondConflict(c, "无法核实原备份文件，已停止切换")
			return
		}
	}
	var changes []databaseChange
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		plan, err := loadRepairPlan(tx, id, true, true)
		if err != nil {
			return err
		}
		if !plan.view.CanRepair || plan.view.Revision != payload.Revision {
			return errRepairConflict
		}
		changes = plan.changes
		return prepareDatabaseTargets(tx, changes)
	})
	if err != nil {
		respondConflict(c, "未能安全准备备份目录，请重新检查配置和存储")
		return
	}
	for _, change := range changes {
		if h.Runner != nil {
			h.Runner.RemoveSchedule(change.task.ID)
		}
		if err := checkDatabaseDestination(change.record); err != nil {
			respondConflict(c, "备份目录身份已变化，任务保持暂停")
			return
		}
		if !connect {
			continue
		}
		if err := repository.CheckDatabaseRepairBinding(ctx, db, change.task); err == nil {
			continue
		}
		var links int64
		if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", change.task.ID).Count(&links).Error; err != nil || links != 0 {
			respondConflict(c, "仓库关联发生变化，任务保持暂停")
			return
		}
		_, err = h.Repositories.Connect(ctx, repository.ConnectRequest{TaskID: change.task.ID}, backupRepositoryRequestContext(c))
		if err != nil {
			respondServiceUnavailable(c, "新目录已准备，仓库尚未接入。任务保持暂停，可继续处理")
			return
		}
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := policy.LockTargetOwnershipSpace(tx); err != nil {
			return err
		}
		for _, change := range changes {
			var t model.Task
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("Policy").First(&t, change.task.ID).Error; err != nil {
				return err
			}
			r := change.record
			if t.ArchivedAt != nil || t.Enabled || t.Source != "policy" || t.NodeID != r.NodeID || t.Policy == nil || t.Policy.ID != r.PolicyID || t.Policy.BackupScope != "database_only" || t.RsyncSource != "" || t.RsyncTarget != r.NewTarget || t.CronSpec != change.task.CronSpec || checkDatabaseDestination(r) != nil {
				return errRepairConflict
			}
			if connect {
				if err := repository.CheckDatabaseRepairBinding(ctx, tx, t); err != nil {
					return err
				}
			} else if allowed, err := repository.CanPrepareUnlinkedDatabaseTarget(ctx, tx, t); err != nil || !allowed {
				return errRepairConflict
			}
			result := tx.Model(&model.DatabaseBackupRepair{}).Where("task_id = ? AND state = ? AND directory_identity = ?", t.ID, "connecting", r.DirectoryIdentity).Update("state", "ready")
			if result.Error != nil || result.RowsAffected != 1 {
				return errRepairConflict
			}
			if *payload.Resume && r.WasEnabled && t.Policy.Enabled && t.CronSpec != "" {
				next := cronutil.Next(t.CronSpec)
				if next == nil {
					return errRepairConflict
				}
				if err := tx.Model(&t).Updates(map[string]any{"enabled": true, "next_run_at": next}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		respondConflict(c, "关联尚未通过检查，请刷新修复方案")
		return
	}
	if h.Runner != nil {
		for _, change := range changes {
			if err := h.Runner.SyncSchedule(change.task); err != nil {
				respondServiceUnavailable(c, "配置已保存，调度同步尚未完成")
				return
			}
		}
	}
	h.read(c, false)
}

func checkDatabaseDestination(r model.DatabaseBackupRepair) error {
	identity, err := policy.DirectoryIdentity(r.NewTarget)
	if err != nil || identity != r.DirectoryIdentity {
		return errRepairConflict
	}
	return nil
}

func availableDatabaseDirectory(base string) (string, error) {
	for i := 0; i < 64; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s.new-%d", base, i)
		}
		if len(candidate) > 512 {
			return "", errRepairConflict
		}
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errRepairConflict
}

func prepareDatabaseTargets(tx *gorm.DB, changes []databaseChange) error {
	limits, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return err
	}
	owners, err := migrationTargetOwners(tx)
	if err != nil {
		return err
	}
	for i := range changes {
		r := &changes[i].record
		if err := limits.ValidateTarget(r.NewTarget, "database_backup"); err != nil {
			return err
		}
		if r.State == "connecting" {
			if err := checkDatabaseDestination(*r); err != nil {
				return err
			}
			continue
		}
		owner := policy.TargetOwner{TaskID: r.TaskID, NodeID: r.NodeID, PolicyID: r.PolicyID, Target: r.NewTarget}
		if _, err := policy.ValidateTargetOwnership(r.NewTarget, owner, owners); err != nil {
			return err
		}
		owners = append(owners, owner)
	}
	// Only create empty directories. On rollback a leftover directory is not
	// adopted or deleted. The original task and file remain untouched.
	for i := range changes {
		change := &changes[i]
		r := &change.record
		if err := task.CancelQueuedForDatabaseRepair(tx, r.TaskID); err != nil {
			return err
		}
		if r.State == "connecting" {
			continue
		}
		if err := policy.CreateDatabaseDirectory(r.NewTarget); err != nil {
			return err
		}
		r.DirectoryIdentity, err = policy.DirectoryIdentity(r.NewTarget)
		if err != nil {
			return err
		}
		r.State = "connecting"
		if err := tx.Create(r).Error; err != nil {
			return err
		}
		updates := map[string]any{"enabled": false, "next_run_at": nil, "rsync_source": "", "rsync_target": r.NewTarget}
		if err := tx.Model(&change.task).Omit(clause.Associations).Updates(updates).Error; err != nil {
			return err
		}
	}
	p := changes[0].task.Policy
	if p.BackupScope == "" {
		return tx.Model(p).Updates(map[string]any{"backup_scope": "database_only", "source_path": "", "pre_hook": "", "post_hook": ""}).Error
	}
	return nil
}
