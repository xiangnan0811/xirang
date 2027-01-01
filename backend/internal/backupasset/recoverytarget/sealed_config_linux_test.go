//go:build linux

package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"xirang/backend/internal/secure"
)

func TestSealedConfigPublicationReceiptAndLaunch(t *testing.T) {
	t.Setenv("DATA_ENCRYPTION_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	f := newFixture(t)
	req := f.publishRequest(t)
	plain := []byte("services: {}\n")
	item := withFidelity(sealedConfigItem(t, "nested/data", plain), 0o600)
	alias := withFidelity(sealedConfigItem(t, "alias", plain), 0o600)
	item.SealedConfig.HardlinkGroup = strings.Repeat("a", 64)
	alias.SealedConfig.HardlinkGroup = item.SealedConfig.HardlinkGroup
	req.Items[2] = item
	req.Items = append(req.Items, alias)
	if err := os.WriteFile(filepath.Join(f.payload, alias.Path), []byte(alias.SealedConfig.Ciphertext), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.payload, item.Path), []byte(item.SealedConfig.Ciphertext), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareConfigPublication(&req); err != nil {
		t.Fatal(err)
	}
	got := serveRequest(t, req)
	if got.Outcome != Published || got.LogicalBytes != item.Size+alias.Size {
		t.Fatalf("receipt did not match frozen transfer inventory: %+v", got)
	}
	data, err := os.ReadFile(filepath.Join(f.parent, req.Name, item.Path))
	if err != nil || !bytes.Equal(data, plain) {
		t.Fatal("published configuration differs from original")
	}
	first, err := os.Stat(filepath.Join(f.parent, req.Name, item.Path))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(filepath.Join(f.parent, req.Name, alias.Path))
	if err != nil || !os.SameFile(first, second) {
		t.Fatal("decrypted hard link was not restored")
	}
	launch, err := PrepareConfigLaunch(req.Items)
	digest := sha256.Sum256(data)
	if err != nil || launch[2].SHA256 != hex.EncodeToString(digest[:]) || launch[2].Size != uint64(len(data)) {
		t.Fatal("launch manifest differs from published file")
	}
}

func TestApplyConfigsAuthenticatesPrivateFile(t *testing.T) {
	root := t.TempDir()
	ciphertext := []byte("authenticated sealed bytes")
	filename := filepath.Join(root, "config")
	if err := os.WriteFile(filename, ciphertext, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(ciphertext)
	item := Item{Path: "config", Type: "regular", Size: uint64(len(ciphertext)), SHA256: hex.EncodeToString(digest[:])}
	items := []Item{{Path: "", Type: "directory"}, item}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Errorf("close directory: %v", err)
		}
	}()
	collector := treeCollector{items: map[string]Item{"": items[0], "config": item}, observed: make(map[string]unix.Stat_t), sync: unix.Fsync, buffer: make([]byte, 64<<10), dirBuffer: make([]byte, 8192), failure: SourceDrift}
	if !collector.walk(fd, "") || !collector.revalidate(fd) {
		t.Fatal("initial inventory rejected")
	}
	plaintext := []byte("restored configuration")
	req := Request{Operation: "publish", Items: items, Configs: []ConfigPublication{{Path: "config", Content: plaintext}}}
	if got := collector.applyConfigs(fd, req); got != "" {
		t.Fatalf("replacement failed: %s", got)
	}
	actual, err := os.ReadFile(filename)
	if err != nil || !bytes.Equal(actual, plaintext) || !collector.revalidate(fd) {
		t.Fatal("replacement not persisted and revalidated")
	}
	if collector.logicalBytes != uint64(len(plaintext)) {
		t.Fatal("logical bytes do not describe published contents")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filename); err != nil {
		t.Fatal(err)
	}
	if got := collector.applyConfigs(fd, req); got != SourceDrift {
		t.Fatalf("accepted replaced symlink: %s", got)
	}
}
