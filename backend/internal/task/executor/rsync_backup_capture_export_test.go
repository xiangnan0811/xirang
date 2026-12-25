package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"xirang/backend/internal/model"
)

func TestDatabaseOnlyRsyncCapture(t *testing.T) {
	task := model.Task{ExecutorType: "rsync", RsyncTarget: filepath.Join(t.TempDir(), "target"), RsyncBinary: backupCaptureBinary(t)}
	payload := "database dump\n"
	export := &RsyncExport{Filename: ".xirang-postgres.sql", DatabaseOnly: true, Write: func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, payload)
		return err
	}}
	capture, err := PrepareRsyncBackupCaptureWithExport(context.Background(), task, nil, nil, export)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = capture.Close() })
	manifest, err := model.DecodeRsyncCaptureManifest(capture.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(payload))
	if manifest.Layout != model.TaskRunCaptureLayoutDirectoryContents || manifest.Root != "" || len(manifest.Entries) != 2 ||
		manifest.Entries[1].Path != export.Filename || manifest.Entries[1].SHA256 != hex.EncodeToString(hash[:]) {
		t.Fatalf("invalid database-only evidence: %+v", manifest)
	}
	if code, err := capture.Run(context.Background(), task, nil, nil); code != 0 || err != nil {
		t.Fatalf("run=%d err=%v", code, err)
	}
	if err := VerifyRsyncCaptureManifestTarget(context.Background(), task, capture.Manifest()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task.RsyncTarget, export.Filename), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyRsyncCaptureManifestTarget(context.Background(), task, capture.Manifest()); err == nil {
		t.Fatal("modified target accepted")
	}
}

func TestDatabaseOnlyCaptureRejectsInvalidOrFailedExport(t *testing.T) {
	for _, mode := range []string{"missing", "not-database-only", "unexpected-source", "invalid-name", "empty", "failure", "modified", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			task := model.Task{RsyncTarget: t.TempDir()}
			failure := errors.New("dump failure")
			export := &RsyncExport{Filename: ".xirang-postgres.sql", DatabaseOnly: true, Write: func(_ context.Context, w io.Writer) error {
				if mode == "empty" {
					return nil
				}
				if _, err := io.WriteString(w, "dump"); err != nil {
					return err
				}
				if mode == "failure" {
					return failure
				}
				if mode == "modified" {
					_, err := w.(*rsyncExportWriter).file.WriteAt([]byte("evil"), 0)
					return err
				}
				return nil
			}}
			switch mode {
			case "missing":
				export = nil
			case "not-database-only":
				export.DatabaseOnly = false
			case "unexpected-source":
				task.RsyncSource = "/must-not-be-read"
			case "invalid-name":
				export.Filename = "../escape"
			}
			ctx := context.Background()
			if mode == "canceled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			capture, err := PrepareRsyncBackupCaptureWithExport(ctx, task, nil, nil, export)
			if err == nil || capture != nil {
				t.Fatalf("failure accepted: capture=%v err=%v", capture, err)
			}
			if mode == "failure" && !errors.Is(err, failure) {
				t.Fatalf("lost export error: %v", err)
			}
			files, err := filepath.Glob(filepath.Join(tmp, "xirang-rsync-backup-capture-*"))
			if err != nil || len(files) != 0 {
				t.Fatalf("capture leaked: %v, %v", files, err)
			}
		})
	}
}

func TestRsyncBackupCaptureExportDirectoryLayouts(t *testing.T) {
	for _, contents := range []bool{false, true} {
		t.Run(fmt.Sprintf("contents=%t", contents), func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "source")
			if err := os.Mkdir(source, 0555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(source, 0700) })
			operand := source
			if contents {
				operand += "/"
			}
			target := filepath.Join(t.TempDir(), "absent")
			task := model.Task{ExecutorType: "rsync", RsyncSource: operand, RsyncTarget: target, RsyncBinary: backupCaptureBinary(t)}
			payload := "verified dump\n"
			capture, err := PrepareRsyncBackupCaptureWithExport(context.Background(), task, nil, nil, &RsyncExport{
				Filename: ".xirang-mysql.sql",
				Write: func(_ context.Context, w io.Writer) error {
					_, err := io.WriteString(w, payload)
					return err
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			directory := capture.directory
			t.Cleanup(func() { _ = capture.Close() })
			logicalRoot := strings.TrimSuffix(capture.source, string(filepath.Separator))
			info, err := os.Stat(logicalRoot)
			if err != nil || info.Mode().Perm() != 0555 {
				t.Fatalf("logical root mode=%v err=%v", info, err)
			}
			info, err = os.Stat(filepath.Join(logicalRoot, ".xirang-mysql.sql"))
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("export mode=%v err=%v", info, err)
			}
			manifest, err := model.DecodeRsyncCaptureManifest(capture.Manifest())
			if err != nil {
				t.Fatal(err)
			}
			expectedHash := sha256.Sum256([]byte(payload))
			found := false
			for _, entry := range manifest.Entries {
				if entry.Path == ".xirang-mysql.sql" {
					found = true
					if entry.Kind != "file" || entry.Size != int64(len(payload)) || entry.SHA256 != hex.EncodeToString(expectedHash[:]) {
						t.Fatalf("incorrect export evidence: %+v", entry)
					}
				}
			}
			if !found {
				t.Fatal("export absent from manifest")
			}
			if !contents && manifest.Root != "source" {
				t.Fatalf("exported directory treated as empty: root=%q", manifest.Root)
			}
			t.Cleanup(func() { relaxRsyncRestoreStagingPermissions(target) })
			if code, err := capture.Run(context.Background(), task, nil, nil); code != 0 || err != nil {
				t.Fatalf("run=%d err=%v", code, err)
			}
			if err := VerifyRsyncCaptureManifestTarget(context.Background(), task, capture.Manifest()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(source, ".xirang-mysql.sql")); !os.IsNotExist(err) {
				t.Fatalf("export changed live source: %v", err)
			}
			if err := capture.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(directory); !os.IsNotExist(err) {
				t.Fatalf("capture not cleaned: %v", err)
			}
		})
	}
}

