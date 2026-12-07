package logger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func closeRotating(w *rotatingWriter) {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
}

func TestRotationRetainsWholeRecordsAndProtectsOtherNames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "xirang.log")
	other := path + ".1"
	if err := os.WriteFile(other, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	link := path + ".core-rotation.00000000000000000099"
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	var stdout, warnings bytes.Buffer
	w := newRotatingWriter(path, &stdout, &warnings, 50)
	defer closeRotating(w)
	for i := range 30 {
		_, _ = fmt.Fprintf(w, "{\"n\":%d}\n", i)
	}
	archives, _, err := w.archives()
	if err != nil || len(archives) != 2 {
		t.Fatalf("archives = %v, %v", archives, err)
	}
	if archives[0].name <= filepath.Base(link) {
		t.Fatalf("counter did not advance past reserved symlink: %s", archives[0].name)
	}
	var numbers []int
	for _, name := range []string{filepath.Join(dir, archives[0].name), filepath.Join(dir, archives[1].name), path} {
		data, err := os.ReadFile(name)
		if err != nil || len(data) > 50 {
			t.Fatalf("file %s: length %d, error %v", name, len(data), err)
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			var record struct {
				N int `json:"n"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				t.Fatalf("incomplete JSON: %q: %v", scanner.Text(), err)
			}
			numbers = append(numbers, record.N)
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if len(numbers) == 0 || numbers[len(numbers)-1] != 29 {
		t.Fatalf("missing latest records: %v", numbers)
	}
	for i := 1; i < len(numbers); i++ {
		if numbers[i] != numbers[i-1]+1 {
			t.Fatalf("records out of sequence: %v", numbers)
		}
	}
	if got, _ := os.ReadFile(other); string(got) != "external" {
		t.Fatalf("external file changed: %q", got)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink changed: %v, %v", info, err)
	}
	if warnings.Len() != 0 {
		t.Fatalf("unexpected warnings: %s", warnings.String())
	}
	if bytes.Count(stdout.Bytes(), []byte("\n")) != 30 {
		t.Fatalf("stdout missing records: %s", stdout.String())
	}
}

func TestRotationExactLimitAndRestartOversize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xirang.log")
	var stdout bytes.Buffer
	w := newRotatingWriter(path, &stdout, io.Discard, rotationLimit)
	exact := []byte("{\"data\":\"" + strings.Repeat("x", int(rotationLimit)-12) + "\"}\n")
	if int64(len(exact)) != rotationLimit {
		t.Fatalf("bad test record length: %d", len(exact))
	}
	_, _ = w.Write(exact)
	if info, err := os.Stat(path); err != nil || info.Size() != rotationLimit {
		t.Fatalf("inclusive limit: %v, %v", info, err)
	}
	_, _ = w.Write(append(exact, '\n'))
	if info, _ := os.Stat(path); info.Size() != rotationLimit {
		t.Fatalf("oversized record changed file: %d", info.Size())
	}
	closeRotating(w)
	if err := os.WriteFile(path, append(exact, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	w = newRotatingWriter(path, io.Discard, io.Discard, rotationLimit)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":1}\n"))
	archives, _, err := w.archives()
	if err != nil || len(archives) != 1 || archives[0].info.Size() != rotationLimit+1 {
		t.Fatalf("oversize archive: %v, %v", archives, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0640 || info.Size() != 8 {
		t.Fatalf("new active file: %v, %v", info, err)
	}
}

func TestRotationRecoversAfterInterruptedLinkAndMissingDirectory(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "logs", "xirang.log")
	var stdout, warnings bytes.Buffer
	w := newRotatingWriter(path, &stdout, &warnings, 30)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":0}\n"))
	if warnings.Len() == 0 || stdout.String() != "{\"n\":0}\n" {
		t.Fatalf("fallback: %q %q", stdout.String(), warnings.String())
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	w.retryAt = time.Time{}
	_, _ = w.Write([]byte("{\"n\":1}\n"))
	closeRotating(w)
	archive := path + ".core-rotation.00000000000000000001"
	if err := os.Link(path, archive); err != nil {
		t.Fatal(err)
	}
	w = newRotatingWriter(path, &stdout, &warnings, 30)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":2}\n"))
	old, err := os.ReadFile(archive)
	if err != nil || string(old) != "{\"n\":1}\n" {
		t.Fatalf("archive changed: %q %v", old, err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "{\"n\":2}\n" {
		t.Fatalf("active file: %q %v", current, err)
	}
}

func TestRotationConcurrentRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xirang.log")
	var stdout bytes.Buffer
	w := newRotatingWriter(path, &stdout, io.Discard, 1024)
	defer closeRotating(w)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 100 {
				_, _ = fmt.Fprintf(w, "{\"id\":%d,\"n\":%d}\n", id, j)
			}
		}(i)
	}
	wg.Wait()
	scanner := bufio.NewScanner(&stdout)
	count := 0
	for scanner.Scan() {
		if !json.Valid(scanner.Bytes()) {
			t.Fatalf("invalid record: %s", scanner.Text())
		}
		count++
	}
	if err := scanner.Err(); err != nil || count != 800 {
		t.Fatalf("stdout records: %d, %v", count, err)
	}
}

func TestRotationInvalidModeFallsBackToStdout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	t.Setenv("LOG_FILE", path)
	t.Setenv("LOG_FILE_ROTATION", "secret-invalid-value")
	oldStderr := os.Stderr
	r, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	Init("info")
	os.Stderr = oldStderr
	_ = writer.Close()
	warning, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || strings.Contains(string(warning), "secret-invalid-value") || !strings.Contains(string(warning), "invalid LOG_FILE_ROTATION") {
		t.Fatalf("invalid mode warning: %q %v", warning, err)
	}
	Log.Info().Msg("stdout only")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid mode created file: %v", err)
	}
}

func TestRotationRejectsStaleDescriptorAndRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "xirang.log")
	var stdout, warnings bytes.Buffer
	w := newRotatingWriter(path, &stdout, &warnings, 8)
	defer closeRotating(w)
	_, _ = w.Write([]byte("{\"n\":1}\n"))
	moved := filepath.Join(dir, "moved.log")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("{\"n\":2}\n"))
	_, _ = w.Write([]byte("{\"n\":3}\n"))
	if bytes.Count(warnings.Bytes(), []byte("\n")) != 1 {
		t.Fatalf("failure warnings were not bounded: %q", warnings.String())
	}
	if data, _ := os.ReadFile(moved); string(data) != "{\"n\":1}\n" {
		t.Fatalf("wrote through stale descriptor: %q", data)
	}
	w.retryAt = time.Time{}
	_, _ = w.Write([]byte("{\"n\":4}\n"))
	if data, _ := os.ReadFile(path); string(data) != "{\"n\":4}\n" {
		t.Fatalf("did not recover to active file: %q", data)
	}
	if bytes.Count(stdout.Bytes(), []byte("\n")) != 4 {
		t.Fatalf("stdout missed records: %q", stdout.String())
	}
}
