package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"
)

func TestPrivateRuntimeRootRejectsSymlinkSpecialAndForbiddenPaths(t *testing.T) {
	service := &Service{db: newRepositoryTestDB(t)}
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(base, "regular")
	if err := os.WriteFile(regular, []byte("not-a-root"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, candidate := range map[string]string{
		"relative":           "derived",
		"unclean":            base + "/x/../derived",
		"filesystem root":    string(filepath.Separator),
		"forbidden ancestor": "/data/private-derived",
		"symlink component":  filepath.Join(link, "derived"),
		"regular file":       regular,
	} {
		t.Run(name, func(t *testing.T) {
			if err := service.ValidatePrivateRuntimeRoot(context.Background(), candidate); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
				t.Fatalf("ValidatePrivateRuntimeRoot(%q)=%v", candidate, err)
			}
		})
	}
}

func TestPrivateRuntimeRootAcceptsDedicatedNonexistentDirectory(t *testing.T) {
	service := &Service{db: newRepositoryTestDB(t)}
	candidate := filepath.Join(t.TempDir(), "asset-runtime", "derived")
	if err := service.ValidatePrivateRuntimeRoot(context.Background(), candidate); err != nil {
		t.Fatalf("safe private runtime root rejected: %v", err)
	}
}

func TestReservedRuntimeSourceUsesEachSourceNode(t *testing.T) {
	db := newRepositoryTestDB(t)
	service := &Service{db: db}
	base := t.TempDir()
	candidate := filepath.Join(base, "private", "derived")
	local, remote := model.Node{Name: "local", BackupDir: "local"}, model.Node{Name: "remote", Host: "remote.example", BackupDir: "remote"}
	for _, node := range []*model.Node{&local, &remote} {
		if err := db.Create(node).Error; err != nil {
			t.Fatal(err)
		}
	}
	config := func(id uint) string {
		return fmt.Sprintf(`{"version":2,"sources":[{"id":"app","kind":"files","path":%q,"output":"data","node_id":%d}]}`, base, id)
	}
	task := model.Task{Name: "composed", NodeID: remote.ID, ExecutorType: "composed", BackupSourcesJSON: config(local.ID)}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
		t.Fatalf("missed local overlap: %v", err)
	}
	if err := db.Model(&task).Updates(map[string]any{"node_id": local.ID, "backup_sources_json": config(remote.ID)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); err != nil {
		t.Fatalf("remote source treated as local: %v", err)
	}
}

func TestReservedRuntimeSourceProofChecksComposedAndSymlinkSources(t *testing.T) {
	db := newRepositoryTestDB(t)
	service := &Service{db: db}
	base := t.TempDir()
	parent := filepath.Join(base, "private")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(parent, "derived")
	node := model.Node{Name: "local", BackupDir: "local"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	json := `{"version":1,"sources":[{"id":"a","kind":"files","path":"` + base + `","output":"files"}]}`
	task := model.Task{Name: "composed", NodeID: node.ID, ExecutorType: "composed", BackupSourcesJSON: json}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
		t.Fatalf("composed ancestor accepted: %v", err)
	}
	sqliteSources := `{"version":1,"sources":[{"id":"db","kind":"sqlite","path":"` + filepath.Join(candidate, "db.sqlite") + `","output":"db.sqlite"}]}`
	if err := db.Model(&task).Update("backup_sources_json", sqliteSources).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
		t.Fatalf("composed SQLite descendant accepted: %v", err)
	}
	if err := db.Delete(&task).Error; err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Mkdir(filepath.Join(base, "sibling"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Task{Name: "sibling", NodeID: node.ID, RsyncSource: filepath.Join(base, "sibling")}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); err != nil {
		t.Fatalf("disjoint sibling rejected: %v", err)
	}
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(workingDirectory, link)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Task{Name: "alias", NodeID: node.ID, RsyncSource: relative}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
		t.Fatalf("symlink ancestor accepted: %v", err)
	}
}

func TestReservedRuntimeSourceProofFindsNestedBindAlias(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(base, "private", "derived")
	mounts := []runtimeMount{
		{device: "1:1", root: "/", point: "/"},
		{device: "1:1", root: candidate, point: filepath.Join(source, "nested")},
	}
	if err := proveRuntimeSourceSeparation(context.Background(), candidate, source, mounts); err == nil {
		t.Fatal("nested bind alias accepted")
	}
}

