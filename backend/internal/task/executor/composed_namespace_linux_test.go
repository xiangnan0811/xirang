//go:build linux

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

func TestComposedNamespaceLocalSQLiteSidecars(t *testing.T) {
	t.Setenv("RSYNC_ALLOWED_SOURCE_PREFIXES", "")
	t.Setenv("RSYNC_ALLOWED_TARGET_PREFIXES", "")
	db := filepath.Join(t.TempDir(), "app.db")
	if err := os.WriteFile(db, []byte("db"), 0600); err != nil {
		t.Fatal(err)
	}
	capture := newComposedNamespaceCapture(model.Task{})
	probe := capture.before(context.Background(), backupsource.Source{Kind: backupsource.KindSQLite, Path: db})
	capture.after(context.Background(), probe)
	if !capture.available || len(capture.evidence.Operands) != 4 {
		t.Fatal("missing SQLite namespace or sidecars")
	}
	for _, operand := range capture.evidence.Operands {
		if len(operand.FilesystemIDs) != 1 || operand.FilesystemIDs[0] == 0 {
			t.Fatal("missing filesystem identity")
		}
	}
}

func TestComposedNamespaceRemoteRequiresReaderProof(t *testing.T) {
	capture := newComposedNamespaceCapture(model.Task{Node: model.Node{Host: "remote"}})
	source := backupsource.Source{Kind: backupsource.KindFiles, Path: "/source"}
	probe := capture.before(context.Background(), source)
	capture.after(context.Background(), probe)
	if capture.available {
		t.Fatal("remote capture accepted without reader evidence")
	}
	capture = newComposedNamespaceCapture(model.Task{Node: model.Node{Host: "remote"}})
	probe = capture.before(context.Background(), source)
	capture.acceptRemote(&probe, []backupsource.NamespaceOperand{{Kind: backupsource.KindFiles, Path: "/source", FilesystemIDs: []uint64{1, 2}}})
	capture.after(context.Background(), probe)
	if !capture.available || len(capture.evidence.Operands) != 1 {
		t.Fatal("reader evidence rejected")
	}
}
