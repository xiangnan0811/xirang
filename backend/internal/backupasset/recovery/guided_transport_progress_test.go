package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestGuidedUploadObservesOnlyPayloadBytes(t *testing.T) {
	tracker := &guidedProgressTracker{}
	ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
	payload := []byte("abc")
	digest := sha256.Sum256(payload)
	var uploaded bytes.Buffer
	file := &recoveryScriptedSFTPFile{write: uploaded.Write}
	// The extra byte must still reject the source, but was never uploaded.
	err := writeRecoveryRegularContentObserved(ctx, file, bytes.NewReader([]byte("abcx")), int64(len(payload)), hex.EncodeToString(digest[:]))
	if !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("extra source byte accepted: %v", err)
	}
	progress := tracker.snapshot()
	if uploaded.String() != "abc" || progress.TransferredBytes == nil || *progress.TransferredBytes != 3 || progress.NetworkIssue != "" {
		t.Fatalf("upload=%q progress=%+v", uploaded.String(), progress)
	}
}

func TestGuidedReadbackRequiresPrivateFileBeforeOpening(t *testing.T) {
	payload := []byte("payload")
	value := newRecoverySFTPDeleteCaptureCaseForTest(t, payload)
	opened := false
	value.client.open = func(name string) (recoveryTargetSFTPFile, error) {
		opened = true
		return value.base.Open(name)
	}
	privateMode := os.FileMode(0o600)
	expectation := PresentExpectation{Bytes: int64(len(payload))}
	if _, _, _, err := readRecoveryPresentRegularFileMode(value.client, value.finalPath, expectation, &privateMode); !errors.Is(err, ErrRecoveryTargetChanged) || opened {
		t.Fatalf("non-private readback: error=%v opened=%v", err, opened)
	}
	if err := os.Chmod(value.finalPath, privateMode); err != nil {
		t.Fatal(err)
	}
	digest, size, _, err := readRecoveryPresentRegularFileMode(value.client, value.finalPath, expectation, &privateMode)
	sum := sha256.Sum256(payload)
	if err != nil || !opened || size != int64(len(payload)) || digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("private readback: digest=%q size=%d opened=%v error=%v", digest, size, opened, err)
	}
}

