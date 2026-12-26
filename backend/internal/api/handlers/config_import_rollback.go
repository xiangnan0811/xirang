package handlers

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupasset/repository"
	"xirang/backend/internal/model"
	policyPkg "xirang/backend/internal/policy"
	"xirang/backend/internal/settings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type configImportRollbackJournal struct {
	mu          sync.Mutex
	db          *gorm.DB
	settingsSvc *settings.Service
	snapshot    *configImportRollbackSnapshot
	restored    bool
}

type configImportRollbackSnapshot struct {
	sshKeys                  configImportTableSnapshot
	nodes                    configImportTableSnapshot
	policies                 configImportTableSnapshot
	tasks                    configImportTableSnapshot
	settings                 configImportTableSnapshot
	autoLinks                configImportTableSnapshot
	graph                    configImportGraphRollback
	priorTemplateLinks       map[uint]map[uint]bool
	priorMissingDrillTargets map[uint]bool
	sealedResticLinks        map[string]configImportResticLinkIdentity
}

type configImportTableSnapshot struct {
	table      string
	primaryKey string
	where      string
	args       []any
	prior      map[string]map[string]any
	current    map[string]map[string]any
	created    []any
}

func newConfigImportRollbackJournal(db *gorm.DB, settingsSvc *settings.Service) *configImportRollbackJournal {
	return &configImportRollbackJournal{db: db, settingsSvc: settingsSvc}
}

