package repository

import (
	"context"
	"errors"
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
