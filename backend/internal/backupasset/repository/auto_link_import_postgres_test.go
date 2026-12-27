package repository

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/authoritylock"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestAutoConnectLargeRiskGroupPostgres(t *testing.T) {
	db := openProducerRetentionIntegrationDB(t, "postgres")
	if err := db.Create(&model.User{ID: 101, Username: "large-group-admin", Role: "admin", PasswordHash: "fixture"}).Error; err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		task := seedTask(t, db, "restic", fmt.Sprintf("/repo-%d", i), `{"repository_password":"secret"}`)
		seedAutoLinkResticSuccess(t, db, task.ID)
		autoLinkIntegrationGrant(t, db, task.ID, 101)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		digest := sha256.Sum256([]byte(binding.Locator))
		return testObservation(backupasset.ProviderRestic, fmt.Sprintf("%s%x", provider.NativeResticIdentityPrefix, digest)), nil
	}}
	traced, trace := tracedAutoLinkDB(db)
	service, wakes := autoLinkIntegrationService(t, traced, backupasset.ProviderRestic, prober)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := service.AutoConnect(ctx); err != nil {
		t.Fatalf("200-task postgres group: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 200 || prober.calls != 200 || *wakes != 1 || len(trace.rows) != 3 || trace.rows[0] != 100 || trace.rows[1] != 100 || trace.rows[2] != 100 || trace.sizes[1] != 100 || trace.sizes[2] != 100 {
		t.Fatalf("links=%d probes=%d wakes=%d grant rows=%v sizes=%v", count, prober.calls, *wakes, trace.rows, trace.sizes)
	}
}

type blockedAutoLinkProber struct {
	ready   chan struct{}
	proceed chan struct{}
}

func (prober *blockedAutoLinkProber) Probe(ctx context.Context, _ provider.AccessBinding, _ provider.OperationLimits) (provider.RepositoryObservation, error) {
	close(prober.ready)
	select {
	case <-prober.proceed:
		return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64)), nil
	case <-ctx.Done():
		return provider.RepositoryObservation{}, ctx.Err()
	}
}

func TestAutoLinkRevalidatesGrantUnderPostgresAutomationLock(t *testing.T) {
	db := openProducerRetentionIntegrationDB(t, "postgres")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, user := range []model.User{
		{ID: 101, Username: "auto-grant-one", Role: "admin", PasswordHash: "fixture"},
		{ID: 102, Username: "auto-grant-two", Role: "admin", PasswordHash: "fixture"},
	} {
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	task := seedTask(t, db, "restic", "/repo", `{"repository_password":"secret"}`)
	seedAutoLinkResticSuccess(t, db, task.ID)
	autoLinkIntegrationGrant(t, db, task.ID, 101)
	prober := &blockedAutoLinkProber{ready: make(chan struct{}), proceed: make(chan struct{})}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: prober}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	service.SetAutoConnectAdmission(func(context.Context, *gorm.DB) error { return nil })
	result := make(chan error, 1)
	go func() { result <- service.AutoConnect(ctx) }()
	select {
	case <-prober.ready:
	case err := <-result:
		t.Fatalf("preparation failed before probe: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	holder := db.WithContext(ctx).Begin()
	if holder.Error != nil {
		t.Fatal(holder.Error)
	}
	defer holder.Rollback()
	// This lock acquisition completes while the provider is paused.
	if err := authoritylock.LockAutomation(ctx, holder); err != nil {
		t.Fatal(err)
	}
	var holderPID int
	if err := holder.Raw("SELECT pg_backend_pid()").Scan(&holderPID).Error; err != nil {
		t.Fatal(err)
	}
	if err := holder.Model(&autoLinkGrant{}).Where("task_id = ?", task.ID).Update("actor_id", 102).Error; err != nil {
		t.Fatal(err)
	}
	close(prober.proceed)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int64
		if err := db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM pg_locks waiting JOIN pg_locks held
			ON held.locktype = waiting.locktype AND held.database = waiting.database
			AND held.classid = waiting.classid AND held.objid = waiting.objid AND held.objsubid = waiting.objsubid
			WHERE waiting.locktype = 'advisory' AND NOT waiting.granted AND held.granted AND held.pid = ?
			AND held.pid = ANY(pg_blocking_pids(waiting.pid))`, holderPID).Scan(&waiting).Error; err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("commit bypassed automation lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := holder.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("changed grant accepted: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ?", task.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("links=%d error=%v", count, err)
	}
}

type blockedImportPointLister struct {
	page    provider.NativePointPage
	ready   chan struct{}
	proceed chan struct{}
}

func (lister *blockedImportPointLister) ListPoints(ctx context.Context, _ provider.ReadSnapshot, _ provider.PageRequest) (provider.NativePointPage, error) {
	close(lister.ready)
	select {
	case <-lister.proceed:
		return lister.page, nil
	case <-ctx.Done():
		return provider.NativePointPage{}, ctx.Err()
	}
}

func TestImportDiscoverySerializesWithSharedResticFencePostgres(t *testing.T) {
	db := openProducerRetentionIntegrationDB(t, "postgres")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	task := seedTask(t, db, "restic", "/repository", `{"repository_password":"test"}`)
	nativeID := strings.Repeat("1", 64)
	snapshotID := strings.Repeat("2", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+nativeID)}
	lister := &blockedImportPointLister{ready: make(chan struct{}), proceed: make(chan struct{}), page: provider.NativePointPage{Items: []provider.NativePoint{{
		OpaqueDigest: snapshotID, CapturedAt: time.Now().UTC(), Semantics: backupasset.PointNativeSnapshot,
		SourceRevision: snapshotID, Locator: provider.PointLocator{Native: snapshotID},
	}}}}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRestic, provider.Registration{Prober: prober, PointLister: lister}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	connected, err := service.Connect(ctx, ConnectRequest{TaskID: task.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := service.DiscoverImportCandidates(ctx, connected.Repository.ID, ImportDiscoveryRequest{Limit: 10},
			RequestContext{Actor: backupasset.AuditActor{UserID: 1, Username: "admin", Role: "admin"}})
		result <- err
	}()
	select {
	case <-lister.ready:
	case err := <-result:
		t.Fatalf("discovery did not reach provider listing: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	holder := db.WithContext(ctx).Begin()
	if holder.Error != nil {
		t.Fatal(holder.Error)
	}
	defer holder.Rollback()
	if err := authoritylock.LockAutomation(ctx, holder); err != nil {
		t.Fatal(err)
	}
	var holderPID int
	if err := holder.Raw("SELECT pg_backend_pid()").Scan(&holderPID).Error; err != nil {
		t.Fatal(err)
	}
	var repository model.BackupRepository
	if err := holder.Clauses(clause.Locking{Strength: "UPDATE"}).First(&repository, "id = ?", connected.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := validateAutoLinkSharedRestic(holder, task, repository); err != nil {
		t.Fatalf("initial shared repository rejected: %v", err)
	}
	close(lister.proceed)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int64
		if err := db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM pg_stat_activity waiting
			WHERE waiting.state = 'active' AND waiting.wait_event_type = 'Lock'
			AND waiting.query ILIKE '%INSERT%backup_repository_import_candidates%'
			AND ? = ANY(pg_blocking_pids(waiting.pid))`, holderPID).Scan(&waiting).Error; err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("import bypassed shared repository gate: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := holder.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("discover after gate release: %v", err)
	}
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := authoritylock.LockAutomation(ctx, tx); err != nil {
			return err
		}
		return validateAutoLinkSharedRestic(tx, task, repository)
	}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("shared repository with imported candidate accepted: %v", err)
	}
}
