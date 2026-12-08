package recoveryhelperartifact

import (
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecodeUname(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   Architecture
	}{
		{"x86_64", AMD64},
		{"x86_64\n", AMD64},
		{"aarch64", ARM64},
		{"aarch64\n", ARM64},
	} {
		got, err := DecodeUname(tc.output)
		if err != nil || got != tc.want {
			t.Errorf("DecodeUname(%q) = %v, %v; want %v", tc.output, got, err, tc.want)
		}
	}
	for _, output := range []string{"", "amd64", "arm64", "i686", "x86_64\r\n", " x86_64\n", "aarch64\nextra", strings.Repeat("a", 4096)} {
		if _, err := DecodeUname(output); err == nil {
			t.Errorf("DecodeUname(%q) unexpectedly accepted output", output)
		}
	}
}

func TestOpenSelectsAndStreamsPackagedArtifact(t *testing.T) {
	useArtifactDir(t)
	if err := os.WriteFile(filepath.Join(artifactDir, "amd64"), []byte("abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "arm64"), []byte("arm"), 0o755); err != nil {
		t.Fatal(err)
	}

	artifact, err := Open(AMD64)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = artifact.Close() }()
	if artifact.Size != 3 {
		t.Fatalf("size = %d; want 3", artifact.Size)
	}
	if got := hex.EncodeToString(artifact.SHA256[:]); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("SHA-256 = %s", got)
	}
	contents, err := io.ReadAll(artifact)
	if err != nil || string(contents) != "abc" {
		t.Fatalf("stream = %q, %v; want abc", contents, err)
	}

	arm, err := Open(ARM64)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = arm.Close() }()
	contents, err = io.ReadAll(arm)
	if err != nil || string(contents) != "arm" {
		t.Fatalf("arm stream = %q, %v; want arm", contents, err)
	}
}

func TestOpenRejectsUnavailableOrInvalidArtifact(t *testing.T) {
	useArtifactDir(t)
	if _, err := Open(Architecture(255)); err == nil {
		t.Fatal("unknown architecture was accepted")
	}
	if _, err := Open(AMD64); err == nil {
		t.Fatal("missing artifact was accepted")
	}
	name := filepath.Join(artifactDir, "amd64")
	if err := os.WriteFile(name, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(AMD64); err == nil {
		t.Fatal("empty artifact was accepted")
	}
	if err := os.Truncate(name, MaxSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(AMD64); err == nil {
		t.Fatal("oversized artifact was accepted")
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(name, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(AMD64); err == nil {
		t.Fatal("directory artifact was accepted")
	}
}

func TestOpenBoundsStreamAfterFileGrows(t *testing.T) {
	useArtifactDir(t)
	name := filepath.Join(artifactDir, "amd64")
	if err := os.WriteFile(name, []byte("abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	artifact, err := Open(AMD64)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = artifact.Close() }()
	file, err := os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("unhashed"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(artifact)
	if err != nil || string(contents) != "abc" {
		t.Fatalf("stream after growth = %q, %v; want abc", contents, err)
	}
}

func useArtifactDir(t *testing.T) {
	t.Helper()
	previous := artifactDir
	artifactDir = t.TempDir()
	t.Cleanup(func() { artifactDir = previous })
}
