//go:build linux

package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestGuidedAcceptancePublication exercises the real target publication helper
// with seven synthetic files. It intentionally covers
// the filesystem boundary only: no SSH transport, Docker, or worker is involved.
func TestGuidedAcceptancePublication(t *testing.T) {
	// Keep the regular suite small. Match the incident's byte counts on the
	// explicit acceptance run, including a large file with a partial window.
	largeSize := 1 << 20
	if os.Getenv("XIRANG_GUIDED_ACCEPTANCE_LARGE") == "1" {
		largeSize = 199602176
	}
	for _, corrupt := range []bool{false, true} {
		name := "delivery"
		if corrupt {
			name = "corrupt_file_preserved"
		}
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			f := newUnpreparedFixture(t)
			request := f.prepareRequest(t)
			prepared := serveRequest(t, request)
			if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
				t.Fatalf("prepare: %+v", prepared)
			}
			if err := os.Mkdir(filepath.Join(f.payload, "data"), 0o700); err != nil {
				t.Fatal(err)
			}
			items := []Item{{Path: "", Type: "directory"}, {Path: "data", Type: "directory"}}
			expected := make(map[string]string)
			var total uint64
			for i := range 7 {
				name := fmt.Sprintf("data/item-%d", i)
				file, err := os.OpenFile(filepath.Join(f.payload, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				digest := sha256.New()
				writer := io.MultiWriter(file, digest)
				size := []int{0, 0, 0, 0, 197, 382, largeSize}[i]
				chunk := bytes.Repeat([]byte{byte('a' + i)}, min(65536, size))
				for left := size; left > 0; left -= len(chunk) {
					if _, err := writer.Write(chunk[:min(left, len(chunk))]); err != nil {
						_ = file.Close()
						t.Fatal(err)
					}
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				hash := hex.EncodeToString(digest.Sum(nil))
				total += uint64(size)
				expected[name] = hash
				items = append(items, Item{Path: name, Type: "regular", Size: uint64(size), SHA256: hash})
			}
			if corrupt {
				file, err := os.OpenFile(filepath.Join(f.payload, "data/item-6"), os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.WriteAt([]byte("X"), 0); err != nil {
					_ = file.Close()
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			request.Operation = "publish"
			request.ExpectedPayloadIdentity = prepared.PayloadIdentity
			request.Items = items
			result := serveRequest(t, request)
			destination := filepath.Join(f.parent, "restored")
			if corrupt {
				if result.Outcome != SourceDrift {
					t.Fatalf("corrupt publication: %+v", result)
				}
				if _, err := os.Lstat(destination); !os.IsNotExist(err) {
					t.Fatalf("destination created after validation failure: %v", err)
				}
				data, err := os.ReadFile(filepath.Join(f.payload, "data/item-4"))
				if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{'e'}, 197)) {
					t.Fatalf("staging evidence changed: %q, %v", data, err)
				}
				if info, err := os.Stat(filepath.Join(f.payload, "data/item-6")); err != nil || info.Size() != int64(largeSize) {
					t.Fatalf("large staged file lost: %v, %v", info, err)
				}
				return
			}
			if result.Outcome != Published || result.PublishedIdentity == nil || result.ItemCount != 9 || result.LogicalBytes != total {
				t.Fatalf("publication receipt: %+v", result)
			}
			for name, want := range expected {
				file, err := os.Open(filepath.Join(destination, name))
				if err != nil {
					t.Fatal(err)
				}
				digest := sha256.New()
				_, copyErr := io.Copy(digest, file)
				closeErr := file.Close()
				if copyErr != nil || closeErr != nil || hex.EncodeToString(digest.Sum(nil)) != want {
					t.Fatalf("delivered content %s: copy=%v close=%v", name, copyErr, closeErr)
				}
			}
			t.Logf("seven files, %d bytes, published and verified in %s", total, time.Since(started))
		})
	}
}
