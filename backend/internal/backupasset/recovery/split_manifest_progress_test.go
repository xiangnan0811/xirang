package recovery

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Stop after the first completed write, before the input for the next chunk
// becomes available. Cancellation and lost authorization must both fence it.
type splitPausedReader struct {
	io.Reader
	reads            int
	entered, release chan struct{}
}

func (r *splitPausedReader) Read(b []byte) (int, error) {
	r.reads++
	if r.reads == 2 {
		close(r.entered)
		<-r.release
	}
	return r.Reader.Read(b)
}

func TestSplitManifestChunkFence(t *testing.T) {
	for _, reason := range []string{"cancel", "lease lost"} {
		t.Run(reason, func(t *testing.T) {
			const chunk = 2 << 20
			const size = chunk + 1024
			file, err := os.CreateTemp(t.TempDir(), "archive-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := file.Close(); err != nil {
					t.Errorf("close archive: %v", err)
				}
			}()
			registry := NewGuidedProgressRegistry()
			claim := RecoveryWorkerClaim{JobID: "split", AbsoluteDeadline: time.Now().Add(time.Hour)}
			ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(t.Context(), registry), claim, time.Now())
			defer finish()
			claim.AttemptID = strings.Repeat("a", 32)
			ctx, release, err := beginSplitUpload(ctx, claim)
			if err != nil {
				t.Fatal(err)
			}
			key := splitUploadKey{job: claim.JobID, attempt: claim.AttemptID, lease: claim.NodeLeaseID, attemptFence: claim.AttemptFence, nodeFence: claim.NodeFence}
			var revoked atomic.Bool
			permit := GuidedDeliveryPermit{validate: func(ctx context.Context) error {
				if revoked.Load() {
					return ErrRecoveryWorkerFenceLost
				}
				return ctx.Err()
			}}
			ctx = context.WithValue(ctx, splitUploadPermitKey{}, permit)
			transfer := splitTransfers{confirmed: 31, fileIndex: 1}
			transfer.startFile(ctx, size)
			input := &splitPausedReader{Reader: strings.NewReader(recoveryExecutionPayload(size)), entered: make(chan struct{}), release: make(chan struct{})}
			done := make(chan error, 1)
			go func() {
				done <- writeRecoveryRegularContentObserved(ctx, &recoveryLocalSFTPFile{File: file}, input, size, recoveryExecutionPayloadDigest(size))
			}()
			select {
			case <-input.entered:
			case err := <-done:
				t.Fatalf("upload ended before cancellation: %v", err)
			case <-time.After(5 * time.Second):
				close(input.release)
				t.Fatal("no first chunk")
			}
			p := registry.Snapshot(claim.JobID)
			var gate *splitUpload
			if reason == "cancel" {
				gate, err = stopSplitUpload(key)
				if !errors.Is(err, errWaitSplitDrain) || gate == nil {
					close(input.release)
					t.Fatal("cancel did not retain the upload gate")
				}
				select {
				case <-gate.done:
					t.Fatal("upload released while transfer blocked")
				default:
				}
			} else {
				revoked.Store(true)
			}
			close(input.release)
			writeErr := <-done
			if gate != nil {
				released := make(chan struct{})
				go func() { release(); close(released) }()
				<-gate.done
				finishSplitDrain(key, gate)
				<-released
			} else {
				release()
			}
			if writeErr == nil {
				t.Fatal("upload succeeded after loss of authority")
			}
			info, err := file.Stat()
			if err != nil || info.Size() != chunk {
				t.Fatal("wrote another chunk after cancellation")
			}
			if p.ItemIndex == nil || *p.ItemIndex != 2 || p.ItemBytes == nil || *p.ItemBytes != size || p.TransferConfirmedBytes == nil || *p.TransferConfirmedBytes != 31 || p.TransferredBytes == nil || *p.TransferredBytes != chunk {
				t.Fatal("in-flight file did not include prior Y confirmation")
			}
		})
	}
}

func TestSplitManifestResumedApplicationProgress(t *testing.T) {
	entries, plan := splitManifestFixture(t)
	m := splitTestMaterialization(entries)
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: "split", AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(t.Context(), registry), claim, time.Now())
	defer finish()
	transfers := &splitTransfers{application: map[string]bool{plan.DatabaseImages[0]: true, "app/.env": true}, confirmed: 54, fileIndex: 2}
	for key, e := range m.entriesByPlanItem {
		e.declaration.jobItemID = key
		e.declaration.displayClass = RecoveryDisplayClassRegular
		m.entriesByPlanItem[key] = e
		if e.composed.RelativePath == plan.DatabaseImages[0] {
			m.snapshot.pendingJobItemIDs = []string{key}
		}
	}
	transfers.resumeApplication(ctx, m)
	transfers.startFile(ctx, 31)
	if _, err := guidedUploadWriter(ctx, io.Discard).Write(make([]byte, 31)); err != nil {
		t.Fatal(err)
	}
	before := registry.Snapshot(claim.JobID)
	transfers.confirmFile(ctx, 31)
	after := registry.Snapshot(claim.JobID)
	if before.ItemIndex == nil || *before.ItemIndex != 4 || before.TransferConfirmedBytes == nil || *before.TransferConfirmedBytes != 66 || before.TransferredBytes == nil || *before.TransferredBytes != 31 || after.TransferConfirmedBytes == nil || *after.TransferConfirmedBytes != 97 || after.TransferredBytes != nil {
		t.Fatal("takeover lost X bytes or counted shared archive twice on one side")
	}
}