func TestPrivateRuntimeReservationsProtectAbsentRootsThroughBindAliases(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	alias := filepath.Join(base, "alias")
	for _, dir := range []string{data, alias} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	derived := filepath.Join(data, ".xirang-asset-runtime", "derived")
	export := filepath.Join(data, ".xirang-asset-runtime", "export")
	roots := []string{derived, export}
	mounts := []runtimeMount{
		{device: "1:1", root: "/", point: "/"},
		{device: "1:1", root: data, point: alias},
	}
	for _, test := range []struct {
		name       string
		candidate  string
		authorized string
		reject     bool
	}{
		{"matching role", derived, derived, false},
		{"other matching role", export, export, false},
		{"wrong role", derived, export, true},
		{"content cache", derived, "", true},
		{"bind alias of absent derived", filepath.Join(alias, ".xirang-asset-runtime", "derived"), "", true},
		{"bind alias of absent export child", filepath.Join(alias, ".xirang-asset-runtime", "export", "nested"), "", true},
		{"disjoint sibling", filepath.Join(base, "other"), "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := provePrivateRuntimeReservations(context.Background(), test.candidate, test.authorized, roots, mounts)
			if (err != nil) != test.reject {
				t.Fatalf("reservation proof error=%v, reject=%t", err, test.reject)
			}
		})
	}
}

func TestRuntimeMountInfoParsesNamespaceBindMounts(t *testing.T) {
	const input = "21 1 8:1 / / rw - ext4 /dev/example rw\n" +
		"22 21 0:4 mnt:[4026531840] /run/example/ns/mnt rw - nsfs nsfs rw\n"
	mounts, err := parseRuntimeMounts(strings.NewReader(input))
	if err != nil {
		t.Fatalf("namespace mount rejected: %v", err)
	}
	device, root, err := runtimeBackingPath("/run/example/ns/mnt", mounts)
	if err != nil || device != "0:4" || root != "/mnt:[4026531840]" {
		t.Fatalf("namespace identity device=%q root=%q err=%v", device, root, err)
	}
	for _, invalid := range []string{
		"22 21 0:4 mnt:[4026531840] /run/example/ns/mnt rw - ext4 /dev/example rw\n",
		"22 21 0:4 not-an-identity /run/example/ns/mnt rw - nsfs nsfs rw\n",
		"22 21 0:4 mnt:[x] /run/example/ns/mnt rw - nsfs nsfs rw\n",
	} {
		if _, err := parseRuntimeMounts(strings.NewReader(invalid)); err == nil {
			t.Fatalf("invalid relative mount root accepted: %q", invalid)
		}
	}
}

func TestReservedRuntimeSourcesClassifyRemoteRepositories(t *testing.T) {
	db := newRepositoryTestDB(t)
	service := &Service{db: db}
	parent := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(parent, "derived")
	node := model.Node{Name: "remote", Host: "backup.example.invalid", BackupDir: "remote"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{Name: "remote restic", NodeID: node.ID, ExecutorType: "restic", RsyncSource: parent, RsyncTarget: parent,
		ExecutorConfig: `{"repository_password":"FAKE_TEST_PASSWORD"}`}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	repository := model.BackupRepository{ID: strings.Repeat("a", 32), ProviderKind: "restic", DisplayName: "remote", VersionMode: "native", Status: "active", ImmutabilityLevel: "mutable"}
	if err := db.Create(&repository).Error; err != nil {
		t.Fatal(err)
	}
	link := model.TaskRepositoryLink{ID: strings.Repeat("b", 32), TaskID: &task.ID, RepositoryID: repository.ID, PublicationMode: "legacy_mutable", EncryptedLegacyLocator: parent}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}
	document, _, err := bindingFromTask(task, node, make([]byte, provider.IdentitySaltBytes))
	if err != nil {
		t.Fatal(err)
	}
	document.NativeRepositoryID = strings.Repeat("a", 64)
	document.AdapterRevision = "test-reader:v1"
	payload, err := encodeBindingDocument(document)
	if err != nil {
		t.Fatal(err)
	}
	binding := model.RepositoryAccessBinding{ID: strings.Repeat("c", 32), RepositoryID: repository.ID, BindingKind: "restic", EncryptedConfig: payload, Status: bindingStatusActive}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); err != nil {
		t.Fatalf("remote Restic source or repository treated as local: %v", err)
	}
	rsync := model.Task{Name: "remote rsync", NodeID: node.ID, ExecutorType: "rsync", RsyncSource: "/remote/source", RsyncTarget: parent}
	if err := db.Create(&rsync).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.validateReservedRuntimeSources(context.Background(), candidate); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
		t.Fatalf("local Rsync destination overlapping store accepted: %v", err)
	}
}

func TestReservedRuntimeSourceSeparationRejectsInvalidAndOverlappingOperands(t *testing.T) {
	for _, test := range []struct{ root, operand string }{
		{"/tmp/other", "/data"},
		{"/data/.xirang-asset-runtime/derived", "/data"},
		{"/data/.xirang-asset-runtime/export", "remote:backup"},
	} {
		if err := ValidateReservedRuntimeSourceSeparation(context.Background(), test.root, test.operand); !errors.Is(err, ErrUnsafePrivateRuntimeRoot) {
			t.Fatalf("expected sanitized unsafe-root error, got %v", err)
		}
	}
}