func captureConfigImportRollbackSnapshot(
	ctx context.Context,
	tx *gorm.DB,
	data configImportData,
	settingsPlan []configImportSetting,
) (*configImportRollbackSnapshot, error) {
	if tx == nil {
		return nil, fmt.Errorf("config import rollback snapshot transaction is unavailable")
	}
	taskNames := importRecordNames(data.Tasks)
	policyNames := importRecordNames(data.Policies)
	tasks := newConfigImportTableSnapshot("tasks", "id", "name IN ?", taskNames)
	if len(policyNames) > 0 {
		if len(taskNames) > 0 {
			tasks = newConfigImportTableSnapshot("tasks", "id", "name IN ? OR policy_id IN (SELECT id FROM policies WHERE name IN ?)", taskNames, policyNames)
		} else {
			tasks = newConfigImportTableSnapshot("tasks", "id", "policy_id IN (SELECT id FROM policies WHERE name IN ?)", policyNames)
		}
	}
	snapshot := &configImportRollbackSnapshot{
		sshKeys:  newConfigImportTableSnapshot("ssh_keys", "id", "name IN ?", importRecordNames(data.SSHKeys)),
		nodes:    newConfigImportTableSnapshot("nodes", "id", "name IN ?", importRecordNames(data.Nodes)),
		policies: newConfigImportTableSnapshot("policies", "id", "name IN ?", policyNames),
		tasks:    tasks,
	}
	settingKeys := make([]string, 0, len(settingsPlan))
	for _, setting := range settingsPlan {
		settingKeys = append(settingKeys, setting.key)
	}
	snapshot.settings = newConfigImportTableSnapshot("system_settings", "key", "key IN ?", settingKeys)
	for _, table := range []*configImportTableSnapshot{
		&snapshot.sshKeys, &snapshot.nodes, &snapshot.policies, &snapshot.tasks, &snapshot.settings,
	} {
		if err := table.capture(ctx, tx); err != nil {
			return nil, err
		}
	}
	// Record legacy links for imported policies and for policies referenced by
	// task before-images. A task-only import can detach a task, allowing its
	// former ordinary policy to become a template before compensation.
	snapshot.priorTemplateLinks = make(map[uint]map[uint]bool)
	policyIDs := make(map[uint]struct{})
	for _, source := range []struct {
		rows map[string]map[string]any
		key  string
	}{
		{snapshot.policies.prior, "id"},
		{snapshot.tasks.prior, "policy_id"},
	} {
		for _, row := range source.rows {
			value := row[source.key]
			if value == nil {
				continue
			}
			id, ok := configImportRollbackUint(value)
			if !ok {
				return nil, fmt.Errorf("config import rollback policy identity is unavailable")
			}
			policyIDs[id] = struct{}{}
		}
	}
	var templatePolicies []model.Policy
	if len(policyIDs) > 0 {
		ids := make([]uint, 0, len(policyIDs))
		for id := range policyIDs {
			ids = append(ids, id)
		}
		if err := tx.WithContext(ctx).Select("id").Where("id IN ? AND is_template = ?", ids, true).Find(&templatePolicies).Error; err != nil {
			return nil, err
		}
	}
	if len(templatePolicies) > 0 {
		ids := make([]uint, 0, len(templatePolicies))
		for _, p := range templatePolicies {
			ids = append(ids, p.ID)
			snapshot.priorTemplateLinks[p.ID] = make(map[uint]bool)
		}
		var links []model.Task
		if err := tx.WithContext(ctx).Select("id", "policy_id").Where("policy_id IN ?", ids).Find(&links).Error; err != nil {
			return nil, err
		}
		for _, link := range links {
			if link.PolicyID != nil {
				snapshot.priorTemplateLinks[*link.PolicyID][link.ID] = true
			}
		}
	}
	if err := snapshot.capturePriorMissingDrillTargets(ctx, tx); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func (snapshot *configImportRollbackSnapshot) seal(ctx context.Context, tx *gorm.DB, accumulator *configImportAccumulator) error {
	if snapshot == nil || tx == nil {
		return fmt.Errorf("config import rollback snapshot is unavailable")
	}
	for _, entry := range []struct {
		table  *configImportTableSnapshot
		entity string
	}{
		{&snapshot.sshKeys, configImportEntitySSHKeys},
		{&snapshot.nodes, configImportEntityNodes},
		{&snapshot.policies, configImportEntityPolicies},
		{&snapshot.tasks, configImportEntityTasks},
		{&snapshot.settings, configImportEntitySystemSettings},
	} {
		if err := entry.table.sealIDs(ctx, tx, accumulator.rollbackIDs(entry.entity)); err != nil {
			return err
		}
	}
	if err := snapshot.captureSealedResticLinks(ctx, tx); err != nil {
		return err
	}
	return snapshot.graph.seal(ctx, tx)
}

func (snapshot *configImportRollbackSnapshot) invalidateSettingsCache(settingsSvc *settings.Service) {
	if snapshot == nil || settingsSvc == nil || len(snapshot.settings.current) == 0 {
		return
	}
	settingKeys := make([]string, 0, len(snapshot.settings.current))
	for key := range snapshot.settings.current {
		settingKeys = append(settingKeys, key)
	}
	settingsSvc.InvalidateCachedValues(settingKeys)
}

func (journal *configImportRollbackJournal) install(snapshot *configImportRollbackSnapshot) {
	journal.mu.Lock()
	journal.snapshot = snapshot
	journal.restored = false
	journal.mu.Unlock()
}

func configImportTransaction(ctx context.Context, db *gorm.DB, fn func(*gorm.DB) error) error {
	locked := func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	}
	if db.Name() == "postgres" {
		return db.WithContext(ctx).Transaction(locked, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	}
	return db.WithContext(ctx).Transaction(locked)
}

func (journal *configImportRollbackJournal) Restore(ctx context.Context) error {
	if journal == nil || journal.db == nil {
		return fmt.Errorf("config import rollback journal is unavailable")
	}
	journal.mu.Lock()
	defer journal.mu.Unlock()
	if journal.restored || journal.snapshot == nil {
		return nil
	}
	snapshot := journal.snapshot
	if err := configImportTransaction(ctx, journal.db, func(tx *gorm.DB) error {
		taskRows := len(snapshot.tasks.current) > 0
		if taskRows || len(snapshot.policies.current) > 0 || len(snapshot.nodes.created) > 0 {
			if err := policyPkg.LockTargetOwnershipSpace(tx); err != nil {
				return fmt.Errorf("config import rollback target ownership lock: %w", err)
			}
		}
		if err := snapshot.lockTaskRollbackPolicies(ctx, tx); err != nil {
			return err
		}
		if len(snapshot.autoLinks.args) > 0 && !configImportEmptyTarget(snapshot.autoLinks.args) {
			var ids []uint
			query := tx.WithContext(ctx).Model(&model.Task{}).Where("id IN ?", snapshot.autoLinks.args[0]).Order("id")
			if tx.Name() == "postgres" {
				query = query.Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"})
			}
			if err := query.Pluck("id", &ids).Error; err != nil {
				return err
			}
		}
		tables := []*configImportTableSnapshot{
			&snapshot.tasks, &snapshot.policies, &snapshot.nodes, &snapshot.sshKeys, &snapshot.settings,
		}
		// Acquire write-compatible table locks before the row locks used below.
		// Rotation and concurrent settings imports otherwise can lock the table
		// between verification and the first write back to it.
		if tx.Name() == "postgres" {
			for _, table := range []*configImportTableSnapshot{&snapshot.nodes, &snapshot.settings} {
				if len(table.current) > 0 {
					if err := tx.Exec("LOCK TABLE " + table.table + " IN ROW EXCLUSIVE MODE NOWAIT").Error; err != nil {
						return fmt.Errorf("config import rollback table lock: %w", err)
					}
				}
			}
		}
		for _, table := range tables {
			if err := table.verifyCurrent(ctx, tx); err != nil {
				return err
			}
		}
		if err := snapshot.autoLinks.verifyCurrent(ctx, tx); err != nil {
			return err
		}
		if err := snapshot.graph.verifyCurrent(ctx, tx); err != nil {
			return err
		}
		if taskRows {
			if err := snapshot.validateTaskRollbackOwnership(ctx, tx); err != nil {
				return err
			}
		}
		if err := snapshot.validateTemplateRollbackLinks(ctx, tx); err != nil {
			return err
		}
		if err := snapshot.validateClassicRollbackReferences(ctx, tx); err != nil {
			return err
		}
		if err := snapshot.graph.validateReferences(ctx, tx); err != nil {
			return err
		}
		if err := snapshot.graph.restore(ctx, tx); err != nil {
			return err
		}
		// Restore surviving rows before removing the import's new parents.
		for index := len(tables) - 1; index >= 0; index-- {
			if err := tables[index].restorePrior(ctx, tx); err != nil {
				return err
			}
		}
		for _, table := range tables {
			if err := table.deleteCreated(ctx, tx); err != nil {
				return err
			}
		}
		if err := snapshot.restoreAutoLinks(ctx, tx); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	journal.restored = true
	snapshot.invalidateSettingsCache(journal.settingsSvc)
	return nil
}

func (snapshot *configImportRollbackSnapshot) restoreAutoLinks(ctx context.Context, tx *gorm.DB) error {
	keys := make([]string, 0, len(snapshot.autoLinks.prior))
	for key := range snapshot.autoLinks.prior {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		row := snapshot.autoLinks.prior[key]
		current, retained := snapshot.autoLinks.current[key]
		if retained && configImportRowsEqual(current, row) {
			continue // Already revoked before this import.
		}
		taskID, validTask := configImportRollbackUint(row["task_id"])
		actorID, validActor := configImportRollbackUint(row["actor_id"])
		fingerprint := rawConfigImportString(row["fingerprint"])
		if !validTask || !validActor || taskID == 0 || actorID == 0 || fingerprint == "" {
			return fmt.Errorf("config import rollback grant identity is unavailable")
		}
		var actor model.User
		if err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "role").First(&actor, actorID).Error; err != nil {
			return fmt.Errorf("config import rollback grant issuer unavailable: %w", err)
		}
		if actor.Role != "admin" {
			return fmt.Errorf("config import rollback grant issuer is no longer an administrator")
		}
		if err := repository.ValidateAutoLinkScopeTx(ctx, tx, taskID, fingerprint); err != nil {
			return fmt.Errorf("config import rollback grant scope changed: %w", err)
		}
		if retained {
			result := tx.WithContext(ctx).Table("backup_asset_auto_links").Where("task_id = ? AND actor_id = 0", taskID).Update("actor_id", actorID)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return fmt.Errorf("config import rollback grant changed")
			}
			continue
		}
		if err := tx.WithContext(ctx).Table("backup_asset_auto_links").Create(row).Error; err != nil {
			return fmt.Errorf("config import rollback grant restoration failed: %w", err)
		}
	}
	return nil
}

func (snapshot *configImportRollbackSnapshot) validateTemplateRollbackLinks(ctx context.Context, tx *gorm.DB) error {
	// Only policies restored to their prior template state need their existing
	// links checked here. Other policies retain their current state and are
	// checked against the task before-images below.
	ids := make([]uint, 0, len(snapshot.priorTemplateLinks))
	for id := range snapshot.priorTemplateLinks {
		if _, restored := snapshot.policies.prior[rawConfigImportKey(id)]; restored {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return snapshot.validateRestoredTaskPolicyLinks(ctx, tx)
	}
	var links []model.Task
	if err := tx.WithContext(ctx).Select("id", "policy_id").Where("policy_id IN ?", ids).Find(&links).Error; err != nil {
		return fmt.Errorf("config import rollback template links query failed: %w", err)
	}
	for _, link := range links {
		if link.PolicyID == nil || snapshot.priorTemplateLinks[*link.PolicyID][link.ID] {
			continue
		}
		// Import-owned task rows will be restored or removed before policies.
		if _, imported := snapshot.tasks.current[rawConfigImportKey(link.ID)]; !imported {
			return fmt.Errorf("config import rollback template policy acquired a new task link")
		}
	}
	return snapshot.validateRestoredTaskPolicyLinks(ctx, tx)
}

func (snapshot *configImportRollbackSnapshot) validateRestoredTaskPolicyLinks(ctx context.Context, tx *gorm.DB) error {
	policyIDs := make(map[uint]struct{})
	for _, row := range snapshot.tasks.prior {
		if row["policy_id"] == nil {
			continue
		}
		id, ok := configImportRollbackUint(row["policy_id"])
		if !ok {
			return fmt.Errorf("config import rollback policy identity is unavailable")
		}
		policyIDs[id] = struct{}{}
	}
	if len(policyIDs) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(policyIDs))
	for id := range policyIDs {
		ids = append(ids, id)
	}
	var policies []model.Policy
	if err := tx.WithContext(ctx).Select("id", "is_template").Where("id IN ?", ids).Find(&policies).Error; err != nil {
		return fmt.Errorf("config import rollback policy state query failed: %w", err)
	}
	if len(policies) != len(ids) {
		return fmt.Errorf("config import rollback policy rows changed during restore")
	}
	projectedTemplate := make(map[uint]bool, len(policies))
	for _, p := range policies {
		projectedTemplate[p.ID] = p.IsTemplate
		if _, restored := snapshot.policies.prior[rawConfigImportKey(p.ID)]; restored {
			_, projectedTemplate[p.ID] = snapshot.priorTemplateLinks[p.ID]
		}
	}
	for _, row := range snapshot.tasks.prior {
		if row["policy_id"] == nil {
			continue
		}
		policyID, _ := configImportRollbackUint(row["policy_id"])
		taskID, ok := configImportRollbackUint(row["id"])
		if !ok {
			return fmt.Errorf("config import rollback task identity is unavailable")
		}
		if projectedTemplate[policyID] && !snapshot.priorTemplateLinks[policyID][taskID] {
			return fmt.Errorf("config import rollback task policy became a template")
		}
	}
	return nil
}

func (snapshot *configImportRollbackSnapshot) lockTaskRollbackPolicies(ctx context.Context, tx *gorm.DB) error {
	policyIDs := make(map[uint]struct{})
	addPolicyIDs := func(rows map[string]map[string]any, identityKey string) error {
		for _, row := range rows {
			rawID, exists := row[identityKey]
			if !exists || rawID == nil {
				continue
			}
			policyID, ok := configImportRollbackUint(rawID)
			if !ok {
				return fmt.Errorf("config import rollback policy identity is unavailable")
			}
			policyIDs[policyID] = struct{}{}
		}
		return nil
	}
	if err := addPolicyIDs(snapshot.policies.current, "id"); err != nil {
		return err
	}
	if err := addPolicyIDs(snapshot.policies.prior, "id"); err != nil {
		return err
	}
	if err := addPolicyIDs(snapshot.tasks.current, "policy_id"); err != nil {
		return err
	}
	if err := addPolicyIDs(snapshot.tasks.prior, "policy_id"); err != nil {
		return err
	}
	if len(policyIDs) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(policyIDs))
	for policyID := range policyIDs {
		ids = append(ids, policyID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var policies []model.Policy
	if err := tx.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}).
		Where("id IN ?", ids).
		Order("id").
		Find(&policies).Error; err != nil {
		return fmt.Errorf("config import rollback policy lock failed: %w", err)
	}
	if len(policies) != len(ids) {
		return fmt.Errorf("config import rollback policy rows changed during restore")
	}
	return nil
}

