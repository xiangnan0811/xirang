package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

// Read the file at the external observation boundary, not at the locked
// revalidation boundary. Use the real coordinator, job, lease and CAS rows.
type guidedFileAuthority struct {
	path   string
	digest [sha256.Size]byte
	reads  int
	bytes  int64
	locked int
	now    func() time.Time
}

func (a *guidedFileAuthority) ObserveRecoveryAuthority(ctx context.Context, _ RecoveryAuthorityBinding) (RecoveryAuthorityObservation, error) {
	if err := ctx.Err(); err != nil {
		return RecoveryAuthorityObservation{}, err
	}
	f, err := os.Open(a.path)
	if err != nil {
		return RecoveryAuthorityObservation{}, err
	}
	h := sha256.New()
	n, readErr := io.Copy(h, f)
	closeErr := f.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return RecoveryAuthorityObservation{}, err
	}
	a.reads++
	a.bytes += n
	if !bytes.Equal(h.Sum(nil), a.digest[:]) {
		return RecoveryAuthorityObservation{}, ErrRecoverySourceChanged
	}
	return RecoveryAuthorityObservation{observedAt: a.now(), expiresAt: a.now().Add(2 * time.Second)}, nil
}
func (a *guidedFileAuthority) RevalidateRecoveryAuthorityTx(ctx context.Context, tx *gorm.DB, _ RecoveryAuthorityBinding, observed RecoveryAuthorityObservation) error {
	if tx == nil || !a.now().Before(observed.expiresAt) {
		return ErrRecoveryWorkerFenceLost
	}
	a.locked++
	return ctx.Err()
}

