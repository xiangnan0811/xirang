//go:build linux

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

func TestComposedConfinedNoTrailingSlashProof(t *testing.T) {
	helper := os.Getenv("XIRANG_COMPOSED_PROOF_HELPER")
	if helper == "" {
		t.Skip("matching confinement helper not configured")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "directory")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	for _, path := range []string{file, filepath.Join(dir, "payload")} {
		if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(rsyncconfinement.HelperPathEnv, helper)
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, root)
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{dir, file} {
		t.Run(filepath.Base(source), func(t *testing.T) {
			parent := t.TempDir()
			var proof composedRemoteProof
			if err := captureComposedFiles(context.Background(), model.Task{}, policy, backupsource.Source{Path: source}, filepath.Join(parent, "out"), parent, &proof); err != nil {
				t.Fatal(err)
			}
			if !proof.valid || len(proof.operands) != 1 || proof.operands[0].Path != source {
				t.Fatal("missing pinned source evidence")
			}
			output := filepath.Join(parent, "out")
			if source == dir {
				output = filepath.Join(output, "payload")
			}
			if data, err := os.ReadFile(output); err != nil || string(data) != "data" {
				t.Fatalf("payload=%q err=%v", data, err)
			}
		})
	}
}