func newConfigImportTableSnapshot(table, primaryKey, where string, args ...any) configImportTableSnapshot {
	return configImportTableSnapshot{
		table:      table,
		primaryKey: primaryKey,
		where:      where,
		args:       args,
		prior:      make(map[string]map[string]any),
	}
}

func (snapshot *configImportTableSnapshot) capture(ctx context.Context, tx *gorm.DB) error {
	rows, err := snapshot.load(ctx, tx, false)
	if err != nil {
		return err
	}
	for _, row := range rows {
		key := rawConfigImportKey(row[snapshot.primaryKey])
		if key == "" {
			return fmt.Errorf("config import rollback row identity is unavailable")
		}
		snapshot.prior[key] = row
	}
	return nil
}

func (snapshot *configImportTableSnapshot) sealIDs(ctx context.Context, tx *gorm.DB, ids []any) error {
	snapshot.where = snapshot.primaryKey + " IN ?"
	snapshot.args = []any{ids}
	rows, err := snapshot.load(ctx, tx, false)
	if err != nil {
		return err
	}
	if len(rows) != len(ids) {
		return fmt.Errorf("config import rollback cannot seal writes in %s", snapshot.table)
	}
	snapshot.current = make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		key := rawConfigImportKey(row[snapshot.primaryKey])
		if key == "" {
			return fmt.Errorf("config import rollback row identity is unavailable")
		}
		snapshot.current[key] = row
		if _, exists := snapshot.prior[key]; !exists {
			snapshot.created = append(snapshot.created, row[snapshot.primaryKey])
		}
	}
	for key := range snapshot.prior {
		if _, exists := snapshot.current[key]; !exists {
			delete(snapshot.prior, key)
		}
	}
	return nil
}