func TestGuidedOpeningFileReadsAndRevocation(t *testing.T) {
	for _, mode := range []string{"two_requests", "expired", "drift_before_exec", "lease_revoked", "cancel_before_exec", "response_lost", "receipt_changed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			fixture, c, claim, _, _ := newGuidedWorkerFixture(t, false)
			if _, err := c.PrepareFirstWrite(ctx, claim); err != nil {
				t.Fatal(err)
			}
			request, _, receipts, err := c.guidedReadState(ctx, claim)
			if err != nil {
				t.Fatal(err)
			}
			payload := *receipts.Payload
			payload.MarkerSHA256 = receipts.MarkerSHA256
			file := filepath.Join(t.TempDir(), "archive.tar")
			data := bytes.Repeat([]byte("payload\n"), 32*1024)
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			authority := &guidedFileAuthority{path: file, digest: sha256.Sum256(data), now: c.now}
			c.liveRevalidator = authority
			var dispatched int
			tr := &guidedTransport{open: func(ctx context.Context, permit GuidedDeliveryPermit, req GuidedDeliveryRequest, _ recoveryhelpertransport.Frame, _ string) (guidedHelper, error) {
				// The production non-borrowed path checks after obtaining credentials
				// and again after the parent probe, before staging the private helper.
				if err := permit.Validate(ctx, req); err != nil {
					return nil, err
				}
				switch mode {
				case "expired":
					fixture.now = fixture.now.Add(3 * time.Second)
				case "receipt_changed":
					// A new durable phase between staging checks must invalidate
					// this permit even though the source itself has not changed.
					res := fixture.db.Model(&model.BackupAssetRecoveryDelivery{}).Where("job_id=?", claim.JobID).Updates(map[string]any{"phase": "failed", "failure_code": "unavailable", "revision": gorm.Expr("revision+1")})
					if res.Error != nil || res.RowsAffected != 1 {
						t.Fatalf("change receipt: %v", res.Error)
					}
				case "lease_revoked":
					result := fixture.db.Model(&model.BackupAssetRecoveryAttempt{}).Where("id=?", claim.AttemptID).UpdateColumn("lease_expires_at", fixture.now.Add(-time.Second))
					if result.Error != nil || result.RowsAffected != 1 {
						t.Fatalf("expire attempt: %v", result.Error)
					}
				}
				if err := permit.Validate(ctx, req); err != nil {
					return nil, err
				}
				if mode == "drift_before_exec" {
					data[0] ^= 1
					if err := os.WriteFile(file, data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				h := &guidedTestHelper{run: func(context.Context, recoverytarget.Request) (recoverytarget.Response, error) {
					dispatched++
					if mode == "response_lost" {
						return recoverytarget.Response{}, recoveryhelpertransport.ErrUnknown
					}
					r := guidedTestResponse(recoverytarget.Prepared)
					r.PayloadIdentity = &payload.Identity
					return r, nil
				}}
				if mode == "cancel_before_exec" {
					return &guidedCancelBeforeExec{h}, nil
				}
				return h, nil
			}}
			c.guidedDelivery = tr
			permit := c.guidedPermit(claim, request, "prepare_resume")
			run := func() error {
				start, err := c.validateDeliveryEntry(ctx, permit, request)
				if err != nil {
					return err
				}
				_, err = tr.Prepare(start, permit, request, *receipts.Inspection, receipts.MarkerSHA256, &payload)
				return err
			}
			if mode == "two_requests" {
				// Same file, transactions, credential checks and beforeStart,
				// with no shared setup observation for the control sample.
				original := permit.validate
				permit.validate = func(ctx context.Context) error {
					return original(context.WithValue(ctx, guidedOpeningKey{}, (*guidedOpening)(nil)))
				}
				control := time.Now()
				for range 2 {
					if err := run(); err != nil {
						t.Fatal(err)
					}
				}
				if dispatched != 2 || authority.reads != 12 || authority.locked != 12 || authority.bytes != 12*int64(len(data)) {
					t.Fatal("unscoped reference lost a boundary")
				}
				t.Logf("control: two preparations: %d full reads (%d bytes), %d locked checks, %s", authority.reads, authority.bytes, authority.locked, time.Since(control))
				permit.validate = original
				dispatched, authority.reads, authority.bytes, authority.locked = 0, 0, 0, 0
			}
			start := time.Now()
			err = run()
			switch mode {
			case "two_requests":
				if err != nil {
					t.Fatal(err)
				}
				if err = run(); err != nil {
					t.Fatal(err)
				}
				if dispatched != 2 || authority.reads != 4 || authority.bytes != 4*int64(len(data)) || authority.locked != 12 {
					t.Fatalf("effects=%d reads=%d bytes=%d locks=%d", dispatched, authority.reads, authority.bytes, authority.locked)
				}
				t.Logf("two preparations: %d full reads (%d bytes), %d locked checks, %s", authority.reads, authority.bytes, authority.locked, time.Since(start))
			case "expired":
				if err != nil || dispatched != 1 || authority.reads != 3 {
					t.Fatalf("expired observation not refreshed: %v reads=%d", err, authority.reads)
				}
			case "response_lost":
				if !errors.Is(err, ErrGuidedDeliveryUnknown) || dispatched != 1 {
					t.Fatalf("lost reply: %v effects=%d", err, dispatched)
				}
			default:
				if err == nil || errors.Is(err, ErrGuidedDeliveryUnknown) || dispatched != 0 {
					t.Fatalf("pre-start rejection: %v effects=%d", err, dispatched)
				}
			}
		})
	}
}

type guidedCancelBeforeExec struct{ *guidedTestHelper }

func (h *guidedCancelBeforeExec) Run(ctx context.Context, frame recoveryhelpertransport.Frame, wire recoverytarget.Request, before func(context.Context) error) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return h.guidedTestHelper.Run(ctx, frame, wire, before)
}

// Only an opted-in, isolated, composed file stage may use the pinned proof.
// Model that opt-in at the port boundary. The repository separately tests the
// production pinned descriptors and live filesystem identity checks.
type guidedPinnedReadScope struct {
	*recoveryRepositoryContractSource
	declarations                        []ordinarySourceDeclaration
	itemChecks, fullChecks, scopedOpens int
	drift                               bool
}

