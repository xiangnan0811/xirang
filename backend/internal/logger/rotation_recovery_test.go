package logger

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRotationQuarantinesIncompleteRecordOnRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xirang.log")
	incomplete := []byte("{\"n\":1}\n{\"n\":")
	if err := os.WriteFile(path, incomplete, 0640); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	w := newRotatingWriter(path, io.Discard, &warnings, 128)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":2}\n"))
	archive := path + ".core-rotation.00000000000000000001"
	if got, err := os.ReadFile(archive); err != nil || !bytes.Equal(got, incomplete) {
		t.Fatalf("interrupted record was not preserved: %q, %v, warnings %s", got, err, warnings.String())
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "{\"n\":2}\n" {
		t.Fatalf("new record not isolated: %q, %v", got, err)
	}
}

func TestRotationRecoversInterruptedSuccessorAndPreservesMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xirang.log")
	archive := path + ".core-rotation.00000000000000000001"
	if err := os.WriteFile(archive, []byte("{\"n\":1}\n"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(archive, 0640); err != nil {
		t.Fatal(err)
	}
	stage := path + ".core-rotation.pending"
	if err := os.WriteFile(stage, nil, 0000); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	w := newRotatingWriter(path, io.Discard, &warnings, 128)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":2}\n"))
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("recovered successor: %v, %v; warnings %s", info, err, warnings.String())
	}
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Fatalf("stage remains: %v", err)
	}
	if data, err := os.ReadFile(archive); err != nil || string(data) != "{\"n\":1}\n" {
		t.Fatalf("archive changed: %q, %v", data, err)
	}
}

func TestRotationRecoversAfterCleanOperatorReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xirang.log")
	stage := path + ".core-rotation.pending"
	if err := os.WriteFile(path, []byte("{\"partial\":"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, warnings bytes.Buffer
	w := newRotatingWriter(path, &stdout, &warnings, 128)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":1}\n"))
	if got, err := os.ReadFile(stage); err != nil || string(got) != "preserve" {
		t.Fatalf("occupied stage changed: %q, %v", got, err)
	}
	if warnings.Len() == 0 {
		t.Fatal("missing fallback warning")
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	replacement := path + ".replacement"
	if err := os.WriteFile(replacement, []byte("{\"n\":2}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	w.retryAt = time.Time{}
	_, _ = w.Write([]byte("{\"n\":3}\n"))
	if got, err := os.ReadFile(path); err != nil || string(got) != "{\"n\":2}\n{\"n\":3}\n" {
		t.Fatalf("replacement did not recover: %q, %v", got, err)
	}
}
