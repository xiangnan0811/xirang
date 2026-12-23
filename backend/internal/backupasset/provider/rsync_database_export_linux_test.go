//go:build linux

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
)

func databaseExportAttempt(fixture rsyncTreeReconcileFixture, mode backupasset.TaskPublicationMode) RsyncTreeAttemptV1 {
	attempt := fixture.attempt
	attempt.RecoveryPointID = strings.Repeat("c", 32)
	attempt.AttemptID = strings.Repeat("d", 32)
	attempt.StagingComponent = attempt.RecoveryPointID + "." + attempt.AttemptID
	attempt.FinalComponent = attempt.RecoveryPointID
	attempt.PublicationMode = mode
	if mode == backupasset.PublicationVersionedHardlink {
		attempt.ParentRecoveryPointID = fixture.attempt.RecoveryPointID
		attempt.ParentManifestDigest = fixture.commit.ManifestDigest
		attempt.ParentCommitDigest = fixture.commit.CommitMarkerDigest
	}
	return attempt
}

func TestRsyncDatabaseExportPublication(t *testing.T) {
	for _, mode := range []backupasset.TaskPublicationMode{backupasset.PublicationVersionedFullCopy, backupasset.PublicationVersionedHardlink} {
		t.Run(string(mode), func(t *testing.T) {
			fixture := newPublishedRsyncTreeReconcileFixture(t)
			attempt := databaseExportAttempt(fixture, mode)
			input := fixture.input
			input.DatabaseExport = &RsyncDatabaseExport{Filename: ".xirang-docker-postgres.sql", Write: func(ctx context.Context, dst io.Writer) error {
				_, err := io.WriteString(dst, "database contents")
				return err
			}}
			encoded, err := json.Marshal(input)
			if err != nil || strings.Contains(string(encoded), "docker-postgres") {
				t.Fatalf("runtime export leaked into JSON: %s, %v", encoded, err)
			}
			commit := runRsyncTreePublicationForTest(t, fixture.strategy, attempt, input)
			candidate := filepath.Join(fixture.root, "points", attempt.FinalComponent, "tree")
			content, err := os.ReadFile(filepath.Join(candidate, input.DatabaseExport.Filename))
			if err != nil || string(content) != "database contents" {
				t.Fatalf("export content=%q err=%v", content, err)
			}
			info, err := os.Stat(filepath.Join(candidate, input.DatabaseExport.Filename))
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("export mode: %v, %v", info, err)
			}
			if commit.ManifestEntryCount != fixture.commit.ManifestEntryCount+1 {
				t.Fatalf("export absent from manifest: %+v", commit)
			}
			parent := filepath.Join(fixture.root, "points", fixture.attempt.FinalComponent, "tree", "file")
			parentInfo, err := os.Stat(parent)
			if err != nil {
				t.Fatal(err)
			}
			candidateInfo, err := os.Stat(filepath.Join(candidate, "file"))
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(parentInfo, candidateInfo) != (mode == backupasset.PublicationVersionedHardlink) {
				t.Fatal("normal file did not retain requested copy/link behavior")
			}
			parentContent, err := os.ReadFile(parent)
			if err != nil || string(parentContent) != "versioned payload" {
				t.Fatalf("parent changed: %q %v", parentContent, err)
			}
		})
	}
}

