package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

func TestProtectedDatabaseSnapshotPinsVerifiedBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "original.sql")
	original := []byte("original database contents")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	digest := sha256.Sum256(original)
	entry := model.RsyncCaptureManifestEntry{Size: int64(len(original)), SHA256: hex.EncodeToString(digest[:])}
	snapshot, err := snapshotProtectedDatabase(context.Background(), file, entry)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	if err := os.WriteFile(path, []byte(strings.Repeat("x", len(original))), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("snapshot changed: %q", got)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if changed, err := snapshotProtectedDatabase(context.Background(), file, entry); err == nil {
		_ = changed.Close()
		t.Fatal("same-size replacement accepted")
	}
}

func TestProtectedCatalogProjectsOnlyOneFile(t *testing.T) {
	repositoryID, pointID, source := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("a", 64)
	acc, err := provider.NewCatalogProjectionAccumulator(backupasset.ProviderRsync, repositoryID, pointID, source)
	if err != nil {
		t.Fatal(err)
	}
	session := &protectedCatalogSession{source: source, entry: model.RsyncCaptureManifestEntry{Size: 12, SHA256: source}, name: protectedDatabaseName, projection: acc}
	page, err := session.ListCanonical(context.Background(), provider.PageRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.NextCursor != "" || page.Items[0].NormalizedPath != protectedDatabaseName || page.Items[0].Fingerprint != source || page.Items[0].ProviderLocator.Native != protectedDatabaseLocator {
		t.Fatalf("unexpected projection: %+v", page)
	}
	if _, err := session.ListCanonical(context.Background(), provider.PageRequest{Limit: 1, Cursor: "other"}); !errors.Is(err, provider.ErrCatalogProtocol) {
		t.Fatalf("unexpected continuation error: %v", err)
	}
}

func TestProtectedArtifactUsesOriginalRunAfterRetarget(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		testProtectedArtifactUsesOriginalRunAfterRetarget(t, "postgres", protectedDatabaseName)
	})
	t.Run("redis", func(t *testing.T) {
		testProtectedArtifactUsesOriginalRunAfterRetarget(t, "docker-redis", protectedRedisDatabaseName)
	})
}