func (snapshot *configImportTableSnapshot) verifyCurrent(ctx context.Context, tx *gorm.DB) error {
	// An explicitly captured empty set still needs protection against inserts.
	if snapshot == nil || snapshot.current == nil {
		return nil
	}
	rows, err := snapshot.load(ctx, tx, true)
	if err != nil {
		return err
	}
	if len(rows) != len(snapshot.current) {
		return fmt.Errorf("config import rollback detected concurrent changes in %s", snapshot.table)
	}
	for _, row := range rows {
		expected, ok := snapshot.current[rawConfigImportKey(row[snapshot.primaryKey])]
		if !ok || !configImportRowsEqual(expected, row) {
			return fmt.Errorf("config import rollback detected concurrent changes in %s", snapshot.table)
		}
	}
	return nil
}

func (snapshot *configImportTableSnapshot) load(ctx context.Context, tx *gorm.DB, lock bool) ([]map[string]any, error) {
	if snapshot.table == "" || len(snapshot.args) == 0 || configImportEmptyTarget(snapshot.args) {
		return nil, nil
	}
	rows := make([]map[string]any, 0)
	query := tx.WithContext(ctx).Table(snapshot.table).Where(snapshot.where, snapshot.args...).Order(snapshot.primaryKey)
	if lock && tx.Name() == "postgres" {
		query = query.Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"})
	}
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	if snapshot.table == "nodes" || snapshot.table == "ssh_keys" {
		for _, row := range rows {
			delete(row, "probe_generation")
		}
	}
	return rows, nil
}

