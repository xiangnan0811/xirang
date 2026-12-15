package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/model"

	"github.com/pkg/sftp"
)

func TestGuidedProgressAttemptIsolationAndUpload(t *testing.T) {
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "job", AttemptID: strings.Repeat("a", 32), AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx := WithGuidedProgressRegistry(context.Background(), registry)
	admitted := time.Now().Add(-time.Minute).UTC()
	first, closeFirst := beginGuidedProgress(ctx, claim, admitted)
	guidedItem(first, 1, 7)
	writer := guidedUploadWriter(first, io.Discard)
	if _, err := io.Copy(writer, strings.NewReader("payload")); err != nil {
		t.Fatal(err)
	}
	guidedStage(first, "verifying")
	progress := registry.Snapshot(claim.JobID)
	if progress == nil || progress.Stage != "verifying" || progress.ItemIndex == nil || *progress.ItemIndex != 1 || progress.TransferredBytes == nil || *progress.TransferredBytes != 7 || progress.BytesPerSecond == nil {
		t.Fatalf("unexpected progress: %+v", progress)
	}
	claim.AttemptID = strings.Repeat("b", 32)
	second, closeSecond := beginGuidedProgress(ctx, claim, admitted)
	closeFirst()
	if got := registry.Snapshot(claim.JobID); got == nil || got.Stage != "preparing" || got.AttemptID != claim.AttemptID || got.AttemptID == progress.AttemptID || got.TransferredBytes != nil {
		t.Fatalf("older attempt removed newer observation: %+v", got)
	}
	guidedSSHObservation(second, time.Second, nil)
	guidedNetworkError(second, errors.New("private remote output"))
	if got := registry.Snapshot(claim.JobID); got.NetworkIssue != "" {
		t.Fatalf("unclassified error reported as network failure: %+v", got)
	}
	guidedNetworkError(second, context.DeadlineExceeded)
	guidedNetworkError(second, io.EOF)
	guidedNetworkError(second, io.ErrUnexpectedEOF)
	if got := registry.Snapshot(claim.JobID); got.NetworkIssue != "" || got.SSHConnectMS == nil || *got.SSHConnectMS != 1000 || !got.StartedAt.Equal(admitted) {
		t.Fatalf("invalid network classification or admission time: %+v", got)
	}
	canceled, cancel := context.WithCancel(second)
	cancel()
	guidedNetworkError(canceled, &net.OpError{Op: "dial", Err: syscall.ETIMEDOUT})
	guidedNetworkError(canceled, fmt.Errorf("%w: %w", sftp.ErrSSHFxConnectionLost, io.EOF))
	expired, cancelExpired := context.WithDeadline(second, time.Now().Add(-time.Second))
	defer cancelExpired()
	guidedNetworkError(expired, &net.OpError{Op: "dial", Err: syscall.ETIMEDOUT})
	if got := registry.Snapshot(claim.JobID); got.NetworkIssue != "" {
		t.Fatalf("canceled or expired context reported as network timeout: %+v", got)
	}
	guidedNetworkError(second, &net.OpError{Op: "dial", Err: syscall.ETIMEDOUT})
	if got := registry.Snapshot(claim.JobID); got.NetworkIssue != "timeout" {
		t.Fatalf("network timeout missing: %+v", got)
	}
	guidedSSHObservation(second, time.Second, nil)
	guidedNetworkError(second, &net.OpError{Op: "dial", Err: context.DeadlineExceeded})
	if got := registry.Snapshot(claim.JobID); got.NetworkIssue != "timeout" {
		t.Fatalf("network operation timeout wrapping deadline missing: %+v", got)
	}
	guidedSSHObservation(second, time.Second, nil)
	connectionLost := fmt.Errorf("sftp: %w", fmt.Errorf("%w: %w", sftp.ErrSSHFxConnectionLost, io.EOF))
	guidedNetworkError(second, connectionLost)
	if got := registry.Snapshot(claim.JobID); got.NetworkIssue != "disconnected" {
		t.Fatalf("SFTP connection loss missing: %+v", got)
	}
	closeSecond()
	if got := registry.Snapshot(claim.JobID); got != nil {
		t.Fatalf("finished attempt retained: %+v", got)
	}
}

type guidedTestWriter func([]byte) (int, error)

func (writer guidedTestWriter) Write(data []byte) (int, error) { return writer(data) }

