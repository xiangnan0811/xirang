// Package recoveryhelperartifact selects and opens the recovery helper packaged
// with this Core build. It never downloads a helper or accepts a caller path.
package recoveryhelperartifact

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Architecture is one of the Linux architectures shipped with Core.
type Architecture uint8

const (
	AMD64 Architecture = iota + 1
	ARM64
)

// MaxSize limits both hashing and transfer of a single helper to 128 MiB.
const MaxSize int64 = 128 << 20

// MaxUnameBytes is the largest accepted `uname -m` output, including newline.
// The SSH command reader must enforce this limit before calling DecodeUname.
const MaxUnameBytes = len("aarch64\n")

// artifactDir is the release location. The existing native make targets set it
// at link time to the repository's development output, not a runtime setting.
var artifactDir = "/usr/local/libexec/xirang/recovery-target"

// DecodeUname accepts only the complete output of the fixed `uname -m` probe.
// The terminating newline is optional; no whitespace or extra records are valid.
func DecodeUname(output string) (Architecture, error) {
	switch output {
	case "x86_64", "x86_64\n":
		return AMD64, nil
	case "aarch64", "aarch64\n":
		return ARM64, nil
	default:
		return 0, fmt.Errorf("unsupported recovery target architecture")
	}
}

// Artifact streams a locally packaged binary without retaining it in memory.
// SHA256 and Size describe the bytes hashed when it was opened. A transport
// must check its transmitted size and verify the destination's digest against
// SHA256 before executing it, including if the local file changes afterward.
type Artifact struct {
	Size   int64
	SHA256 [sha256.Size]byte

	file   *os.File
	reader io.Reader
}

func (a *Artifact) Read(p []byte) (int, error) { return a.reader.Read(p) }
func (a *Artifact) Close() error               { return a.file.Close() }

// Open opens exactly the packaged file for arch, hashes it and rewinds the same
// handle. There is no alternate location or fallback if that artifact is absent.
func Open(arch Architecture) (*Artifact, error) {
	var name string
	switch arch {
	case AMD64:
		name = "amd64"
	case ARM64:
		name = "arm64"
	default:
		return nil, fmt.Errorf("unsupported recovery target architecture")
	}

	file, err := os.Open(filepath.Join(artifactDir, name))
	if err != nil {
		return nil, fmt.Errorf("open recovery target artifact: %w", err)
	}
	fail := func(err error) (*Artifact, error) {
		_ = file.Close()
		return nil, err
	}

	info, err := file.Stat()
	if err != nil {
		return fail(fmt.Errorf("stat recovery target artifact: %w", err))
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxSize {
		return fail(fmt.Errorf("invalid recovery target artifact type or size"))
	}

	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, MaxSize+1))
	if err != nil {
		return fail(fmt.Errorf("hash recovery target artifact: %w", err))
	}
	if size != info.Size() || size > MaxSize {
		return fail(fmt.Errorf("recovery target artifact size changed while hashing"))
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fail(fmt.Errorf("rewind recovery target artifact: %w", err))
	}

	artifact := &Artifact{Size: size, file: file, reader: io.LimitReader(file, size)}
	copy(artifact.SHA256[:], hash.Sum(nil))
	return artifact, nil
}
