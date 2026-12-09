package capabilities

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBundledNativeAttestationBindsRealRuntimeBytes(t *testing.T) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Skip("bundled runtime supports linux amd64 and arm64")
	}
	root := t.TempDir()
	file := filepath.Join(root, "tool")
	if err := os.WriteFile(file, []byte("actual installed runtime bytes"), 0o555); err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	manifest, err := buildRuntimeClosureManifest(platform, []string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	attestation, err := json.Marshal(runtimeClosureAttestations{SchemaVersion: 1, Attestations: []runtimeClosureAttestation{{Platform: platform, RuntimeManifestSHA256: SHA256Hex(manifest)}}})
	if err != nil {
		t.Fatal(err)
	}
	attestationDigest := SHA256Hex(attestation)
	if _, err := verifyBundledAttestationPayloads(manifest, attestation, attestationDigest, runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatalf("native evidence: %v", err)
	}
	if _, err := verifyBoundRuntimeClosureAttestationPayloads(manifest, attestation, attestationDigest, runtime.GOOS, runtime.GOARCH); err == nil {
		t.Fatal("signed inbox accepted native-only evidence")
	}
	otherArch := "amd64"
	if runtime.GOARCH == otherArch {
		otherArch = "arm64"
	}
	if _, err := verifyBundledAttestationPayloads(manifest, attestation, attestationDigest, "linux", otherArch); err == nil {
		t.Fatal("accepted evidence for another architecture")
	}
	if _, err := verifyBundledAttestationPayloads(manifest, attestation, SHA256Hex([]byte("different receipt")), runtime.GOOS, runtime.GOARCH); err == nil {
		t.Fatal("accepted evidence not bound by receipt")
	}
	if err := os.Chmod(file, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("altered installed runtime data"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o555); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBundledAttestationPayloads(manifest, attestation, attestationDigest, runtime.GOOS, runtime.GOARCH); err == nil {
		t.Fatal("accepted modified installed runtime")
	}
}

func TestBundledClosureExcludesMutableLockAndWebAssetsButBindsWorkerData(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"/lib/apk/db/lock":            "lock",
		"/lib/apk/db/installed":       "installed packages",
		"/usr/share/nginx/html/sw.js": "web asset",
		"/usr/lib/worker-tool.so":     "worker library",
	}
	for name, contents := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	excluded := bundledRuntimeClosureExcludedPaths()
	for i, path := range excluded {
		excluded[i] = filepath.Join(root, path)
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if platform != "linux/amd64" && platform != "linux/arm64" {
		t.Skip("bundled runtime supports linux amd64 and arm64")
	}
	manifest, err := buildRuntimeClosureManifest(platform, []string{root}, excluded)
	if err != nil {
		t.Fatal(err)
	}
	var decoded runtimeClosureManifest
	if err := json.Unmarshal(manifest, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Files) != 2 || decoded.Files[0].Path != filepath.Join(root, "/lib/apk/db/installed") || decoded.Files[1].Path != filepath.Join(root, "/usr/lib/worker-tool.so") {
		t.Fatalf("unexpected bundled closure files: %+v", decoded.Files)
	}
	attestation, err := json.Marshal(runtimeClosureAttestations{SchemaVersion: 1, Attestations: []runtimeClosureAttestation{{Platform: platform, RuntimeManifestSHA256: SHA256Hex(manifest)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBundledAttestationPayloads(manifest, attestation, SHA256Hex(attestation), runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, "/lib/apk/db/installed")
	if err := os.Chmod(installed, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte(strings.Repeat("x", len(files["/lib/apk/db/installed"]))), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(installed, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBundledAttestationPayloads(manifest, attestation, SHA256Hex(attestation), runtime.GOOS, runtime.GOARCH); err == nil {
		t.Fatal("accepted modified installed package database")
	}
}
