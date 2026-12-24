//go:build linux

package capabilities

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func definitionFixtureCVD(name string, version int, when time.Time, body string) []byte {
	header := fmt.Sprintf("ClamAV-VDB:%s:%d:1:90:md5:signature:fixture:%d", when.UTC().Format("02 Jan 2006 15-04 -0700"), version, when.Unix())
	info := fmt.Sprintf("ClamAV-VDB:%s:%d:1:90:X:X:fixture:%d\n%s", when.UTC().Format("02 Jan 2006 15-04 -0700"), version, when.Unix(), body)
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: strings.TrimSuffix(name, ".cvd") + ".info", Mode: 0o644, Size: int64(len(info))}); err != nil {
		panic(err)
	}
	if _, err := tw.Write([]byte(info)); err != nil {
		panic(err)
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	if err := gz.Close(); err != nil {
		panic(err)
	}
	return append([]byte(header+strings.Repeat(" ", 512-len(header))), archive.Bytes()...)
}

func definitionFixtureSource(t *testing.T, root string, daily int, dailyTime time.Time, body string) string {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprintf("source-%d-%s", daily, body))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	for _, name := range definitionNames {
		version, at, content := 1, old, name
		if name == "daily.cvd" {
			version, at, content = daily, dailyTime, body
		}
		if err := os.WriteFile(filepath.Join(dir, name), definitionFixtureCVD(name, version, at, content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func definitionFixtureStore(t *testing.T, now time.Time) (definitionStore, string) {
	t.Helper()
	root := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	bundles := filepath.Join(root, "bundles")
	if err := os.Mkdir(bundles, 0o755); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, root, 1, now.Add(-8*24*time.Hour), "seed")
	stage := filepath.Join(bundles, "seed-temp")
	for _, dir := range []string{stage, filepath.Join(stage, "clamav"), filepath.Join(stage, "toolchain")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var files []StoredBundleFile
	for _, name := range definitionNames {
		file, err := copyBundledFile(filepath.Join(source, name), filepath.Join(stage, "clamav", name), "clamav/"+name)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	attestation := []byte("immutable seed attestation")
	if err := os.WriteFile(filepath.Join(stage, filepath.FromSlash(ToolchainAttestationsBundlePath)), attestation, 0o444); err != nil {
		t.Fatal(err)
	}
	files = append(files, StoredBundleFile{Path: ToolchainAttestationsBundlePath, Mode: 0o444, Size: int64(len(attestation)), SHA256: SHA256Hex(attestation)})
	digest, err := bundledTarDigest(stage, files)
	if err != nil {
		t.Fatal(err)
	}
	receipt := StoredBundleReceipt{SchemaVersion: 1, ManifestSchemaVersion: 1, Capabilities: bundledCapabilityMetadata(), Files: files, BundleSHA256: digest}
	receipt.BundleFingerprint, err = StoredBundleFingerprint(receipt)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := EncodeStoredBundleReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, StoredBundleReceiptPath), payload, 0o444); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(stage, "clamav"), filepath.Join(stage, "toolchain"), stage} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(stage, filepath.Join(bundles, "seed")); err != nil {
		t.Fatal(err)
	}
	pin := filepath.Join(root, "pin")
	if err := os.WriteFile(pin, []byte(receipt.BundleFingerprint+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	store := definitionStore{root: root, pin: pin, owner: uint32(os.Geteuid()), now: func() time.Time { return now }, verifySignature: func(path string) error {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o444 {
			return ErrInvalidInvocation
		}
		return nil
	}}
	return store, receipt.BundleFingerprint
}

func TestImageSeedPinResolutionAndCleanup(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	seedDir := filepath.Join(store.root, "bundles", "seed", "clamav")
	other := strings.Repeat("b", 64)
	for _, tc := range []struct{ fingerprint, want string }{
		{seed, seedDir},
		{other, filepath.Join(store.root, "bundles", other, "clamav")},
	} {
		got, err := store.directory(tc.fingerprint)
		if err != nil || got != tc.want {
			t.Fatalf("directory(%q) = %q, %v", tc.fingerprint, got, err)
		}
	}
	if _, _, err := store.inspect(seed, other); err == nil {
		t.Fatal("accepted seed identity different from the pin")
	}
	if err := store.clean(definitionDiskStatus{}, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(seedDir); err != nil {
		t.Fatalf("cleanup removed seed: %v", err)
	}
	if err := os.Chmod(store.pin, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{seed, seed + "\n\n", strings.ToUpper(seed) + "\n", seed + "\r\n"} {
		if err := os.WriteFile(store.pin, []byte(payload), 0o444); err != nil {
			t.Fatal(err)
		}
		if _, err := store.directory(other); err == nil {
			t.Fatalf("accepted malformed pin %q", payload)
		}
	}
	if err := os.WriteFile(store.pin, []byte(seed+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store.pin, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := store.directory(seed); err == nil {
		t.Fatal("accepted writable pin")
	}
	if err := os.Remove(store.pin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.directory(seed); err == nil {
		t.Fatal("accepted missing pin")
	}
	if err := os.Symlink(filepath.Join(store.root, "bundles", "seed", StoredBundleReceiptPath), store.pin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.directory(seed); err == nil {
		t.Fatal("accepted symlink pin")
	}
}

func TestDefinitionFreshSeedUnchangedDoesNotStage(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	store.now = func() time.Time { return now.Add(-2 * 24 * time.Hour) }
	if _, err := store.initialize(seed, func(DefinitionSet) error { return nil }); err != nil {
		t.Fatal(err)
	}
	store.verifySignature = func(string) error {
		t.Fatal("unchanged seed verified again")
		return nil
	}
	source := filepath.Join(store.root, "source-1-seed")
	status, err := store.stage(source, seed, func(DefinitionSet) error {
		t.Fatal("unchanged seed trial scan")
		return nil
	})
	if err != nil || status.Active.Fingerprint != seed || status.Candidate.Fingerprint != "" {
		t.Fatalf("unchanged seed: %+v %v", status, err)
	}
}

func TestDefinitionFreshBoundaries(t *testing.T) {
	built := time.Date(2026, 12, 11, 6, 28, 4, 0, time.UTC)
	set := DefinitionSet{Fingerprint: strings.Repeat("a", 64), DailyVersion: 10, BuiltAt: built}
	for _, tc := range []struct {
		now   time.Time
		fresh bool
	}{{built.Add(-time.Second), false}, {built, true}, {built.Add(7*24*time.Hour - time.Nanosecond), true}, {built.Add(7 * 24 * time.Hour), false}} {
		if got := set.Fresh(tc.now); got != tc.fresh {
			t.Fatalf("Fresh(%v) = %v", tc.now, got)
		}
	}
}

func TestDefinitionStoreConfirmReplayAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	verify := func(DefinitionSet) error { return nil }
	status, err := store.initialize(seed, verify)
	if err != nil || status.Active.Fingerprint != seed || status.Active.Fresh(now) {
		t.Fatalf("old seed: %+v %v", status, err)
	}
	if _, err := os.Stat(filepath.Join(store.root, definitionStatusName)); !os.IsNotExist(err) {
		t.Fatalf("unchanged seed initialization wrote status: %v", err)
	}
	first := definitionFixtureSource(t, store.root, 2, now.Add(-24*time.Hour), "first")
	status, err = store.stage(first, seed, verify)
	if err != nil || status.Active.Fingerprint != seed || status.Candidate.DailyVersion != 2 {
		t.Fatalf("stage first: %+v %v", status, err)
	}
	firstSet := status.Candidate
	other := definitionFixtureSource(t, store.root, 4, now.Add(-time.Minute), "pending")
	status, err = store.stage(other, seed, verify)
	if err != nil || !sameDefinition(status.Candidate, firstSet) {
		t.Fatalf("changed published candidate: %+v %v", status, err)
	}
	status, err = store.confirm(firstSet.Fingerprint)
	if err != nil || !sameDefinition(status.Active, firstSet) || status.Previous.Fingerprint != seed {
		t.Fatalf("confirm first: %+v %v", status, err)
	}
	second := definitionFixtureSource(t, store.root, 3, now.Add(-time.Hour), "second")
	status, err = store.stage(second, seed, verify)
	if err != nil || status.Candidate.DailyVersion != 3 {
		t.Fatalf("stage second: %+v %v", status, err)
	}
	secondSet := status.Candidate
	status, err = store.confirm(secondSet.Fingerprint)
	if err != nil || !sameDefinition(status.Previous, firstSet) {
		t.Fatalf("confirm second: %+v %v", status, err)
	}
	if _, err = store.stage(first, seed, verify); err == nil {
		t.Fatal("accepted older signed generation")
	}
	replay := definitionFixtureSource(t, store.root, 3, now.Add(-time.Hour), "different")
	if _, err = store.stage(replay, seed, verify); err == nil {
		t.Fatal("accepted same version with different bytes")
	}
	path := filepath.Join(store.bundle(secondSet.Fingerprint), "clamav", "daily.cvd")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("damaged"), 0o444); err != nil {
		t.Fatal(err)
	}
	status, err = store.initialize(seed, verify)
	if err != nil || !sameDefinition(status.Candidate, firstSet) || !sameDefinition(status.Active, secondSet) {
		t.Fatalf("recover previous: %+v %v", status, err)
	}
	status, err = store.confirm(firstSet.Fingerprint)
	if err != nil || !sameDefinition(status.Active, firstSet) {
		t.Fatalf("confirm rollback: %+v %v", status, err)
	}
}

func TestDefinitionStoreRejectsSymlinkAndRecoversWithoutRollback(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	verify := func(DefinitionSet) error { return nil }
	if _, err := store.initialize(seed, verify); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "link")
	path := filepath.Join(source, "daily.cvd")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(source, "main.cvd"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.stage(source, seed, verify); err == nil {
		t.Fatal("accepted symlink database")
	}
	valid := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "valid")
	status, err := store.stage(valid, seed, verify)
	if err != nil {
		t.Fatal(err)
	}
	active := status.Candidate
	if _, err = store.confirm(active.Fingerprint); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(store.bundle(active.Fingerprint), "clamav", "daily.cvd")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("damaged"), 0o444); err != nil {
		t.Fatal(err)
	}
	status, err = store.initialize(seed, verify)
	if err != nil || status.Active.Fingerprint != active.Fingerprint || status.Candidate.Fingerprint != "" || !status.ActiveInvalid || status.Failure != "active_invalid" {
		t.Fatalf("unusable active recovery: %+v %v", status, err)
	}
	newer := definitionFixtureSource(t, store.root, 3, now.Add(-time.Minute), "newer")
	status, err = store.stage(newer, seed, verify)
	if err != nil || status.Candidate.DailyVersion != 3 {
		t.Fatalf("refresh after damage: %+v %v", status, err)
	}
}

func TestDefinitionStoreRejectsUnverifiedCandidate(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store, seed := definitionFixtureStore(t, now)
	if _, err := store.initialize(seed, func(DefinitionSet) error { return nil }); err != nil {
		t.Fatal(err)
	}
	source := definitionFixtureSource(t, store.root, 2, now.Add(-time.Hour), "reject")
	if _, err := store.stage(source, seed, func(DefinitionSet) error { return ErrInvalidInvocation }); err == nil {
		t.Fatal("accepted failed trial scan")
	}
	status, err := store.read()
	if err != nil || status.Active.Fingerprint != seed || status.Candidate.Fingerprint != "" {
		t.Fatalf("failed scan changed status: %+v %v", status, err)
	}
}