func testProtectedArtifactUsesOriginalRunAfterRetarget(t *testing.T, originalProfile, expectedName string) {
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	ctx := context.Background()
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&model.Policy{}, &model.DatabaseBackupRepair{}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "database.sql")
	newPath := filepath.Join(dir, "new-target")
	body := []byte("verified database contents")
	if err := os.WriteFile(oldPath, body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sibling.sql"), []byte("secret sibling"), 0600); err != nil {
		t.Fatal(err)
	}
	task := seedTask(t, db, "rsync", newPath, "")
	p := model.Policy{Name: "database", SourcePath: "/source", TargetPath: newPath, CronSpec: "0 0 * * *"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&task).Updates(map[string]any{"source": "policy", "policy_id": p.ID}).Error; err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	entry := model.RsyncCaptureManifestEntry{Kind: "file", Size: int64(len(body)), SHA256: hex.EncodeToString(digest[:])}
	manifest, err := model.EncodeRsyncCaptureManifest(model.RsyncCaptureManifest{Layout: model.TaskRunCaptureLayoutSingleFile, Entries: []model.RsyncCaptureManifestEntry{entry}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := model.EncodeRsyncCaptureRootSidecar("")
	if err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: strings.Repeat("a", 64), BackupCaptureLayout: model.TaskRunCaptureLayoutSingleFile, BackupCaptureRoot: root, BackupCaptureManifest: manifest}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	repair := model.DatabaseBackupRepair{TaskID: task.ID, NodeID: task.NodeID, PolicyID: p.ID, RunID: run.ID, OldTarget: oldPath, OriginalProfile: originalProfile, NewTarget: newPath, State: "ready"}
	if err := db.Create(&repair).Error; err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: provider.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := service.RegisterDatabaseBackupArtifact(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.RegisterDatabaseBackupArtifact(ctx, task.ID)
	if err != nil || again.ID != artifact.ID || artifact.RunID != run.ID {
		t.Fatalf("registration did not preserve run: %+v %v", again, err)
	}
	var point model.RecoveryPoint
	if err := db.First(&point, "id = ?", artifact.PointID).Error; err != nil {
		t.Fatal(err)
	}
	session, err := service.openProtectedCatalog(ctx, artifact, point)
	if err != nil {
		t.Fatal(err)
	}
	page, err := session.ListCanonical(ctx, provider.PageRequest{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].NormalizedPath != expectedName || page.Items[0].Name != expectedName || page.Items[0].Fingerprint != entry.SHA256 {
		t.Fatalf("unexpected catalog: %+v", page)
	}
	if _, err := session.Finalize(ctx); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	generation := model.CatalogGeneration{ID: strings.Repeat("c", 32), RecoveryPointID: point.ID, Generation: 1, State: string(catalog.GenerationComplete), IsActive: true, SourceFingerprint: entry.SHA256, StartedAt: artifact.CreatedAt, CreatedAt: artifact.CreatedAt, UpdatedAt: artifact.CreatedAt}
	if err := db.Create(&generation).Error; err != nil {
		t.Fatal(err)
	}
	catalogEntry := model.CatalogEntry{GenerationID: generation.ID, EntryID: strings.Repeat("b", 64), RecoveryPointID: point.ID, NormalizedPath: expectedName, Name: expectedName, EntryType: string(backupasset.CatalogEntryFile), Size: entry.Size, Fingerprint: entry.SHA256, FingerprintStrength: "strong", SecurityState: "sealed", EncryptedProviderLocator: page.Items[0].SealedProviderLocator, CreatedAt: artifact.CreatedAt}
	if err := db.Create(&catalogEntry).Error; err != nil {
		t.Fatal(err)
	}
	request := content.SourceRequest{Ref: backupasset.AssetRef{RecoveryPointID: point.ID, EntryID: catalogEntry.EntryID}, CatalogGenerationID: generation.ID, ExpectedSource: entry.SHA256, ExpectedEntry: entry.SHA256, Mode: content.SourceModeRange, MaxBytes: 5, Range: &content.ResolvedRange{Offset: 2, Length: 5}}
	record, err := service.loadExactContentRecord(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	readSession, err := service.openProtectedContent(ctx, request, record, artifact, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte(strings.Repeat("x", len(body))), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(readSession.Reader())
	if err != nil || string(got) != string(body[2:7]) {
		t.Fatalf("range lost snapshot: %q %v", got, err)
	}
	if err := readSession.Close(); err == nil {
		t.Fatal("source drift was not reported")
	}
	if err := service.refreshProtectedDatabase(ctx, artifact); err == nil {
		t.Fatal("same-size replacement accepted")
	}
}

func TestProtectedRepositoryHiddenFromListAndDetail(t *testing.T) {
	fixture := newMutableContentFixture(t)
	var point model.RecoveryPoint
	if err := fixture.db.First(&point, "id = ?", fixture.request.Ref.RecoveryPointID).Error; err != nil {
		t.Fatal(err)
	}
	artifact := model.DatabaseBackupArtifact{ID: strings.Repeat("a", 32), TaskID: 1, RunID: 1, NodeID: 1, RepositoryID: point.RepositoryID, PointID: point.ID, CreatedAt: fixture.service.utcNow()}
	if err := fixture.db.Create(&artifact).Error; err != nil {
		t.Fatal(err)
	}
	page, err := fixture.service.List(context.Background(), RepositoryListRequest{}, VisibilityScope{Role: "admin"}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.ID == point.RepositoryID {
			t.Fatal("protected repository listed")
		}
	}
	if _, err := fixture.service.Detail(context.Background(), point.RepositoryID, VisibilityScope{Role: "admin"}, RequestContext{}); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected detail: %v", err)
	}
	if _, err := fixture.service.Reconcile(context.Background(), point.RepositoryID, RequestContext{}); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("protected reconcile: %v", err)
	}
}