func configImportRowsEqual(expected, actual map[string]any) bool {
	if len(expected) != len(actual) {
		return false
	}
	for key, expectedValue := range expected {
		actualValue, ok := actual[key]
		if !ok || !configImportValuesEqual(expectedValue, actualValue) {
			return false
		}
	}
	return true
}

func configImportValuesEqual(expected, actual any) bool {
	switch expectedValue := expected.(type) {
	case []byte:
		actualValue, ok := actual.([]byte)
		return ok && reflect.DeepEqual(expectedValue, actualValue)
	case string:
		if actualValue, ok := actual.([]byte); ok {
			return expectedValue == string(actualValue)
		}
	}
	if expectedTime, ok := expected.(time.Time); ok {
		actualTime, ok := actual.(time.Time)
		return ok && expectedTime.Equal(actualTime)
	}
	return reflect.DeepEqual(expected, actual)
}

func configImportCASPredicate(db *gorm.DB, primaryKey string, row map[string]any) (string, []any, error) {
	primaryValue, ok := row[primaryKey]
	if !ok {
		return "", nil, fmt.Errorf("config import rollback row identity is unavailable")
	}
	keys := make([]string, 0, len(row))
	for key := range row {
		if key != primaryKey {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	predicate := primaryKey + " = ?"
	args := []any{primaryValue}
	for _, key := range keys {
		if row[key] == nil {
			predicate += " AND " + key + " IS NULL"
			continue
		}
		if timestamp, isTimestamp := row[key].(time.Time); isTimestamp && db != nil && db.Name() == "sqlite" {
			predicate += " AND (CAST(" + key + " AS TEXT) = ? OR CAST(" + key + " AS TEXT) = ? OR CAST(" + key + " AS TEXT) = ? OR CAST(" + key + " AS TEXT) = ?)"
			args = append(args, configImportSQLiteTimestampValues(timestamp)...)
			continue
		}
		predicate += " AND " + key + " = ?"
		args = append(args, configImportCASValue(db, row[key]))
	}
	return predicate, args, nil

}

func configImportCASValue(db *gorm.DB, value any) any {
	if timestamp, ok := value.(time.Time); ok {
		if db != nil && db.Name() == "sqlite" {
			return timestamp.UTC().Format(time.RFC3339Nano)
		}
		return timestamp
	}
	return value
}

func configImportSQLiteTimestampValues(timestamp time.Time) []any {
	utc := timestamp.UTC()
	local := timestamp.Local()
	const sqliteLayout = "2006-01-02 15:04:05.999999999-07:00"
	return []any{
		utc.Format(time.RFC3339Nano),
		utc.Format(sqliteLayout),
		local.Format(time.RFC3339Nano),
		local.Format(sqliteLayout),
	}

}

func (snapshot *configImportTableSnapshot) restore(ctx context.Context, tx *gorm.DB) error {
	if err := snapshot.restorePrior(ctx, tx); err != nil {
		return err
	}
	return snapshot.deleteCreated(ctx, tx)
}

func (snapshot *configImportTableSnapshot) deleteCreated(ctx context.Context, tx *gorm.DB) error {
	if snapshot == nil || len(snapshot.created) == 0 {
		return nil
	}
	if snapshot.table == "tasks" {
		// The owned tasks were verified under lock. Delete them together so
		// ON DELETE SET NULL cannot change an owned row before it is deleted.
		result := tx.WithContext(ctx).Exec("DELETE FROM tasks WHERE id IN ?", snapshot.created)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(snapshot.created)) {
			return fmt.Errorf("config import rollback task rows changed during restore")
		}
		return nil
	}
	for _, value := range snapshot.created {
		key := rawConfigImportKey(value)
		row, exists := snapshot.current[key]
		if !exists {
			return fmt.Errorf("config import rollback created row %s in %s is unavailable", key, snapshot.table)
		}
		predicate, args, err := configImportCASPredicate(tx, snapshot.primaryKey, row)
		if err != nil {
			return err
		}
		result := tx.WithContext(ctx).Exec(
			"DELETE FROM "+snapshot.table+" WHERE "+predicate,
			args...,
		)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("config import rollback created row %s in %s changed during restore", key, snapshot.table)
		}
	}
	return nil
}