func TestRsyncBackupCaptureExportFailuresCleanUp(t *testing.T) {
	for _, mode := range []string{"write", "empty", "modified", "file-collision", "directory-collision", "symlink-collision", "single-file", "source-symlink", "invalid-name", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			source := filepath.Join(t.TempDir(), "source")
			if err := os.Mkdir(source, 0700); err != nil {
				t.Fatal(err)
			}
			name := ".xirang-mysql.sql"
			switch mode {
			case "file-collision":
				backupCaptureWrite(t, filepath.Join(source, name), "existing")
			case "directory-collision":
				if err := os.Mkdir(filepath.Join(source, name), 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink-collision":
				if err := os.Symlink("missing", filepath.Join(source, name)); err != nil {
					t.Fatal(err)
				}
			case "single-file":
				backupCaptureWrite(t, filepath.Join(source, "file"), "existing")
				source = filepath.Join(source, "file")
			case "source-symlink":
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(source, link); err != nil {
					t.Fatal(err)
				}
				source = link
			case "invalid-name":
				name = "../escape"
			}
			task := model.Task{ExecutorType: "rsync", RsyncSource: source, RsyncTarget: t.TempDir(), RsyncBinary: backupCaptureBinary(t)}
			writeFailure := errors.New("export failed")
			called := false
			capture, err := PrepareRsyncBackupCaptureWithExport(context.Background(), task, nil, nil, &RsyncExport{Filename: name, Write: func(ctx context.Context, w io.Writer) error {
				called = true
				if mode == "empty" {
					return nil
				}
				if _, err := io.WriteString(w, "good"); err != nil {
					return err
				}
				switch mode {
				case "write":
					return writeFailure
				case "modified":
					_, err := w.(*rsyncExportWriter).file.WriteAt([]byte("evil"), 0)
					return err
				case "canceled":
					return context.Canceled
				}
				return nil
			}})
			if err == nil || capture != nil {
				t.Fatalf("failure accepted: capture=%v err=%v", capture, err)
			}
			if mode == "write" && !errors.Is(err, writeFailure) {
				t.Fatalf("write error lost: %v", err)
			}
			if mode == "modified" && !strings.Contains(err.Error(), "differs from captured stream") {
				t.Fatalf("modification not detected: %v", err)
			}
			if (strings.HasSuffix(mode, "collision") || mode == "single-file" || mode == "source-symlink" || mode == "invalid-name") && called {
				t.Fatal("export ran after invalid source or collision")
			}
			files, globErr := filepath.Glob(filepath.Join(tmp, "xirang-rsync-backup-capture-*"))
			if globErr != nil || len(files) != 0 {
				t.Fatalf("leaked captures=%v err=%v", files, globErr)
			}
		})
	}
}

func TestRsyncBackupCaptureExportConcurrentIsolation(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	task := model.Task{ExecutorType: "rsync", RsyncSource: source + "/", RsyncTarget: target, RsyncBinary: backupCaptureBinary(t)}
	const count = 3
	ready := make(chan struct{}, count)
	start := make(chan struct{})
	type result struct {
		capture *RsyncBackupCapture
		err     error
		payload string
	}
	results := make(chan result, count)
	var group sync.WaitGroup
	for i := range count {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			payload := fmt.Sprintf("dump-%d", index)
			entered := false
			capture, err := PrepareRsyncBackupCaptureWithExport(context.Background(), task, nil, nil, &RsyncExport{Filename: ".xirang-mysql.sql", Write: func(_ context.Context, w io.Writer) error {
				entered = true
				ready <- struct{}{}
				<-start
				_, err := io.WriteString(w, payload)
				return err
			}})
			if !entered {
				ready <- struct{}{}
			}
			results <- result{capture, err, payload}
		}(i)
	}
	for range count {
		<-ready
	}
	close(start)
	group.Wait()
	close(results)
	seen := make(map[string]bool)
	for result := range results {
		if result.err != nil {
			t.Error(result.err)
			continue
		}
		t.Cleanup(func() { _ = result.capture.Close() })
		if seen[result.capture.directory] {
			t.Fatal("shared capture directory")
		}
		seen[result.capture.directory] = true
		got, err := os.ReadFile(filepath.Join(result.capture.source, ".xirang-mysql.sql"))
		if err != nil || string(got) != result.payload {
			t.Fatalf("payload=%q err=%v", got, err)
		}
	}
}