func TestGuidedUploadProgressCountsCompletedWrites(t *testing.T) {
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "upload", AttemptID: "attempt", AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, time.Now())
	defer finish()
	guidedItem(ctx, 1, 7)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	writer := guidedUploadWriter(ctx, guidedTestWriter(func(data []byte) (int, error) {
		close(entered)
		<-release
		return len(data), nil
	}))
	go func() { _, err := writer.Write([]byte("payload")); done <- err }()
	<-entered
	blocked := registry.Snapshot(claim.JobID)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if blocked.Stage != "uploading" || blocked.TransferredBytes == nil || *blocked.TransferredBytes != 0 {
		t.Fatalf("blocked write counted as sent: %+v", blocked)
	}
	if progress := registry.Snapshot(claim.JobID); *progress.TransferredBytes != 7 {
		t.Fatalf("completed write missing: %+v", progress)
	}
	failed := errors.New("write failed")
	for _, written := range []int{0, 3} {
		guidedItem(ctx, 2, 7)
		writer = guidedUploadWriter(ctx, guidedTestWriter(func([]byte) (int, error) { return written, failed }))
		if n, err := writer.Write([]byte("payload")); n != written || !errors.Is(err, failed) {
			t.Fatalf("write result n=%d err=%v", n, err)
		}
		if progress := registry.Snapshot(claim.JobID); *progress.TransferredBytes != int64(written) {
			t.Fatalf("failed write counted incorrectly: %+v", progress)
		}
	}
}

func TestGuidedProgressOperationBelongsToCurrentStageAndItem(t *testing.T) {
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "restore", AttemptID: "one", AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(context.Background(), registry), claim, time.Now())
	defer finish()
	guidedOperation(ctx, "prepare", false)
	guidedItem(ctx, 6, 7)
	if p := registry.Snapshot(claim.JobID); p.Stage != "preparing" || p.Operation != "" {
		t.Fatalf("work area preparation leaked into item: %+v", p)
	}
	w := guidedUploadWriter(ctx, io.Discard)
	if _, err := io.WriteString(w, "payload"); err != nil {
		t.Fatal(err)
	}
	guidedStage(ctx, "verifying")
	for range 3 {
		guidedVerified(ctx, 7)
	}
	if p := registry.Snapshot(claim.JobID); p.Stage != "verifying" || p.Operation != "" || *p.TransferredBytes != 7 || *p.ItemIndex != 6 {
		t.Fatalf("upload lost or multiplied during verification: %+v", p)
	}
	guidedItem(ctx, 7, 0)
	if p := registry.Snapshot(claim.JobID); p.Stage != "preparing" || p.TransferredBytes != nil || p.VerifiedBytes != nil {
		t.Fatalf("old counters leaked into empty item: %+v", p)
	}
	guidedStage(ctx, "starting")
	guidedOperation(ctx, "compose_up", false)
	guidedStage(ctx, "checking")
	if p := registry.Snapshot(claim.JobID); p.Stage != "checking" || p.Operation != "" {
		t.Fatalf("launch operation leaked into readiness: %+v", p)
	}
}

func TestGuidedReceiptProgressIsOptionalAndValidated(t *testing.T) {
	now := time.Now().UTC()
	valid := GuidedProgress{Stage: "uploading", StartedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Hour)}
	encoded, err := json.Marshal(guidedReceipts{Version: 1, IntentDigest: "intent", Progress: &valid})
	if err != nil {
		t.Fatal(err)
	}
	delivery := model.BackupAssetRecoveryDelivery{IntentDigest: "intent", EncryptedExecutionReceipts: string(encoded)}
	if got := GuidedReceiptProgress(delivery); got == nil || got.Stage != "uploading" {
		t.Fatalf("valid receipt lost: %+v", got)
	}
	delivery.EncryptedExecutionReceipts = `{"version":1,"intent_digest":"intent","progress":{"stage":"private","started_at":"2026-01-01T00:00:00Z","deadline_at":"2026-01-01T01:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}`
	if got := GuidedReceiptProgress(delivery); got != nil {
		t.Fatalf("invalid optional progress exposed: %+v", got)
	}
	delivery.EncryptedExecutionReceipts = `{"version":1,"intent_digest":"intent"}`
	if got := GuidedReceiptProgress(delivery); got != nil {
		t.Fatalf("old receipt should omit progress: %+v", got)
	}
}
