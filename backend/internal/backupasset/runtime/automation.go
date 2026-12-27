package runtime

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"xirang/backend/internal/alerting"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupasset/ga"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/backupasset/retention"
	"xirang/backend/internal/logger"

	"gorm.io/gorm"
)

// Only the bounded, synchronous reconciliation pass may use prospective
// enablement. It cannot admit a backup, a read, or a new retention claim.
type resumePublicationKey struct{}

type resumePublication struct {
	owner  *Runtime
	config backupasset.PublicationConfig
}

func publicationResume(ctx context.Context) *resumePublication {
	if ctx == nil || ctx.Err() != nil {
		return nil
	}
	pass, _ := ctx.Value(resumePublicationKey{}).(*resumePublication)
	if pass == nil || !pass.owner.automation.pendingStartup.Load() || pass.owner.automation.stopping.Load() || pass.owner.featureTransitionFenced.Load() {
		return nil
	}
	return pass
}

func (r *Runtime) resumePublications(ctx context.Context, config backupasset.PublicationConfig) error {
	if config.ReconcileBatchSize == 0 {
		// Direct transition callers have no settings overlay.
		current, err := r.foundation.PublicationConfig()
		if err != nil {
			return err
		}
		config = current
	}
	pass, cancel := context.WithCancel(context.WithValue(ctx, resumePublicationKey{}, &resumePublication{r, config}))
	defer cancel()
	return r.reconcileStartupPublications(pass, r.readiness, publication.AdmissionManaged)
}

// assetAutomation is owned by Runtime.Run. Configuration remains the operator's
// intent. Neither a previous successful run nor a stored inventory opens a gate.
type assetAutomation struct {
	db                 *gorm.DB
	dispatcher         *alerting.Dispatcher
	pendingStartup     atomic.Bool
	pendingPublication atomic.Bool
	unavailable        atomic.Bool
	changing           atomic.Int32
	stopping           atomic.Bool
	mu                 sync.Mutex
	cancel             context.CancelFunc
	done               chan struct{}
	loopCancel         context.CancelFunc
	loopDone           chan struct{}
}

func (a *assetAutomation) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopping.Store(true)
	if a.cancel != nil {
		a.cancel()
	}
	if a.loopCancel != nil {
		a.loopCancel()
	}
}

func (a *assetAutomation) join(ctx context.Context) error {
	a.mu.Lock()
	pass, loop := a.done, a.loopDone
	a.mu.Unlock()
	for _, done := range []chan struct{}{pass, loop} {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (a *assetAutomation) checking() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.done != nil
}

func (r *Runtime) acquireClaimLease(ctx context.Context) (func(), error) {
	token, err := r.admission.Acquire(ctx, publication.OperationLegacyRetention)
	if err != nil {
		return nil, err
	}
	if token.Mode() != publication.AdmissionManaged || !r.businessReady() {
		_ = token.Close()
		return nil, backupasset.ErrConflict
	}
	return func() { _ = token.Close() }, nil
}

func (r *Runtime) businessReady() bool {
	if r.featureTransitionFenced.Load() || r.startupInventoryUnobserved.Load() {
		return false
	}
	if r.automation == nil {
		return true
	}
	if r.automation.stopping.Load() || r.automation.pendingStartup.Load() || r.automation.unavailable.Load() {
		return false
	}
	mode, err := r.admission.CurrentMode()
	return err == nil && mode == publication.AdmissionManaged
}

func (r *Runtime) markAutomationUsed(ctx context.Context) error {
	// A disabled installation also relies on the new protection against
	// unscoped legacy cleanup. Never allow a rollback to erase that fact.
	res := r.automation.db.WithContext(ctx).Exec("UPDATE backup_asset_automation SET used = 1 WHERE slot = 1")
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("%w: missing backup automation state", backupasset.ErrInvalidState)
	}
	return nil
}

func (r *Runtime) prepareStartup(ctx context.Context) error {
	if r.automation == nil {
		return r.authorizeRequestedStartupEnablement(ctx)
	}
	requested, _, err := r.settings.BackupAssetIntent(ctx)
	if err != nil {
		return errors.Join(ga.ErrEnablementBlocked, err)
	}
	if !requested {
		return nil
	}
	if err := r.authorizeRequestedStartupEnablement(ctx); err != nil {
		return err
	}
	return r.checkActivation(ctx)
}

