//go:build linux

package recovery

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

func TestGuidedDirectContinueEOFStillChecksSSHResult(t *testing.T) {
	client, _, _ := guidedPreflightSSHFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	parent := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	closeFailure := errors.New("close failed")
	resume := func(closeResult error) func(io.WriteCloser) error {
		return func(input io.WriteCloser) error {
			return continueGuidedDirectObservation(guidedDirectContinueWriter{
				write: input.Write,
				close: func() error {
					if err := input.Close(); err != nil && err != io.EOF {
						return err
					}
					return closeResult
				},
			})
		}
	}
	stat := func(string) (*sftp.StatVFS, error) { return &sftp.StatVFS{Fsid: 17}, nil }
	identity, _, filesystemID, _, _, err := observeGuidedDirectPhysicalWithContinue(ctx, client, stat, parent, "new", true, nil, resume(io.EOF))
	if err != nil || identity.Inode == 0 || filesystemID != 17 {
		t.Fatalf("valid evidence after EOF: identity=%+v filesystem=%d err=%v", identity, filesystemID, err)
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysicalWithContinue(ctx, client, stat, parent, "new", true, nil, resume(closeFailure)); err == nil {
		t.Fatal("non-EOF close failure accepted")
	}
	if _, _, _, _, _, err := observeGuidedDirectPhysicalWithContinue(ctx, client, func(string) (*sftp.StatVFS, error) {
		if err := os.Mkdir(filepath.Join(parent, "new"), 0700); err != nil {
			t.Fatal(err)
		}
		return &sftp.StatVFS{Fsid: 17}, nil
	}, parent, "new", true, nil, resume(io.EOF)); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("nonzero remote exit accepted after EOF: %v", err)
	}
}