func (s *guidedPinnedReadScope) MaterializeComposedEntries(ctx context.Context, requested []provider.RestoreEntry) ([]provider.RsyncComposedEntry, error) {
	entries, err := s.MaterializeDeclaredEntries(ctx, requested)
	if err != nil {
		return nil, err
	}
	result := make([]provider.RsyncComposedEntry, len(entries))
	for i, entry := range entries {
		name := strings.TrimPrefix(s.declarations[i].targetRelativeLocator, guidedPayloadPrefix)
		result[i] = provider.RsyncComposedEntry{AssetRef: entry.AssetRef, RelativePath: name, SourceRoot: name, Type: entry.Type, ContentDigest: entry.ExpectedDigest, Size: entry.ExpectedSize}
	}
	return result, nil
}
func (s *guidedPinnedReadScope) Revalidate(ctx context.Context) error {
	if ctx.Value(fileReadScopeKey{}) == s {
		s.itemChecks++
		if s.drift && s.scopedOpens > 0 {
			return provider.ErrRsyncRestoreSourceDrift
		}
	} else {
		s.fullChecks++
	}
	return s.recoveryRepositoryContractSource.Revalidate(ctx)
}
func (s *guidedPinnedReadScope) OpenDeclaredRegular(ctx context.Context, entry provider.RestoreEntry) (provider.RsyncRestoreSourceStream, error) {
	if ctx.Value(fileReadScopeKey{}) == s {
		s.scopedOpens++
	}
	return s.recoveryRepositoryContractSource.OpenDeclaredRegular(ctx, entry)
}
func TestGuidedXScopedExecutionDoesNotPublishAfterDrift(t *testing.T) {
	for _, drift := range []bool{false, true} {
		f := newAuthorizationReceiptSQLiteMigrationFixtureWithOptions(t, AuthorizationReceiptWriteAuthorize, false, false, 0, nil, authorizationReceiptMigrationOptions{rsync: true, composed: true})
		_, request := guidedStartFixtureFromService(t, f)
		_, c, claim, source, port := guidedWorkerFromAuthorizedFixture(t, f, request, false, true, "")
		ctx := context.Background()
		snapshot, err := c.loadOrdinarySourceDeclarationSnapshot(ctx, claim)
		if err != nil {
			t.Fatal(err)
		}
		pinned := &guidedPinnedReadScope{recoveryRepositoryContractSource: source, drift: drift, declarations: snapshot.declarations}
		err = c.ExecuteClaim(ctx, claim, pinned, "")
		if pinned.scopedOpens == 0 || pinned.itemChecks != 2*pinned.scopedOpens {
			t.Fatalf("item checks=%d opens=%d err=%v", pinned.itemChecks, pinned.scopedOpens, err)
		}
		if drift {
			if err == nil || port.publishCalls != 0 {
				t.Fatal("drift after the write allowed publication")
			}
		} else if err != nil || port.publishEffects != 1 || pinned.fullChecks < 2 || source.closes != 1 {
			t.Fatalf("initial/final validation or publication lost: %v full=%d", err, pinned.fullChecks)
		}
	}
}

type fileReadScopeKey struct{}

func (s *guidedPinnedReadScope) WithPinnedRecoveryObservation(ctx context.Context) context.Context {
	return context.WithValue(ctx, fileReadScopeKey{}, s)
}
func TestGuidedXFileObservationScope(t *testing.T) {
	source := &guidedPinnedReadScope{}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, tc := range []struct {
		guided, composed bool
		mode             TargetMode
		active           bool
	}{{true, true, TargetModeIsolated, true}, {true, false, TargetModeIsolated, false}, {false, true, TargetModeIsolated, false}, {true, true, TargetModeInPlace, false}} {
		snapshot := ordinarySourceDeclarationSnapshot{guided: tc.guided, composed: tc.composed}
		scope := ordinaryFileContext(parent, source, snapshot, tc.mode)
		if (scope.Value(fileReadScopeKey{}) == source) != tc.active || parent.Value(fileReadScopeKey{}) != nil {
			t.Fatal("pinned scope leaked across operation boundaries")
		}
		if ordinaryFileContext(parent, &recoveryRepositoryContractSource{}, snapshot, tc.mode) != parent {
			t.Fatal("legacy source used an unproven snapshot")
		}
	}
}
