package recovery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

func TestComposedRecoveryShapeRequiresSelectedSafeReferents(t *testing.T) {
	point := strings.Repeat("a", 32)
	ref := func(char string) backupasset.AssetRef {
		return backupasset.AssetRef{RecoveryPointID: point, EntryID: strings.Repeat(char, 64)}
	}
	entries := []provider.RsyncComposedEntry{
		{AssetRef: ref("1"), RelativePath: "tree", SourceRoot: "tree", Type: backupasset.CatalogEntryDirectory},
		{AssetRef: ref("2"), RelativePath: "tree/empty", SourceRoot: "tree", Type: backupasset.CatalogEntryDirectory},
		{AssetRef: ref("3"), RelativePath: "tree/zero", SourceRoot: "tree", Type: backupasset.CatalogEntryFile, ContentDigest: strings.Repeat("a", 64)},
		{AssetRef: ref("4"), RelativePath: "tree/link", SourceRoot: "tree", Type: backupasset.CatalogEntrySymlink, LinkTarget: "empty"},
	}
	refs := []backupasset.AssetRef{ref("1"), ref("2"), ref("3"), ref("4")}
	facts, err := ValidateComposedRecoveryEntries(entries, refs)
	if err != nil || len(facts) != len(entries) || facts[1].DisplayClass != RecoveryDisplayClassDirectory ||
		facts[2].DisplayClass != RecoveryDisplayClassRegular || facts[2].Bytes != 0 ||
		facts[3].ContentDigest != recoveryStructuralIdentityDigest(TargetEntrySymlink, "empty") {
		t.Fatalf("valid shape: facts=%v err=%v", facts, err)
	}
	for _, tc := range []struct {
		name string
		edit func([]provider.RsyncComposedEntry) []provider.RsyncComposedEntry
	}{
		{"missing referent", func(in []provider.RsyncComposedEntry) []provider.RsyncComposedEntry {
			in[3].LinkTarget = "missing"
			return in
		}},
		{"escape", func(in []provider.RsyncComposedEntry) []provider.RsyncComposedEntry {
			in[3].LinkTarget = "../other"
			return in
		}},
		{"absolute", func(in []provider.RsyncComposedEntry) []provider.RsyncComposedEntry {
			in[3].LinkTarget = "/tree/empty"
			return in
		}},
		{"link component before parent", func(in []provider.RsyncComposedEntry) []provider.RsyncComposedEntry {
			in[2].Type = backupasset.CatalogEntrySymlink
			in[2].ContentDigest = ""
			in[2].LinkTarget = "empty"
			in[3].LinkTarget = "zero/../empty"
			return in
		}},
		{"special", func(in []provider.RsyncComposedEntry) []provider.RsyncComposedEntry {
			in[2].Type = backupasset.CatalogEntrySpecial
			return in
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := tc.edit(append([]provider.RsyncComposedEntry(nil), entries...))
			if _, err := ValidateComposedRecoveryEntries(candidate, refs); err == nil {
				t.Fatal("unsafe shape accepted")
			}
		})
	}
}

func TestComposedRecoveryLinkRequiresTraversableComponents(t *testing.T) {
	point := strings.Repeat("a", 32)
	ref := func(char string) backupasset.AssetRef {
		return backupasset.AssetRef{RecoveryPointID: point, EntryID: strings.Repeat(char, 64)}
	}
	file := func(char, name string) provider.RsyncComposedEntry {
		return provider.RsyncComposedEntry{AssetRef: ref(char), RelativePath: name, SourceRoot: "tree", Type: backupasset.CatalogEntryFile, ContentDigest: strings.Repeat("a", 64)}
	}
	for _, tc := range []struct {
		name    string
		target  string
		extra   []provider.RsyncComposedEntry
		wantErr bool
	}{
		{name: "direct file", target: "payload"},
		{name: "absent intermediate", target: "scratch/../payload", wantErr: true},
		{name: "file intermediate", target: "scratch/../payload", extra: []provider.RsyncComposedEntry{file("3", "tree/scratch")}, wantErr: true},
		{name: "selected directory intermediate", target: "scratch/../payload", extra: []provider.RsyncComposedEntry{{AssetRef: ref("3"), RelativePath: "tree/scratch", SourceRoot: "tree", Type: backupasset.CatalogEntryDirectory}}},
		{name: "implicit directory intermediate", target: "scratch/../payload", extra: []provider.RsyncComposedEntry{file("3", "tree/scratch/child")}},
		{name: "conflicting implicit parent", target: "scratch/../payload", extra: []provider.RsyncComposedEntry{file("3", "tree/scratch"), file("4", "tree/scratch/child")}, wantErr: true},
		{name: "file followed by slash", target: "payload/", wantErr: true},
		{name: "file followed by dot", target: "payload/.", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := []provider.RsyncComposedEntry{
				file("1", "tree/payload"),
				{AssetRef: ref("2"), RelativePath: "tree/link", SourceRoot: "tree", Type: backupasset.CatalogEntrySymlink, LinkTarget: tc.target},
			}
			entries = append(entries, tc.extra...)
			refs := make([]backupasset.AssetRef, len(entries))
			for i := range entries {
				refs[i] = entries[i].AssetRef
			}
			_, err := ValidateComposedRecoveryEntries(entries, refs)
			if tc.wantErr && !errors.Is(err, ErrRecoverySourceChanged) || !tc.wantErr && err != nil {
				t.Fatalf("ValidateComposedRecoveryEntries error = %v, want error = %v", err, tc.wantErr)
			}
		})
	}
}

