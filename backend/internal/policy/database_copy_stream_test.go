package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"syscall"
	"testing"
)

type databaseCopyWriterFunc func([]byte) (int, error)

func (f databaseCopyWriterFunc) Write(p []byte) (int, error) { return f(p) }

type databaseCopyCountingReader struct {
	reader io.Reader
	read   int
}

func (r *databaseCopyCountingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += n
	return n, err
}

func TestDatabaseCopySnapshotStream(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefg"), 160000)
	r := &databaseCopyRange{offset: (1 << 20) - 3, length: 9}
	var snapshot bytes.Buffer
	digest, err := hashDatabaseCopy(context.Background(), bytes.NewReader(data), int64(len(data)), r, &snapshot)
	want := sha256.Sum256(data)
	if err != nil || digest != hex.EncodeToString(want[:]) || !bytes.Equal(snapshot.Bytes(), data[r.offset:r.offset+r.length]) {
		t.Fatalf("snapshot=%q digest=%q err=%v", snapshot.Bytes(), digest, err)
	}

	for _, tc := range []struct {
		name   string
		reader io.Reader
		writer io.Writer
		want   error
	}{
		{"short read", bytes.NewReader(data[:100]), io.Discard, io.ErrUnexpectedEOF},
		{"short write", bytes.NewReader(data), databaseCopyWriterFunc(func(p []byte) (int, error) { return len(p) - 1, nil }), io.ErrShortWrite},
		{"out of space", bytes.NewReader(data), databaseCopyWriterFunc(func([]byte) (int, error) { return 0, syscall.ENOSPC }), syscall.ENOSPC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, err := hashDatabaseCopy(context.Background(), tc.reader, int64(len(data)), r, tc.writer)
			if !errors.Is(err, tc.want) || digest != "" {
				t.Fatalf("digest=%q err=%v, want %v", digest, err, tc.want)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	writer := databaseCopyWriterFunc(func(p []byte) (int, error) { cancel(); return len(p), nil })
	counted := &databaseCopyCountingReader{reader: bytes.NewReader(data)}
	digest, err = hashDatabaseCopy(ctx, counted, int64(len(data)), r, writer)
	if !errors.Is(err, context.Canceled) || digest != "" || counted.read != 1<<20 {
		t.Fatalf("cancel: digest=%q err=%v source bytes=%d", digest, err, counted.read)
	}
	t.Logf("cancellation stopped after %d of %d source bytes", counted.read, len(data))
}
