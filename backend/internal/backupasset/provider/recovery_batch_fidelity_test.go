package provider

import (
	"encoding/json"
	"strings"
	"testing"
	"xirang/backend/internal/backupasset"
)

func TestRecoveryBatchWholeDirectoryEvidence(t *testing.T) {
	digest := strings.Repeat("a", 64)
	tree := RsyncCommittedPointRuntimeAccess{manifestEntries: []rsyncTreeManifestEntry{{RelativePath: "one", Kind: rsyncTreeManifestRegular, ContentDigest: digest}, {RelativePath: "sub", Kind: rsyncTreeManifestDirectory}, {RelativePath: "sub/two", Kind: rsyncTreeManifestRegular, ContentDigest: digest}, {RelativePath: "uploads", Kind: rsyncTreeManifestDirectory}, {RelativePath: "uploads/empty", Kind: rsyncTreeManifestDirectory}}}
	meta := tree.OrdinaryFidelity()
	entries := []RestoreEntry{{Type: backupasset.CatalogEntryFile, ExpectedDigest: digest, Fidelity: meta["one"]}, {Type: backupasset.CatalogEntryFile, ExpectedDigest: digest, Fidelity: meta["sub/two"]}}
	if err := tree.BindWholeDirectories(entries[:1], meta); err == nil || entries[0].Fidelity.WholeDirectories != nil {
		t.Fatal("partial file selection got empty directory authority")
	}
	entries[1].ExpectedDigest = strings.Repeat("b", 64)
	if err := tree.BindWholeDirectories(entries, meta); err == nil {
		t.Fatal("changed source accepted")
	}
	entries[1].ExpectedDigest = digest
	if err := tree.BindWholeDirectories(entries, meta); err != nil {
		t.Fatal(err)
	}
	dirs := entries[0].Fidelity.WholeDirectories
	if len(dirs) != 3 || dirs[1].Path != "uploads" || dirs[2].Path != "uploads/empty" || entries[1].Fidelity.WholeDirectories != nil {
		t.Fatal("not all empty branches bound once")
	}
}

func TestRecoveryBatchOrdinaryFidelity(t *testing.T) {
	tree := RsyncCommittedPointRuntimeAccess{manifestEntries: []rsyncTreeManifestEntry{
		{RelativePath: "private", Kind: rsyncTreeManifestDirectory, Mode: 0700, UID: 1000, GID: 1001, ModTimeNS: 99},
		{RelativePath: "private/a", Kind: rsyncTreeManifestRegular, Mode: 0600, UID: 1000, GID: 1001, ModTimeNS: 100, Device: 5, Inode: 1, Nlink: 3},
		{RelativePath: "private/b", Kind: rsyncTreeManifestRegular, Mode: 0600, UID: 1000, GID: 1001, ModTimeNS: 100, Device: 5, Inode: 1, Nlink: 3},
		{RelativePath: "private/c", Kind: rsyncTreeManifestRegular, Mode: 0600, UID: 1000, GID: 1001, ModTimeNS: 100, Device: 5, Inode: 2, Nlink: 2},
	}}
	proof := tree.OrdinaryFidelity()
	a, b, c := proof["private/a"], proof["private/b"], proof["private/c"]
	if a.Parent != proof["private"] || a.Parent.Mode != 0700 || a.UID != 1000 || a.GID != 1001 || a.Mode != 0600 || a.MtimeNS != 100 {
		t.Fatal("file or ancestor metadata lost")
	}
	if a.HardlinkGroup == "" || a.HardlinkGroup != b.HardlinkGroup || c.HardlinkGroup != "" {
		t.Fatal("inter-point link treated as in-point group")
	}
	raw, err := json.Marshal(RestoreEntry{Fidelity: a})
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatal("private path exposed", err)
	}
}