func TestComposedRecoveryDirectLinkChains(t *testing.T) {
	point := strings.Repeat("a", 32)
	entry := func(id int, name string, kind backupasset.CatalogEntryType, target string) provider.RsyncComposedEntry {
		value := provider.RsyncComposedEntry{
			AssetRef:     backupasset.AssetRef{RecoveryPointID: point, EntryID: fmt.Sprintf("%064x", id)},
			RelativePath: name, SourceRoot: "tree", Type: kind, LinkTarget: target,
		}
		if kind == backupasset.CatalogEntryFile {
			value.ContentDigest = strings.Repeat("a", 64)
		}
		return value
	}
	file := entry(1, "tree/payload", backupasset.CatalogEntryFile, "")
	dir := entry(2, "tree/dir", backupasset.CatalogEntryDirectory, "")
	link := func(id int, name, target string) provider.RsyncComposedEntry {
		return entry(id, name, backupasset.CatalogEntrySymlink, target)
	}
	for _, tc := range []struct {
		name    string
		entries []provider.RsyncComposedEntry
		wantErr bool
	}{
		{name: "chain to file", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "./second"), link(4, "tree/second", "payload"), file}},
		{name: "chain to directory", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "second"), link(4, "tree/second", "dir"), dir}},
		{name: "cycle", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "second"), link(4, "tree/second", "first")}, wantErr: true},
		{name: "self cycle", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "first")}, wantErr: true},
		{name: "missing referent", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "second"), link(4, "tree/second", "missing")}, wantErr: true},
		{name: "escaping referent", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "second"), link(4, "tree/second", "../outside")}, wantErr: true},
		{name: "symlink parent", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "second/../payload"), link(4, "tree/second", "dir"), dir, file}, wantErr: true},
		{name: "different source", entries: []provider.RsyncComposedEntry{link(3, "tree/first", "nested/second"), {AssetRef: backupasset.AssetRef{RecoveryPointID: point, EntryID: fmt.Sprintf("%064x", 4)}, RelativePath: "tree/nested/second", SourceRoot: "tree/nested", Type: backupasset.CatalogEntrySymlink, LinkTarget: "payload"}, {AssetRef: backupasset.AssetRef{RecoveryPointID: point, EntryID: fmt.Sprintf("%064x", 5)}, RelativePath: "tree/nested/payload", SourceRoot: "tree/nested", Type: backupasset.CatalogEntryFile, ContentDigest: strings.Repeat("a", 64)}}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := make([]backupasset.AssetRef, len(tc.entries))
			for i := range tc.entries {
				refs[i] = tc.entries[i].AssetRef
			}
			facts, err := ValidateComposedRecoveryEntries(tc.entries, refs)
			if tc.wantErr && !errors.Is(err, ErrRecoverySourceChanged) || !tc.wantErr && err != nil {
				t.Fatalf("ValidateComposedRecoveryEntries error = %v, want error = %v", err, tc.wantErr)
			}
			if err == nil && (facts[0].Bytes != 0 || facts[0].ContentDigest != recoveryStructuralIdentityDigest(TargetEntrySymlink, tc.entries[0].LinkTarget)) {
				t.Fatalf("link evidence = %+v", facts[0])
			}
		})
	}
}