func TestGuidedUploadProgressWaitsForWrite(t *testing.T) {
	tracker := &guidedProgressTracker{}
	ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
	payload := []byte("abc")
	digest := sha256.Sum256(payload)
	entered, release := make(chan struct{}), make(chan struct{})
	file := &recoveryScriptedSFTPFile{write: func(p []byte) (int, error) {
		close(entered)
		<-release
		return len(p), nil
	}}
	done := make(chan error, 1)
	go func() {
		done <- writeRecoveryRegularContentObserved(ctx, file, bytes.NewReader(payload), int64(len(payload)), hex.EncodeToString(digest[:]))
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("upload did not reach writer")
	}
	progress := tracker.snapshot()
	close(release)
	if progress.Stage != "uploading" || progress.TransferredBytes == nil || *progress.TransferredBytes != 0 {
		t.Fatalf("blocked upload progress=%+v", progress)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	progress = tracker.snapshot()
	if progress.TransferredBytes == nil || *progress.TransferredBytes != int64(len(payload)) {
		t.Fatalf("completed upload progress=%+v", progress)
	}
}

func TestGuidedUploadReportsTransportFailure(t *testing.T) {
	for _, written := range []int{0, 2} {
		t.Run(fmt.Sprintf("written-%d", written), func(t *testing.T) {
			tracker := &guidedProgressTracker{}
			ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
			payload := []byte("abc")
			digest := sha256.Sum256(payload)
			file := &recoveryScriptedSFTPFile{write: func([]byte) (int, error) { return written, syscall.EPIPE }}
			err := writeRecoveryRegularContentObserved(ctx, file, bytes.NewReader(payload), int64(len(payload)), hex.EncodeToString(digest[:]))
			progress := tracker.snapshot()
			if !errors.Is(err, ErrRecoveryTargetUnavailable) || progress.NetworkIssue != "disconnected" || progress.TransferredBytes == nil || *progress.TransferredBytes != int64(written) {
				t.Fatalf("error=%v progress=%+v", err, progress)
			}
		})
	}
}

func TestGuidedWriteReportsLossDuringFinalReadback(t *testing.T) {
	value := newRecoverySFTPParentWriteCaseForTest(t, TargetModeIsolated, "payload.bin")
	value.client.openFile = nil
	finalRead := false
	value.client.open = func(name string) (recoveryTargetSFTPFile, error) {
		file, err := value.base.Open(name)
		if err != nil || name != value.finalPath {
			return file, err
		}
		finalRead = true
		return &recoveryScriptedSFTPFile{base: file, read: func([]byte) (int, error) {
			return 0, fmt.Errorf("%w: %w", sftp.ErrSSHFxConnectionLost, io.EOF)
		}}, nil
	}
	tracker := &guidedProgressTracker{}
	ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
	_, err := value.target.WriteAtomic(ctx, value.permit, value.request)
	if !errors.Is(err, ErrRecoveryTargetUnavailable) || !finalRead || value.base.renameCalls != 1 || tracker.snapshot().NetworkIssue != "disconnected" {
		t.Fatalf("error=%v finalRead=%v renames=%d progress=%+v", err, finalRead, value.base.renameCalls, tracker.snapshot())
	}
}

func TestGuidedWriteReportsLossDuringUpload(t *testing.T) {
	value := newRecoverySFTPParentWriteCaseForTest(t, TargetModeIsolated, "payload.bin")
	value.client.openFile = func(name string, flag int) (recoveryTargetSFTPFile, error) {
		file, err := value.base.OpenFile(name, flag)
		if err != nil {
			return nil, err
		}
		return &recoveryScriptedSFTPFile{base: file, write: func([]byte) (int, error) {
			return 0, fmt.Errorf("%w: %w", sftp.ErrSSHFxConnectionLost, io.EOF)
		}}, nil
	}
	tracker := &guidedProgressTracker{}
	ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
	_, err := value.target.WriteAtomic(ctx, value.permit, value.request)
	if !errors.Is(err, ErrRecoveryTargetUnavailable) || value.base.renameCalls != 0 || tracker.snapshot().NetworkIssue != "disconnected" {
		t.Fatalf("error=%v renames=%d progress=%+v", err, value.base.renameCalls, tracker.snapshot())
	}
}

func TestGuidedObservedClientPreservesDirectMetadata(t *testing.T) {
	sshClient := &ssh.Client{}
	direct := &recoverySFTPClient{directMetadata: sshClient}
	tracker := &guidedProgressTracker{}
	ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
	tracked := &recoveryResultTrackedSFTPClient{recoveryTargetSFTPClient: guidedObserveReadClient(ctx, direct)}
	if got := directRecoveryMetadataClient(tracked); got != sshClient {
		t.Fatalf("direct metadata client=%p, want %p", got, sshClient)
	}
}

func TestGuidedReadbackDistinguishesEOFAndConnectionLoss(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		issue string
	}{
		{name: "normal EOF", err: io.EOF},
		{name: "lost connection with EOF", err: fmt.Errorf("%w: %w", sftp.ErrSSHFxConnectionLost, io.EOF), issue: "disconnected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := &guidedProgressTracker{}
			ctx := context.WithValue(context.Background(), guidedProgressContextKey{}, tracker)
			file := guidedObservedReadFile{ctx: ctx, recoveryTargetSFTPFile: &recoveryScriptedSFTPFile{read: func([]byte) (int, error) { return 0, tc.err }}}
			if _, err := file.Read(make([]byte, 1)); !errors.Is(err, tc.err) {
				t.Fatalf("read error=%v", err)
			}
			if got := tracker.snapshot().NetworkIssue; got != tc.issue {
				t.Fatalf("network issue=%q, want %q", got, tc.issue)
			}
		})
	}
}