func (r *Runtime) checkActivation(ctx context.Context) error {
	if r.automation == nil {
		return nil
	}
	return r.automation.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		ids, err := repository.ActivationRisk(ctx, tx)
		if err != nil {
			return err
		}
		if len(ids) != 0 {
			return ga.ErrEnablementBlocked
		}
		return nil
	})
}

// No calls into the settings mutation gate from a transaction holding task
// or repository locks. The caller rechecks the approved scope under those locks.
func (r *Runtime) allowAutoConnect(ctx context.Context, tx *gorm.DB) error {
	if r.automation.changing.Load() != 0 || r.featureTransitionFenced.Load() || r.startupInventoryUnobserved.Load() || r.automation.stopping.Load() || r.automation.unavailable.Load() {
		return ga.ErrEnablementBlocked
	}
	values, err := r.settings.BackupAssetSettingsSnapshotTx(ctx, tx)
	if err != nil {
		return err
	}
	enabled, err := strconv.ParseBool(values["backup_assets.enabled"])
	if err != nil || !enabled {
		return ga.ErrEnablementBlocked
	}
	// An inventory failure can invalidate the last successful observation even
	// before the in-memory state has caught up. Check the committed run here.
	var current bool
	err = tx.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM backup_asset_installations i
		JOIN backup_asset_inventory_runs b ON b.digest = i.inventory_digest
		WHERE i.slot = 1 AND b.status = ? AND b.error_category = '' AND b.id =
		(SELECT id FROM backup_asset_inventory_runs ORDER BY created_at DESC, id DESC LIMIT 1))`, ga.InventoryRunComplete).Scan(&current).Error
	if err != nil {
		return err
	}
	if !current {
		return ga.ErrEnablementBlocked
	}
	return nil
}

func (r *Runtime) allowRetentionClaim(ctx context.Context, tx *gorm.DB, repositoryID string) error {
	if !r.businessReady() || repositoryID == "" {
		return backupasset.ErrConflict
	}
	if err := r.allowAutoConnect(ctx, tx); err != nil {
		return err
	}
	// Do not make a point inaccessible while its repository is disconnected
	// or its access authority is disputed. The provider rechecks exact lineage
	// and native identity again immediately before deletion.
	var available bool
	err := tx.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM backup_repositories r
		JOIN repository_access_bindings b ON b.repository_id = r.id AND b.status = 'active' AND b.revoked_at IS NULL
		WHERE r.id = ? AND r.status = ? AND COALESCE(r.repository_identity, '') <> ''
		AND NOT EXISTS (SELECT 1 FROM task_repository_links l JOIN tasks t ON l.task_id = t.id
		WHERE l.repository_id = r.id AND l.unlinked_at IS NULL AND t.archived_at IS NULL
		AND (l.node_id_snapshot <> t.node_id OR (t.executor_type <> 'composed' AND t.executor_type <> r.provider_kind))))`, repositoryID, backupasset.RepositoryOnline).Scan(&available).Error
	if err != nil {
		return err
	}
	if !available || !r.businessReady() {
		return backupasset.ErrConflict
	}
	return nil
}

