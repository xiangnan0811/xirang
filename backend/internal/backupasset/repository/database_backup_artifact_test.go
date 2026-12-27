package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/policy"
)

// snapshotReadGate stops at the first context check after a real snapshot has
// received bytes, without adding synchronization hooks to production code.
type snapshotReadGate struct {
	context.Context
	dir     string
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func sourceDescriptors(source string) int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && (target == source || target == source+" (deleted)") {
			count++
		}
	}
	return count
}

func snapshotDescriptors(dir string) int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	count := 0
	for _, entry := range entries {
		path := filepath.Join("/proc/self/fd", entry.Name())
		target, err := os.Readlink(path)
		if err != nil || !strings.HasPrefix(target, filepath.Join(dir, "xirang-database-copy-")) {
			continue
		}
		count++
	}
	return count
}

func (g *snapshotReadGate) Err() error {
	if snapshotDescriptors(g.dir) > 0 {
		entries, _ := os.ReadDir("/proc/self/fd")
		for _, entry := range entries {
			path := filepath.Join("/proc/self/fd", entry.Name())
			target, err := os.Readlink(path)
			if err != nil || !strings.HasPrefix(target, filepath.Join(g.dir, "xirang-database-copy-")) {
				continue
			}
			info, err := os.Stat(path)
			if err == nil && info.Size() > 0 {
				g.once.Do(func() { close(g.reached); <-g.release })
				break
			}
		}
	}
	return g.Context.Err()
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
	snapshotDir := t.TempDir()
	t.Setenv("TMPDIR", snapshotDir)
	db := newRepositoryTestDB(t)
	if err := db.AutoMigrate(&model.Policy{}, &model.DatabaseBackupRepair{}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "database.sql")
	newPath := filepath.Join(dir, "new-target")
	body := []byte(strings.Repeat("verified database contents", 42000))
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
	admission := &publicationAdmission{mode: publication.AdmissionManaged, generation: 12}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: provider.NewRegistry(), Admission: admission})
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
	if fullDir := os.Getenv("XR831_TEST_ENOSPC_DIR"); fullDir != "" {
		if err := os.Setenv("TMPDIR", fullDir); err != nil {
			t.Fatal(err)
		}
		fullRequest := request
		fullRequest.Range = &content.ResolvedRange{Offset: 0, Length: 8192}
		fullRequest.MaxBytes = 8192
		before := admission.closedCount()
		s, openErr := service.OpenContentSource(ctx, fullRequest)
		if s != nil {
			_ = s.Close()
		}
		if err := os.Setenv("TMPDIR", snapshotDir); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(openErr, syscall.ENOSPC) || admission.closedCount() != before+1 || snapshotDescriptors(fullDir) != 0 || sourceDescriptors(oldPath) != 0 {
			t.Fatalf("ENOSPC: err=%v releases=%d snapshotFDs=%d sourceFDs=%d", openErr, admission.closedCount()-before, snapshotDescriptors(fullDir), sourceDescriptors(oldPath))
		}
		t.Log("real ENOSPC propagated; source and snapshot descriptors closed; admission released")
	}
	testProtectedSourceInterruptions(t, service, admission, request, oldPath, body, snapshotDir)
	for _, tc := range []struct {
		mode                content.SourceMode
		offset, length, max int64
	}{
		{content.SourceModeRange, (1 << 20) - 3, 8, 8},
		{content.SourceModeRange, int64(len(body)) - 1, 1, 1},
		{content.SourceModeSequential, 0, 0, 17},
		{content.SourceModeStat, 0, 0, 0},
	} {
		r := request
		r.Mode, r.MaxBytes = tc.mode, tc.max
		if tc.mode == content.SourceModeRange {
			r.Range = &content.ResolvedRange{Offset: tc.offset, Length: tc.length}
		} else {
			r.Range = nil
		}
		s, err := service.openProtectedContent(ctx, r, record, artifact, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.mode != content.SourceModeStat {
			got, err := io.ReadAll(s.Reader())
			length := tc.length
			if tc.mode == content.SourceModeSequential {
				length = tc.max
			}
			if err != nil || string(got) != string(body[tc.offset:tc.offset+length]) {
				t.Fatalf("mode %s: %q %v", tc.mode, got, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalidRange := range []content.ResolvedRange{{Offset: int64(len(body)) - 1, Length: 2}, {Offset: -1, Length: 1}, {Offset: 1, Length: 1<<63 - 1}} {
		invalid := request
		invalid.Range = &invalidRange
		if s, err := service.openProtectedContent(ctx, invalid, record, artifact, nil); err == nil {
			_ = s.Close()
			t.Fatal("out of range accepted")
		}
	}
	pinned, _, _, err := policy.OpenVerifiedDatabaseCopySnapshot(ctx, db, task.ID, 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := pinned.Stat(); err != nil || info.Size() != 5 {
		t.Fatalf("snapshot size: %v %v", info, err)
	}
	if err := pinned.Close(); err != nil {
		t.Fatal(err)
	}
	wrongArtifact := artifact
	wrongArtifact.RunID++
	if s, err := service.openProtectedContent(ctx, request, record, wrongArtifact, nil); err == nil {
		_ = s.Close()
		t.Fatal("mismatched run accepted")
	}
	expiring, err := service.openProtectedContent(ctx, request, record, artifact, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("state", backupasset.RecoveryPointExpiring).Error; err != nil {
		t.Fatal(err)
	}
	if err := expiring.Revalidate(ctx); err == nil {
		t.Fatal("expiring point revalidated")
	}
	if err := expiring.Close(); err == nil {
		t.Fatal("expiring point closed successfully")
	}
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", point.ID).Update("state", backupasset.RecoveryPointObserved).Error; err != nil {
		t.Fatal(err)
	}
	beforeClosed := admission.closedCount()
	results := make(chan error, 4)
	for i := range cap(results) {
		go func(offset int64) {
			r := request
			r.Range = &content.ResolvedRange{Offset: offset, Length: 5}
			s, err := service.OpenContentSource(ctx, r)
			if err != nil {
				results <- err
				return
			}
			got, readErr := io.ReadAll(s.Reader())
			closeErr := s.Close()
			if readErr != nil {
				results <- readErr
				return
			}
			if closeErr != nil {
				results <- closeErr
				return
			}
			if string(got) != string(body[offset:offset+5]) {
				results <- errors.New("concurrent range changed")
				return
			}
			results <- nil
		}(int64(i * 5))
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got := admission.closedCount() - beforeClosed; got != int32(cap(results)) {
		t.Fatalf("concurrent admission releases=%d", got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if s, err := service.openProtectedContent(cancelled, request, record, artifact, nil); err == nil {
		_ = s.Close()
		t.Fatal("cancelled open accepted")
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
		t.Fatal("same-size mutation accepted")
	}
	if err := os.WriteFile(oldPath, body, 0600); err != nil {
		t.Fatal(err)
	}
	changed := append([]byte(nil), body...)
	changed[len(changed)-1] ^= 1
	if err := os.WriteFile(oldPath, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := service.openProtectedContent(ctx, request, record, artifact, nil); err == nil {
		_ = s.Close()
		t.Fatal("mutation outside range accepted")
	}
	if err := os.WriteFile(oldPath, body[:len(body)-1], 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := service.openProtectedContent(ctx, request, record, artifact, nil); err == nil {
		_ = s.Close()
		t.Fatal("truncated source accepted")
	}
	replacement := filepath.Join(dir, "replacement.sql")
	if err := os.WriteFile(replacement, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, oldPath); err != nil {
		t.Fatal(err)
	}
	if s, err := service.openProtectedContent(ctx, request, record, artifact, nil); err == nil {
		_ = s.Close()
		t.Fatal("replacement source accepted")
	}
}

func testProtectedSourceInterruptions(t *testing.T, service *Service, admission *publicationAdmission, request content.SourceRequest, path string, body []byte, snapshotDir string) {
	t.Helper()
	if snapshotDescriptors(snapshotDir) < 0 {
		t.Log("/proc/self/fd unavailable; interruption descriptor checks skipped")
		return
	}
	type openResult struct {
		session content.SourceSession
		err     error
	}
	for _, kind := range []string{"cancel", "timeout", "truncate", "replace"} {
		t.Run("during-read/"+kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if kind == "timeout" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
			}
			defer cancel()
			gate := &snapshotReadGate{Context: ctx, dir: snapshotDir, reached: make(chan struct{}), release: make(chan struct{})}
			releaseGate := sync.OnceFunc(func() { close(gate.release) })
			defer releaseGate()
			result := make(chan openResult, 1)
			before := admission.closedCount()
			go func() { s, err := service.OpenContentSource(gate, request); result <- openResult{s, err} }()
			select {
			case <-gate.reached:
			case got := <-result:
				if got.session != nil {
					_ = got.session.Close()
				}
				t.Fatalf("source finished before barrier: %v", got.err)
			case <-time.After(10 * time.Second):
				t.Fatal("snapshot barrier not reached")
			}
			if snapshotDescriptors(snapshotDir) != 1 {
				releaseGate()
				t.Fatal("snapshot descriptor missing at barrier")
			}
			switch kind {
			case "cancel":
				cancel()
			case "timeout":
				<-ctx.Done()
			case "truncate":
				if err := os.Truncate(path, 0); err != nil {
					releaseGate()
					t.Fatal(err)
				}
			case "replace":
				replacement := filepath.Join(filepath.Dir(path), "during-read-replacement")
				changed := append([]byte(nil), body...)
				changed[len(changed)-1] ^= 1
				if err := os.WriteFile(replacement, changed, 0600); err != nil {
					releaseGate()
					t.Fatal(err)
				}
				if err := os.Rename(replacement, path); err != nil {
					releaseGate()
					t.Fatal(err)
				}
			}
			releaseGate()
			got := <-result
			if kind == "replace" && got.err == nil && got.session != nil {
				if err := got.session.Revalidate(context.Background()); err == nil {
					t.Error("replacement passed pre-send revalidation")
				}
				if err := got.session.Close(); err == nil {
					t.Error("replacement passed close revalidation")
				}
			} else {
				if got.session != nil {
					_ = got.session.Close()
					t.Error("interruption returned a session")
				}
				if got.err == nil {
					t.Error("interruption accepted")
				}
				if kind == "cancel" && !errors.Is(got.err, context.Canceled) {
					t.Errorf("cancel: %v", got.err)
				}
				if kind == "timeout" && !errors.Is(got.err, context.DeadlineExceeded) {
					t.Errorf("timeout: %v", got.err)
				}
			}
			if kind == "truncate" || kind == "replace" {
				if err := os.WriteFile(path, body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if count := snapshotDescriptors(snapshotDir); count != 0 {
				t.Errorf("leaked snapshot descriptors: %d", count)
			}
			if count := sourceDescriptors(path); count != 0 {
				t.Errorf("leaked source descriptors: %d", count)
			}
			if admission.closedCount() != before+1 {
				t.Error("interruption leaked admission")
			}
			reopened, err := NewService(Dependencies{DB: service.db, Foundation: enabledFoundation(), Registry: provider.NewRegistry(), Admission: admission})
			if err != nil {
				t.Fatal(err)
			}
			s, err := reopened.OpenContentSource(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			gotBytes, readErr := io.ReadAll(s.Reader())
			closeErr := s.Close()
			if readErr != nil || closeErr != nil || string(gotBytes) != string(body[2:7]) {
				t.Fatalf("reopen: %q %v %v", gotBytes, readErr, closeErr)
			}
			if count := snapshotDescriptors(snapshotDir); count != 0 {
				t.Errorf("retry leaked snapshot descriptors: %d", count)
			}
		})
	}
	t.Run("disconnect", func(t *testing.T) {
		before := admission.closedCount()
		finished := make(chan error, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s, err := service.OpenContentSource(r.Context(), request)
			if err != nil {
				finished <- err
				return
			}
			w.Header().Set("Content-Length", "65536")
			var first [1]byte
			if _, err = io.ReadFull(s.Reader(), first[:]); err == nil {
				_, err = w.Write(first[:])
			}
			if err == nil {
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
			finished <- errors.Join(err, s.Close())
		}))
		defer server.Close()
		resp, err := server.Client().Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		var first [1]byte
		if _, err := io.ReadFull(resp.Body, first[:]); err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("disconnect was not observed")
		}
		if first[0] != body[2] || snapshotDescriptors(snapshotDir) != 0 || sourceDescriptors(path) != 0 || admission.closedCount() != before+1 {
			t.Fatal("disconnect did not release protected source")
		}
		s, err := service.OpenContentSource(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		got, readErr := io.ReadAll(s.Reader())
		closeErr := s.Close()
		if readErr != nil || closeErr != nil || string(got) != string(body[2:7]) || snapshotDescriptors(snapshotDir) != 0 {
			t.Fatalf("disconnect retry: %q %v %v", got, readErr, closeErr)
		}
	})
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
