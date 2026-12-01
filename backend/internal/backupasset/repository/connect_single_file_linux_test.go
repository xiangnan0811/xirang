//go:build linux

package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

func TestConnectSingleFileOnlyForTaskAndWithoutMutation(t *testing.T) {
	db := newRepositoryTestDB(t)
	now := func() time.Time { return time.Date(2026, 7, 13, 9, 0, 0, 0, time.UTC) }
	limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := provider.NewRsyncAdapter(provider.NewCursorCodec(backupasset.NewKeyring(db, now), now, time.Hour), limits, 100, now)
	if err != nil {
		t.Fatal(err)
	}
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		return adapter.Probe(context.Background(), binding, limits)
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	wake := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	directory := filepath.Join(parent, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, "file")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		path         string
		repositoryID string
		singleFile   bool
	}{
		{"task-only file", file, "", true},
		{"repository-specific file", file, strings.Repeat("a", 32), false},
		{"missing", filepath.Join(parent, "missing"), "", false},
		{"symlink", link, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			task := seedTask(t, db, "rsync", test.path, "")
			result, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID, RepositoryID: test.repositoryID}, RequestContext{})
			if errors.Is(err, ErrRsyncSingleFileTarget) != test.singleFile || result.MutablePoint != nil {
				t.Fatalf("result=%+v error=%v singleFile=%v", result, err, test.singleFile)
			}
			if !test.singleFile {
				reason, _, ok := CapabilityFromError(err)
				if !ok || reason.Code != backupasset.CapabilityRepositoryOffline {
					t.Fatalf("error=%v reason=%+v", err, reason)
				}
			}
			for modelType := range map[any]struct{}{
				&model.BackupRepository{}: {}, &model.RepositoryAccessBinding{}: {}, &model.TaskRepositoryLink{}: {}, &model.RecoveryPoint{}: {},
			} {
				var count int64
				if err := db.Model(modelType).Count(&count).Error; err != nil || count != 0 {
					t.Fatalf("%T count=%d error=%v", modelType, count, err)
				}
			}
			if wake.calls.Load() != 0 {
				t.Fatal("failed connect woke catalog")
			}
		})
	}
	task := seedTask(t, db, "rsync", directory, "")
	result, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{})
	if err != nil || result.MutablePoint == nil {
		t.Fatalf("directory containing one file result=%+v error=%v", result, err)
	}
}