func (snapshot *configImportTableSnapshot) restorePrior(ctx context.Context, tx *gorm.DB) error {
	if snapshot == nil || len(snapshot.prior) == 0 {
		return nil
	}
	keys := make([]string, 0, len(snapshot.prior))
	for key := range snapshot.prior {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		row := snapshot.prior[key]
		expectedCurrent, ok := snapshot.current[key]
		if !ok {
			return fmt.Errorf("config import rollback prior row %s in %s is unavailable", key, snapshot.table)
		}
		if snapshot.table == "nodes" {
			// Revisions are database-owned. Keep the sealed value in the CAS
			// predicate, but let the trigger assign a fresh revision on restore.
			restored := make(map[string]any, len(row))
			for column, value := range row {
				if column != "config_revision" {
					restored[column] = value
				}
			}
			row = restored
		}
		predicate, args, err := configImportCASPredicate(tx, snapshot.primaryKey, expectedCurrent)
		if err != nil {
			return err
		}
		result := tx.WithContext(ctx).Table(snapshot.table).Where(predicate, args...).Updates(row)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("config import rollback prior row %s in %s changed during restore", key, snapshot.table)
		}
	}
	return nil
}

func (snapshot *configImportRollbackSnapshot) validateTaskRollbackOwnership(ctx context.Context, tx *gorm.DB) error {
	var tasks []model.Task
	if err := tx.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}).
		Select("id", "node_id", "policy_id", "executor_type", "rsync_target").
		Order("id").
		Find(&tasks).Error; err != nil {
		return fmt.Errorf("config import rollback task ownership query failed: %w", err)
	}

	projected := make(map[uint]policyPkg.TargetOwner, len(tasks))
	for _, task := range tasks {
		if !policyPkg.IsCoreLocalTarget(task.ExecutorType, task.RsyncTarget) {
			continue
		}
		projected[task.ID] = policyPkg.TargetOwner{
			NodeID: task.NodeID,
			TaskID: task.ID,
			Target: task.RsyncTarget,
		}
		if task.PolicyID != nil {
			projected[task.ID] = policyPkg.TargetOwner{
				PolicyID: *task.PolicyID,
				NodeID:   task.NodeID,
				TaskID:   task.ID,
				Target:   task.RsyncTarget,
			}
		}
	}

	for _, row := range snapshot.tasks.current {
		taskID, ok := configImportRollbackUint(row["id"])
		if !ok {
			return fmt.Errorf("config import rollback task identity is unavailable")
		}
		delete(projected, taskID)
	}
	for key, row := range snapshot.tasks.prior {
		taskID, ok := configImportRollbackUint(row["id"])
		if !ok || rawConfigImportKey(row["id"]) != key {
			return fmt.Errorf("config import rollback task identity is unavailable")
		}
		delete(projected, taskID)
		owner, local, err := configImportRollbackTaskOwner(row)
		if err != nil {
			return err
		}
		if local {
			projected[taskID] = owner
		}
	}

	ids := make([]uint, 0, len(projected))
	for taskID := range projected {
		ids = append(ids, taskID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	owners := make([]policyPkg.TargetOwner, 0, len(ids))
	for _, taskID := range ids {
		owners = append(owners, projected[taskID])
	}
	if err := policyPkg.ValidateTargetOwners(owners); err != nil {
		return fmt.Errorf("config import rollback task ownership conflict: %w", err)
	}
	return nil
}

func configImportRollbackTaskOwner(row map[string]any) (policyPkg.TargetOwner, bool, error) {
	taskID, ok := configImportRollbackUint(row["id"])
	if !ok {
		return policyPkg.TargetOwner{}, false, fmt.Errorf("config import rollback task identity is unavailable")
	}
	executorType := rawConfigImportString(row["executor_type"])
	target := rawConfigImportString(row["rsync_target"])
	if !policyPkg.IsCoreLocalTarget(executorType, target) {
		return policyPkg.TargetOwner{}, false, nil
	}
	owner := policyPkg.TargetOwner{
		TaskID: taskID,
		NodeID: 0,
		Target: target,
	}
	if nodeID, ok := configImportRollbackUint(row["node_id"]); ok {
		owner.NodeID = nodeID
	}
	if policyID, ok := configImportRollbackUint(row["policy_id"]); ok {
		owner.PolicyID = policyID
	}
	return owner, true, nil
}

func configImportRollbackUint(value any) (uint, bool) {
	var parsed uint64
	switch typed := value.(type) {
	case uint:
		if typed == 0 {
			return 0, false
		}
		return typed, true
	case uint8:
		parsed = uint64(typed)
	case uint16:
		parsed = uint64(typed)
	case uint32:
		parsed = uint64(typed)
	case uint64:
		parsed = typed
	case int:
		if typed <= 0 {
			return 0, false
		}
		parsed = uint64(typed)
	case int8:
		if typed <= 0 {
			return 0, false
		}
		parsed = uint64(typed)
	case int16:
		if typed <= 0 {
			return 0, false
		}
		parsed = uint64(typed)
	case int32:
		if typed <= 0 {
			return 0, false
		}
		parsed = uint64(typed)
	case int64:
		if typed <= 0 {
			return 0, false
		}
		parsed = uint64(typed)
	default:
		return normalizeUintValue(value)
	}
	if parsed == 0 || parsed > uint64(^uint(0)) {
		return 0, false
	}
	return uint(parsed), true
}

func importRecordNames(records []map[string]any) []string {
	names := make([]string, 0, len(records))
	for _, record := range records {
		if name, ok := record["name"].(string); ok && strings.TrimSpace(name) != "" {
			names = append(names, strings.TrimSpace(name))
		}
	}
	return uniqueSortedConfigImportStrings(names)
}

func uniqueSortedConfigImportStrings(values []string) []string {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			set[value] = struct{}{}
		}
	}
	result := make([]string, 0, len(set))
	for value := range set {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func configImportEmptyTarget(args []any) bool {
	for _, arg := range args {
		switch value := arg.(type) {
		case []string:
			if len(value) == 0 {
				return true
			}
		case []any:
			if len(value) == 0 {
				return true
			}
		}
	}
	return false
}

func rawConfigImportKey(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case []byte:
		return string(typed)
	default:
		return fmt.Sprint(value)
	}
}

func rawConfigImportString(value any) string {
	return rawConfigImportKey(value)
}
