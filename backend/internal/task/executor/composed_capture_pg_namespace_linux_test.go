package executor

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestComposedPGDataNamespace(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	for _, mode := range []string{"trusted", "ordinary_exclude", "other_unreadable", "missing", "symlink", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "project-b")
			data := filepath.Join(source, "database", "data")
			if err := os.MkdirAll(data, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, "compose.yaml"), []byte("services: {}"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "PG_VERSION"), []byte("17"), 0600); err != nil {
				t.Fatal(err)
			}
			// Same effective access as a non-owner facing PostgreSQL mode 0700. No
			// chown, second user or host database is needed.
			protect := func(dir string) {
				t.Helper()
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			}
			if mode != "replacement" && mode != "symlink" && mode != "missing" {
				protect(data)
			}
			if mode == "ordinary_exclude" || mode == "other_unreadable" {
				if _, err := os.ReadDir(data); !os.IsPermission(err) {
					t.Skip("unprivileged reader required")
				}
			}
			app := &ComposeDiscovery{projects: map[string]composeProject{"database": {PGDataBindPaths: []string{"data"}}}}
			dirs := verifiedPGDataPaths(app)
			src := excludeVerifiedPGData(backupsource.Source{ID: "project-b", Kind: "files", NodeID: 2, Path: source, Output: "app"}, dirs)
			switch mode {
			case "ordinary_exclude":
				dirs = nil
			case "other_unreadable":
				other := filepath.Join(source, "other", "data")
				if err := os.MkdirAll(other, 0700); err != nil {
					t.Fatal(err)
				}
				protect(other)
			case "missing", "symlink":
				if err := os.Rename(data, filepath.Join(root, "original")); err != nil {
					t.Fatal(err)
				}
				if mode == "symlink" {
					if err := os.Symlink(filepath.Join(root, "original"), data); err != nil {
						t.Fatal(err)
					}
				}
			}
			ctx := context.WithValue(t.Context(), pgNamespaceDirsKey{}, dirs)
			local := newComposedNamespaceCapture(model.Task{})
			before := local.before(ctx, src)
			if mode == "replacement" {
				if !before.valid {
					t.Fatal("fixture failed to observe initial directory")
				}
				if err := os.Rename(data, filepath.Join(root, "old")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(data, 0700); err != nil {
					t.Fatal(err)
				}
			}
			local.after(ctx, before)
			want := mode == "trusted"
			if local.available != want {
				t.Fatalf("local proof available=%t", local.available)
			}
			if want && (len(local.evidence.Operands) != 1 || len(local.evidence.Operands[0].FilesystemIDs) == 0 || local.evidence.Operands[0].Path != source) {
				t.Fatal("lost reader identity")
			}
			// Run the actual SSH-side wrapper and parser locally. An in-flight directory
			// replacement must invalidate an otherwise successful sender exit.
			nonce := strings.Repeat("a", 64)
			command := composedRsyncProofCommand(model.Task{}, source, nonce, dirs)
			if mode == "replacement" {
				bin := t.TempDir()
				t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
				t.Setenv("PG_TEST_DIR", data)
				if err := os.WriteFile(filepath.Join(bin, "rsync"), []byte("#!/bin/sh\nset -eu\nmv \"$PG_TEST_DIR\" \"$PG_TEST_DIR.old\"\nmkdir \"$PG_TEST_DIR\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "sh", "-c", command+" --version")
			var diagnostic bytes.Buffer
			writer := &composedRsyncProofWriter{diagnostic: &diagnostic, nonce: nonce}
			cmd.Stderr = writer
			if err := cmd.Run(); err != nil {
				t.Fatalf("sender failed: %v", err)
			}
			if err := writer.finish(); err != nil {
				t.Fatal(err)
			}
			if writer.proof.valid != want {
				t.Fatalf("SSH-side proof available=%t", writer.proof.valid)
			}
			if want && (len(writer.proof.operands) != 1 || writer.proof.operands[0].Path != source || len(writer.proof.operands[0].FilesystemIDs) == 0) {
				t.Fatal("incomplete SSH-side proof")
			}
		})
	}
}