func TestComposedRecoveryLinkDepthLimit(t *testing.T) {
	for _, count := range []int{40, 41} {
		t.Run(fmt.Sprintf("%d links", count), func(t *testing.T) {
			point := strings.Repeat("a", 32)
			entries := make([]provider.RsyncComposedEntry, 0, count+1)
			refs := make([]backupasset.AssetRef, 0, count+1)
			for i := 0; i <= count; i++ {
				ref := backupasset.AssetRef{RecoveryPointID: point, EntryID: fmt.Sprintf("%064x", i+1)}
				item := provider.RsyncComposedEntry{AssetRef: ref, RelativePath: fmt.Sprintf("tree/item%d", i), SourceRoot: "tree"}
				if i < count {
					item.Type = backupasset.CatalogEntrySymlink
					item.LinkTarget = fmt.Sprintf("item%d", i+1)
				} else {
					item.Type = backupasset.CatalogEntryFile
					item.ContentDigest = strings.Repeat("a", 64)
				}
				entries, refs = append(entries, item), append(refs, ref)
			}
			_, err := ValidateComposedRecoveryEntries(entries, refs)
			if count == 40 && err != nil || count == 41 && !errors.Is(err, ErrRecoverySourceChanged) {
				t.Fatalf("ValidateComposedRecoveryEntries error = %v", err)
			}
		})
	}
}

func TestComposedExecutionOrderLeavesCanonicalRowsUntouched(t *testing.T) {
	rows := []executeOperationRow{
		{operation: RecoveryOperation{DisplayClass: RecoveryDisplayClassLink, TargetRelativeLocator: "root/link"}},
		{operation: RecoveryOperation{DisplayClass: RecoveryDisplayClassDirectory, TargetRelativeLocator: "root/deep"}},
		{operation: RecoveryOperation{DisplayClass: RecoveryDisplayClassRegular, TargetRelativeLocator: "root/file"}},
		{operation: RecoveryOperation{DisplayClass: RecoveryDisplayClassDirectory, TargetRelativeLocator: "root"}},
	}
	got := composedExecutionOrdinals(rows)
	want := []int{3, 1, 2, 0}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("execution order = %v, want %v", got, want)
		}
	}
	if rows[0].operation.DisplayClass != RecoveryDisplayClassLink {
		t.Fatal("canonical operation rows were reordered")
	}
}

func TestComposedSelectionIncludesEmptyDirectoriesAndCountsThem(t *testing.T) {
	fixture := seedRecoverySourceFixture(t, backupasset.PointNativeSnapshot)
	if err := fixture.db.Model(&model.BackupRepository{}).Where("id = ?", fixture.repositoryID).
		Update("provider_kind", string(backupasset.ProviderRsync)).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Model(&model.RecoveryPoint{}).Where("id = ?", fixture.recoveryPointID).
		Update("composed_source", true).Error; err != nil {
		t.Fatal(err)
	}
	emptyID := strings.Repeat("7", 64)
	if err := fixture.db.Create(&model.CatalogEntry{
		GenerationID: fixture.catalogGenerationID, RecoveryPointID: fixture.recoveryPointID,
		EntryID: emptyID, ParentEntryID: &fixture.nestedDirectoryRef.EntryID,
		NormalizedPath: "/sub/empty", Name: "empty", EntryType: string(backupasset.CatalogEntryDirectory),
	}).Error; err != nil {
		t.Fatal(err)
	}
	validator, err := NewSourceValidator(fixture.db)
	if err != nil {
		t.Fatal(err)
	}
	request := SourceSelectionRequest{RepositoryID: fixture.repositoryID, RecoveryPointID: fixture.recoveryPointID,
		CatalogGenerationID: fixture.catalogGenerationID, AssetRefs: []backupasset.AssetRef{fixture.directoryRef},
		TargetMode: TargetModeIsolated, MaxItems: 5}
	selection, err := validator.FreezeSelection(context.Background(), request)
	if err != nil || len(selection.AssetRefs) != 5 {
		t.Fatalf("composed selection = %v, err = %v", selection.AssetRefs, err)
	}
	found := false
	for _, item := range selection.AssetRefs {
		found = found || item.EntryID == emptyID
	}
	if !found {
		t.Fatal("empty directory was not frozen")
	}
	request.MaxItems = 4
	if _, err := validator.FreezeSelection(context.Background(), request); !errors.Is(err, ErrExactSelectionLimit) {
		t.Fatalf("directory count limit error = %v", err)
	}
	request.TargetMode, request.MaxItems = TargetModeInPlace, 5
	selection, err = validator.FreezeSelection(context.Background(), request)
	if err != nil || len(selection.AssetRefs) != len(fixture.fileRefs) {
		t.Fatalf("in-place selection = %v, err = %v", selection.AssetRefs, err)
	}
}
