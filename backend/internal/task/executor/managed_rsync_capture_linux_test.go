//go:build linux

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

func TestManagedLocalCaptureRecordsOnlyStableEvidence(t *testing.T) {
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, "")
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
	for _, change := range []bool{false, true} {
		t.Run(map[bool]string{false: "stable", true: "replaced"}[change], func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "source")
			if err := os.Mkdir(source, 0700); err != nil {
				t.Fatal(err)
			}
			called := 0
			input := provider.RsyncTreePublicationInput{}
			request := PublicationExecutionRequest{Task: model.Task{RsyncSource: source}, RecordRsyncNamespace: func(_ context.Context, e backupsource.NamespaceEvidence) error {
				called++
				if !e.Valid() || len(e.Operands) != 1 || e.Operands[0].Path != source || e.Operands[0].Kind != backupsource.KindFiles {
					t.Fatalf("invalid namespace evidence")
				}
				return nil
			}}
			configureManagedLocalCapture(context.Background(), &input, request, source)
			if err := input.BeforeTransfer(context.Background()); err != nil {
				t.Fatal(err)
			}
			if change {
				if err := os.Rename(source, source+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(source, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := input.BeforeCommit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if (called == 1) == change {
				t.Fatalf("recorded evidence %d times, source replaced=%v", called, change)
			}
		})
	}
}

func TestManagedLocalCaptureUsesCleanedTransferOperand(t *testing.T) {
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, "")
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
	root := t.TempDir()
	actual := filepath.Join(root, "data")
	other := filepath.Join(root, "other")
	for _, path := range []string{actual, filepath.Join(other, "subdir"), filepath.Join(other, "data")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(other, "subdir"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	operand := root + "/link/../data"
	var evidence backupsource.NamespaceEvidence
	input := provider.RsyncTreePublicationInput{}
	request := PublicationExecutionRequest{Task: model.Task{RsyncSource: operand}, RecordRsyncNamespace: func(_ context.Context, recorded backupsource.NamespaceEvidence) error {
		evidence = recorded
		return nil
	}}
	configureManagedLocalCapture(context.Background(), &input, request, operand)
	if err := input.BeforeTransfer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := input.BeforeCommit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !evidence.Valid() || len(evidence.Operands) != 1 || evidence.Operands[0].Path != actual {
		t.Fatalf("namespace evidence=%+v, want transfer operand %q", evidence, actual)
	}
}

func TestManagedLocalCapturePropagatesRecordFailure(t *testing.T) {
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, "")
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
	source := t.TempDir()
	failure := errors.New("record failed")
	input := provider.RsyncTreePublicationInput{}
	configureManagedLocalCapture(context.Background(), &input, PublicationExecutionRequest{Task: model.Task{RsyncSource: source}, RecordRsyncNamespace: func(context.Context, backupsource.NamespaceEvidence) error { return failure }}, source)
	if err := input.BeforeTransfer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := input.BeforeCommit(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("record failure=%v", err)
	}
}