func TestRsyncDatabaseExportFailureDoesNotPublish(t *testing.T) {
	for _, scenario := range []string{"partial", "empty", "canceled", "collision", "symlink", "changed", "replaced"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newPublishedRsyncTreeReconcileFixture(t)
			attempt := databaseExportAttempt(fixture, backupasset.PublicationVersionedHardlink)
			input := fixture.input
			name := ".xirang-docker-postgres.archive"
			sentinel := filepath.Join(t.TempDir(), "sentinel")
			if err := os.WriteFile(sentinel, []byte("unchanged"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "collision":
				if err := os.WriteFile(filepath.Join(input.Source.LocalPath, name), []byte("original"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(sentinel, filepath.Join(input.Source.LocalPath, name)); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			called := false
			writeFailure := errors.New("export failed")
			input.DatabaseExport = &RsyncDatabaseExport{Filename: name, Write: func(ctx context.Context, dst io.Writer) error {
				called = true
				if scenario == "empty" {
					return nil
				}
				if _, err := io.WriteString(dst, "partial data"); err != nil {
					return err
				}
				switch scenario {
				case "partial":
					return writeFailure
				case "canceled":
					cancel()
				case "changed":
					return os.WriteFile(filepath.Join(fixture.root, "staging", attempt.StagingComponent, "tree", name), []byte("altered data"), 0o600)
				case "replaced":
					path := filepath.Join(fixture.root, "staging", attempt.StagingComponent, "tree", name)
					if err := os.Remove(path); err != nil {
						return err
					}
					if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
						return err
					}
					return writeFailure
				}
				return nil
			}}
			prepared, err := fixture.strategy.Prepare(ctx, PublicationPrepareRequest{Attempt: NewRsyncTreePublicationAttempt(attempt), RsyncTreeInput: &input})
			if err != nil {
				t.Fatal(err)
			}
			result, err := fixture.strategy.Execute(ctx, prepared, PublicationProgress{})
			if err == nil || result.ProviderCommit != nil {
				t.Fatalf("failure published: %+v, %v", result, err)
			}
			if (scenario == "collision" || scenario == "symlink") && called {
				t.Fatal("callback ran after a collision")
			}
			stagedExport := filepath.Join(fixture.root, "staging", attempt.StagingComponent, "tree", name)
			if scenario == "partial" || scenario == "empty" || scenario == "canceled" {
				if _, statErr := os.Lstat(stagedExport); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("partial export was not removed: %v", statErr)
				}
			}
			if scenario == "replaced" {
				if !errors.Is(err, writeFailure) || !errors.Is(err, errRsyncManagedTreeUnsafe) {
					t.Fatalf("write and cleanup errors were not preserved: %v", err)
				}
				if got, readErr := os.ReadFile(stagedExport); readErr != nil || string(got) != "replacement" {
					t.Fatalf("replacement was removed or changed: %q, %v", got, readErr)
				}
			}
			if _, err := os.Stat(filepath.Join(fixture.root, "points", attempt.FinalComponent)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected final point: %v", err)
			}
			parent := filepath.Join(fixture.root, "points", fixture.attempt.FinalComponent, "tree", "file")
			if got, err := os.ReadFile(parent); err != nil || string(got) != "versioned payload" {
				t.Fatalf("parent changed: %q, %v", got, err)
			}
			if got, err := os.ReadFile(sentinel); err != nil || string(got) != "unchanged" {
				t.Fatalf("sentinel changed: %q, %v", got, err)
			}
		})
	}
}

func TestRsyncDatabaseExportNotRunAfterRsyncFailure(t *testing.T) {
	fixture := newPublishedRsyncTreeReconcileFixture(t)
	attempt := databaseExportAttempt(fixture, backupasset.PublicationVersionedFullCopy)
	input := fixture.input
	called := false
	input.DatabaseExport = &RsyncDatabaseExport{Filename: ".xirang-redis.rdb", Write: func(context.Context, io.Writer) error {
		called = true
		return nil
	}}
	strategy, err := NewRsyncTreePublicationStrategy(fixedRsyncTreeProcessRunner{result: rsyncTreeProcessResult{ExitCode: 23, ExitCodeKnown: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := strategy.Prepare(context.Background(), PublicationPrepareRequest{Attempt: NewRsyncTreePublicationAttempt(attempt), RsyncTreeInput: &input})
	if err != nil {
		t.Fatal(err)
	}
	result, err := strategy.Execute(context.Background(), prepared, PublicationProgress{})
	if err != nil || called || result.Completion != backupasset.CompletionKnownNonzero || result.ProviderCommit != nil {
		t.Fatalf("export ran or failure was misclassified: called=%v result=%+v err=%v", called, result, err)
	}
}

func TestRsyncDatabaseExportFilenameValidation(t *testing.T) {
	for _, name := range []string{".xirang-docker-postgres.sql", ".xirang-mongo.archive", ".xirang-redis.rdb"} {
		if !validRsyncDatabaseExportFilename(name) {
			t.Fatalf("valid filename rejected: %q", name)
		}
	}
	for _, name := range []string{".xirang-.sql", "../.xirang-a.sql", ".xirang-a/../b.sql", ".xirang-a\\b.sql", ".xirang-a.sql/", ".xirang-a.txt"} {
		if validRsyncDatabaseExportFilename(name) {
			t.Fatalf("invalid filename accepted: %q", name)
		}
	}
}
