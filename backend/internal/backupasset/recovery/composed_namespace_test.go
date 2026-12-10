package recovery

import (
	"testing"

	"xirang/backend/internal/backupsource"
)

func TestComposedNamespaceOverlap(t *testing.T) {
	evidence := backupsource.NamespaceEvidence{Operands: []backupsource.NamespaceOperand{
		{Kind: backupsource.KindFiles, Path: "/srv/source", FilesystemIDs: []uint64{11, 22}},
		{Kind: backupsource.KindSQLite, Path: "/srv/database.db-wal", FilesystemIDs: []uint64{33}},
	}}
	for _, tc := range []struct {
		name, path string
		fsid       uint64
		blocked    bool
	}{
		{"disjoint mounts", "/srv/restore", 44, false},
		{"equal path", "/srv/source", 44, false},
		{"ancestor", "/srv", 44, false},
		{"descendant", "/srv/source/restore", 44, false},
		{"shared mount alias", "/elsewhere/restore", 11, true},
		{"nested mount", "/elsewhere/restore", 22, true},
		{"sqlite sidecar filesystem", "/elsewhere/restore", 33, true},
		{"missing filesystem", "/elsewhere/restore", 0, true},
		{"unclean target", "/srv/../elsewhere", 44, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := composedNamespaceOverlaps(evidence, tc.path, tc.fsid); got != tc.blocked {
				t.Fatalf("blocked=%v want %v", got, tc.blocked)
			}
		})
	}
	if !composedNamespaceOverlaps(backupsource.NamespaceEvidence{}, "/safe", 44) {
		t.Fatal("missing evidence accepted")
	}
	if !composedNamespaceOverlaps(backupsource.NamespaceEvidence{Operands: []backupsource.NamespaceOperand{
		{Kind: backupsource.KindFiles, Path: "/source", FilesystemIDs: []uint64{0}},
	}}, "/safe", 44) {
		t.Fatal("zero source filesystem accepted")
	}
	if composedNamespaceOverlaps(backupsource.NamespaceEvidence{Operands: []backupsource.NamespaceOperand{}}, "/safe", 44) {
		t.Fatal("logical-only source rejected")
	}
}