func (r *Runtime) runAutomation(ctx context.Context) {
	a := r.automation
	a.mu.Lock()
	if a.stopping.Load() || a.loopDone != nil {
		a.mu.Unlock()
		return
	}
	ctx, a.loopCancel = context.WithCancel(ctx)
	a.loopDone = make(chan struct{})
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.loopCancel()
		close(a.loopDone)
		a.loopCancel, a.loopDone = nil, nil
		a.mu.Unlock()
	}()
	for ctx.Err() == nil && !r.automation.stopping.Load() {
		report, err := r.reconcileAssets(ctx, false)
		if ctx.Err() != nil || r.automation.stopping.Load() {
			return
		}
		delay := 15 * time.Minute
		if err != nil || report.Retrying {
			delay = time.Minute
		}
		if err != nil && !errors.Is(err, backupasset.ErrConflict) {
			logger.Module("backup_asset_ga").Warn().Msg("备份资产检查暂未完成，将自动重试")
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.settings.BackupAssetChanges():
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Reconciliation never holds the inventory gate while draining writers or
// probing storage. A concurrent request coalesces onto the next worker pass.
func (r *Runtime) reconcileAssets(ctx context.Context, manual bool) (ga.AdminReport, error) {
	a := r.automation
	a.mu.Lock()
	if a.stopping.Load() || r.featureTransitionFenced.Load() {
		a.mu.Unlock()
		return ga.AdminReport{}, backupasset.ErrInvalidState
	}
	if a.done != nil {
		a.mu.Unlock()
		report, err := r.Readiness(ctx)
		if report.Requested && report.State == "blocked" {
			report.State = "checking"
		}
		return report, err
	}
	ctx, a.cancel = context.WithCancel(ctx)
	a.done = make(chan struct{})
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.cancel()
		close(a.done)
		a.cancel, a.done = nil, nil
		a.mu.Unlock()
	}()
	// Background provider preparation has a separate finite budget. Manual
	// reconciliation keeps the caller's deadline for every stage.
	ordinaryCtx := ctx
	if !manual {
		var cancel context.CancelFunc
		ordinaryCtx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}
	requested, _, err := r.settings.BackupAssetIntent(ordinaryCtx)
	if err != nil {
		r.startupInventoryUnobserved.Store(true)
		return ga.AdminReport{}, err
	}
	var passErr error
	if requested || manual {
		report, refreshErr := r.refreshInventory(ordinaryCtx)
		passErr = refreshErr
		if requested && refreshErr == nil && ga.EvaluateEnablement(report.Snapshot) == nil {
			// The repository extends only protected-group preparation; ordinary
			// pages and manual calls keep the caller's original deadline.
			var connectErr error
			if manual {
				connectErr = r.repository.AutoConnect(ordinaryCtx)
			} else {
				connectErr = r.repository.AutoConnectBackground(ctx, ordinaryCtx)
			}
			if connectErr != nil {
				logger.Module("backup_asset_ga").Warn().Str("reason", repository.AutoConnectReason(connectErr)).Msg("部分任务暂不能自动关联备份仓库")
			}
			if !manual {
				var cancel context.CancelFunc
				ordinaryCtx, cancel = context.WithTimeout(ctx, time.Minute)
				defer cancel()
			}
			if !r.businessReady() {
				passErr = r.resumeAssets(ordinaryCtx)
			}
		}
	}
	report, err := r.Readiness(ordinaryCtx)
	if err != nil {
		return ga.AdminReport{}, err
	}
	if a.dispatcher != nil && ordinaryCtx.Err() == nil {
		if err := a.dispatcher.ReconcileAssetAlerts(ordinaryCtx, report.State, report.Issues); err != nil {
			logger.Module("backup_asset_ga").Warn().Msg("备份资产告警状态同步失败")
		}
	}
	if passErr != nil && !errors.Is(passErr, ga.ErrEnablementBlocked) && !errors.Is(passErr, errStartupPublicationPending) {
		return report, passErr
	}
	return report, nil
}

func (r *Runtime) resumeAssets(ctx context.Context) error {
	return r.settings.WithBackupAssetMutation(ctx, func(values map[string]string) error {
		enabled, err := strconv.ParseBool(values["backup_assets.enabled"])
		if err != nil || !enabled || r.businessReady() {
			return err
		}
		if err := r.checkActivation(ctx); err != nil {
			return err
		}
		return r.transitionBackupAssetSettingsContextWithRestore(ctx, values,
			map[string]string{"backup_assets.enabled": values["backup_assets.enabled"]}, values,
			backupasset.ExportConfig{}, func(ctx context.Context) error { return r.checkActivation(ctx) },
			func(context.Context) error { return nil }, nil)
	})
}

func (r *Runtime) describeAssets(ctx context.Context, report ga.AdminReport) (ga.AdminReport, error) {
	report.LastCheckedAt = report.Inventory.CheckedAt
	report.State, report.Source = "disabled", "default"
	if r.settings != nil {
		requested, source, err := r.settings.BackupAssetIntent(ctx)
		if err != nil {
			return ga.AdminReport{}, err
		}
		report.Requested, report.Source = requested, source
	} else if r.foundation != nil {
		requested, err := r.foundation.FeatureEnabled()
		if err != nil {
			return ga.AdminReport{}, err
		}
		report.Requested = requested
	}
	issue := func(code, action string, ids []uint) {
		report.Issues = append(report.Issues, ga.Issue{Code: code, Action: action, TaskIDs: ids})
	}
	report.Actions = []string{"enable", "retry"}
	live := report.Requested && r.businessReady() && ga.EvaluateEnablement(report.Snapshot) == nil
	if report.Requested {
		report.Actions = []string{"disable", "retry"}
		report.State = "blocked"
		report.Retrying = !live && !r.featureTransitionFenced.Load()
		switch {
		case !report.Snapshot.InventoryComplete:
			issue("inventory_failed", "retry", nil)
		case !report.Snapshot.KeyDomainsReady:
			issue("keys_unavailable", "settings", nil)
		case !report.Snapshot.ExportRootValid:
			issue("configuration_invalid", "settings", nil)
		case live:
			report.State = "running"
			caps := &report.Capabilities
			caps.Browse, caps.Publication, caps.Retention = true, true, true
			caps.Search = r.searchReady != nil && r.searchReady.Load()
			caps.Content = r.contentReady != nil && r.contentReady.Load()
			caps.Export = r.exportManager != nil && r.exportManager.Ready()
			if !caps.Content || !caps.Search {
				report.State = "partial"
			}
			if manager, ok := r.recoveryManager.(*managedRecoveryRuntime); ok {
				_, release, ready := manager.publication.acquireAdmission()
				caps.Recovery = ready
				release()
			}
		}
	}
	if r.automation == nil {
		return report, nil
	}
	db := r.automation.db
	if report.Requested && report.Snapshot.ExportRootValid {
		values, err := r.settings.BackupAssetSettingsSnapshotTx(ctx, db)
		if err != nil {
			return ga.AdminReport{}, err
		}
		for _, name := range []string{"recovery", "export"} {
			enabled, err := strconv.ParseBool(values["backup_assets."+name+".enabled"])
			if err != nil {
				return ga.AdminReport{}, err
			}
			if !enabled {
				report.OptionalDisabled = append(report.OptionalDisabled, name)
			} else if live && (name == "recovery" && !report.Capabilities.Recovery || name == "export" && !report.Capabilities.Export) {
				report.State = "partial"
			}
		}
	}
	if report.Requested && !live && len(report.Issues) == 0 && r.automation.pendingPublication.Load() {
		report.State = "checking"
	} else if report.Requested && !live && len(report.Issues) == 0 {
		ids, err := repository.ActivationRisk(ctx, db)
		if err != nil {
			return ga.AdminReport{}, err
		}
		if len(ids) > 0 {
			issue("legacy_backup_at_risk", "tasks", ids)
		} else {
			issue("activation_failed", "retry", nil)
		}
	}
	blocked, err := repository.BlockedBackupTasks(ctx, db, live)
	if err != nil {
		return ga.AdminReport{}, err
	}
	if len(blocked) > 0 {
		issue("backup_blocked", "tasks", blocked)
	}
	paused, err := retention.PausedLegacyTasks(ctx, db)
	if err != nil {
		return ga.AdminReport{}, err
	}
	if len(paused) > 0 {
		issue("retention_paused", "repositories", paused)
	}
	if report.Snapshot.InventoryComplete && report.Requested {
		for _, conflict := range report.Inventory.Conflicts {
			switch conflict.Kind {
			case ga.ConflictCapabilityGap:
				issue("unlinked", "tasks", conflict.TaskIDs)
			case ga.ConflictTaskRepositoryMismatch:
				issue("repository_mismatch", "repositories", conflict.TaskIDs)
			case ga.ConflictCommandUnsupported:
				issue("unsupported", "none", conflict.TaskIDs)
			case ga.ConflictSharedResticIdentity:
				issue("shared_repository", "none", conflict.TaskIDs)
			}
		}
	}
	if live {
		for _, item := range report.Issues {
			if item.Action != "none" {
				report.State = "partial"
				break
			}
		}
	}
	return report, nil
}
