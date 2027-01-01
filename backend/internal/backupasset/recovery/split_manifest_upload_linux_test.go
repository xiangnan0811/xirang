//go:build linux

package recovery

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
)

func splitTestMaterialization(entries []provider.RsyncComposedEntry) ordinarySourceMaterialization {
	m := ordinarySourceMaterialization{snapshot: ordinarySourceDeclarationSnapshot{guided: true, composed: true}, entriesByPlanItem: map[string]ordinarySourceMaterializedEntry{}}
	for i := range entries {
		e := &entries[i]
		entry := provider.RestoreEntry{AssetRef: e.AssetRef, Type: e.Type, ExpectedSize: e.Size, ExpectedDigest: e.ContentDigest}
		if e.Type == backupasset.CatalogEntryDirectory {
			entry.ExpectedDigest = recoveryStructuralIdentityDigest(TargetEntryDirectory, "")
		}
		decl := ordinarySourceDeclaration{entry: entry, planItemID: e.AssetRef.EntryID, targetRelativeLocator: guidedPayloadPrefix + e.RelativePath}
		m.snapshot.declarations = append(m.snapshot.declarations, decl)
		m.entriesByPlanItem[decl.planItemID] = ordinarySourceMaterializedEntry{entry: entry, composed: e, declaration: decl}
	}
	return m
}

// The in-process SFTP server lacks fsync@openssh.com. Run OpenSSH on pipes
// when installed, otherwise use the suite's file-backed adapter with real Sync.
func splitTestClient(t *testing.T, root string, connection *ssh.Client) recoveryTargetSFTPClient {
	t.Helper()
	for _, name := range []string{"/usr/lib/ssh/sftp-server", "/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server", "/sftp-server"} {
		if _, err := os.Stat(name); os.IsNotExist(err) {
			continue
		}
		cmd := exec.CommandContext(t.Context(), name)
		cmd.Dir = root
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
		client, err := sftp.NewClientPipe(out, in)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		t.Log("using OpenSSH SFTP subsystem")
		return &recoverySFTPClient{client: client, directMetadata: connection}
	}
	return &recoveryLocalSFTPClient{}
}

func TestSplitManifestDatabaseTransfer(t *testing.T) {
	var baseline int64
	for _, size := range []int64{31, 2<<20 + 1} {
		t.Run(fmt.Sprintf("archive_%d", size), func(t *testing.T) {
			read, checks := testSplitManifestTransfer(t, size)
			want := int((size+(2<<20)-1)/(2<<20)) + 1 // plus one dump block
			// At most one pre-dispatch check per new file plus the two batch
			// checks. BeginFile and RecordFile have separate full transactions.
			if checks != want || read == 0 || read > 4*(64<<10) {
				t.Fatalf("full check bytes=%d block checks=%d want=%d", read, checks, want)
			}
			if baseline == 0 {
				baseline = read
			} else if read != baseline {
				t.Fatalf("boundary reads grew with block count: %d -> %d", baseline, read)
			}
			t.Logf("archive=%d dump=23 blocks=%d lightweight checks=%d full-check reader bytes=%d", size, want, checks, read)
		})
	}
}

func testSplitManifestTransfer(t *testing.T, archiveBytes int64) (int64, int) {
	t.Helper()
	entries, plan := splitManifestFixture(t)
	for i := range entries {
		if entries[i].RelativePath == plan.DatabaseImages[0] {
			entries[i].Size = archiveBytes
			entries[i].ContentDigest = recoveryExecutionPayloadDigest(archiveBytes)
		}
	}
	m := splitTestMaterialization(entries)
	allocation, err := splitMaterializedManifest(m, plan)
	if err != nil {
		t.Fatal(err)
	}
	fixture := newRecoveryLocalSFTPTargetFixture(t)
	binding := fixture.binding
	jobID := fixture.writePermit.permit.JobID
	wire := recoverytarget.Request{Version: recoverytarget.SchemaVersion, Operation: "inspect", Root: fixture.root, Name: "database", JobID: jobID}
	inspection := recoverytarget.Execute(wire)
	if inspection.Outcome != recoverytarget.Ready || inspection.Identity == nil {
		t.Fatalf("inspect: %v", inspection.Outcome)
	}
	wire.DirectParent = &inspection.Identity.Root
	wire.Operation = "create_workspace"
	wire.WorkspaceMarker = []byte("split-database-private-marker")
	marker := fmt.Sprintf("%x", sha256.Sum256(wire.WorkspaceMarker))
	if got := recoverytarget.Execute(wire); got.Outcome != recoverytarget.Ready {
		t.Fatalf("create: %v", got.Outcome)
	}
	wire.WorkspaceMarker = nil
	wire.Operation = "prepare"
	wire.Expected = inspection.Identity
	wire.ExpectedWorkspaceMarkerSHA256 = marker
	prepared := recoverytarget.Execute(wire)
	if prepared.Outcome != recoverytarget.Prepared || prepared.PayloadIdentity == nil {
		t.Fatalf("prepare: %v", prepared.Outcome)
	}
	request := GuidedDeliveryRequest{Direct: true, ExpectedParent: *wire.DirectParent, JobID: jobID, Name: wire.Name, PlanID: binding.PlanID, PlanBindingDigest: binding.PlanBindingDigest, RootLocator: fixture.root, RootID: binding.RootID, RootLocatorDigest: binding.RootLocatorDigest, RootRevision: binding.RootRevision, NodeID: binding.NodeID, NodeRevision: binding.NodeRevision, CredentialRevision: binding.CredentialRevision}
	sshClient := guidedHashSSHFixture(t)
	client := splitTestClient(t, fixture.root, sshClient)
	session := &recoveryTargetSession{client: client, sshClient: sshClient}
	registry := NewGuidedProgressRegistry()
	claim := RecoveryWorkerClaim{JobID: jobID, AbsoluteDeadline: time.Now().Add(time.Hour)}
	ctx, finish := beginGuidedProgress(WithGuidedProgressRegistry(t.Context(), registry), claim, time.Now())
	defer finish()
	receipts := map[string]bool{}
	pending := ""
	// Count a fixed synthetic selection through the real full-permit seam.
	// Additional data blocks must never trigger this reader.
	point := strings.Repeat("s", 64<<10)
	var scanned int64
	var chunks int
	permit := GuidedDeliveryPermit{request: request, validate: func(ctx context.Context) error {
		n, err := io.Copy(sha256.New(), strings.NewReader(point))
		scanned += n
		return err
	}}
	var insideChecks int
	chunkPermit := GuidedDeliveryPermit{request: request, validate: func(ctx context.Context) error {
		if pending == "" || pending == "unconfirmed" {
			t.Fatal("pending-file permit reused outside its dispatch")
		}
		if ctx.Value(splitUploadPermitKey{}) != nil {
			chunks++
		} else {
			insideChecks++
		}
		return ctx.Err()
	}}
	targets := &splitFileTargets{DatabasePermit: permit, ChunkPermit: chunkPermit, DatabaseRequest: request, DatabasePayload: GuidedPayloadReceipt{Identity: *prepared.PayloadIdentity, MarkerSHA256: marker}, BeginFile: func(_ context.Context, name string) error {
		if pending != "" {
			return ErrGuidedDeliveryUnknown
		}
		if receipts[name] {
			return errSplitFileRecorded
		}
		pending = name
		return nil
	}, RecordFile: func(_ context.Context, name string) error {
		if pending != name {
			t.Fatal("unpaired remote effect")
		}
		p := registry.Snapshot(jobID)
		index, base, size := 1, int64(0), archiveBytes
		if name == "db/app.dump" {
			index, base, size = 2, archiveBytes, 23
		}
		if p == nil || p.ItemIndex == nil || *p.ItemIndex != index || p.ItemBytes == nil || *p.ItemBytes != size || p.TransferredBytes == nil || *p.TransferredBytes != size || p.TransferConfirmedBytes == nil || *p.TransferConfirmedBytes != base {
			t.Fatal("Y in-flight progress lost before receipt")
		}
		receipts[name] = true
		pending = ""
		return nil
	}}
	source := &recoveryExecutionSourceFake{}
	transfer := func() (*splitTransfers, error) {
		return transferSplitDatabase(ctx, session, source, m, targets, allocation)
	}
	pending = "unconfirmed"
	if _, err := transfer(); !errors.Is(err, ErrGuidedDeliveryUnknown) || len(source.opened) != 0 {
		t.Fatalf("replayed unknown transfer: %v", err)
	}
	pending = ""
	targets.DatabasePayload.Identity.Inode++
	if _, err := transfer(); !errors.Is(err, ErrRecoveryTargetChanged) || len(source.opened) != 0 {
		t.Fatalf("stale payload accepted: %v", err)
	}
	targets.DatabasePayload.Identity = *prepared.PayloadIdentity
	if archiveBytes == 31 {
		// Interrupt before the first remote mutation. Each attempt has an
		// independent test ledger and retains its unconfirmed dispatch.
		for _, fault := range []string{"revoked after SSH probe", "changed marker", "changed payload"} {
			t.Run(fault, func(t *testing.T) {
				attempt := *targets
				attemptPending := ""
				attempt.BeginFile = func(_ context.Context, name string) error { attemptPending = name; return nil }
				attempt.RecordFile = func(context.Context, string) error { t.Fatal("unverified file was recorded"); return nil }
				calls := 0
				attempt.ChunkPermit = GuidedDeliveryPermit{request: request, validate: func(context.Context) error {
					calls++
					switch fault {
					case "revoked after SSH probe":
						if calls == 2 {
							return ErrRecoveryWorkerFenceLost
						}
					case "changed marker":
						attempt.DatabasePayload.MarkerSHA256 = strings.Repeat("f", 64)
					case "changed payload":
						attempt.DatabasePayload.Identity.Inode++
					}
					return nil
				}}
				_, err := transferSplitDatabase(ctx, session, source, m, &attempt, allocation)
				if !errors.Is(err, ErrGuidedDeliveryUnknown) || attemptPending != plan.DatabaseImages[0] || len(source.opened) != 0 {
					t.Fatalf("write not fenced: %v", err)
				}
				direct := guidedDeliveryBinding(request)
				payload := filepath.Join(direct.RootLocator, direct.workspaceLocator(jobID), "payload")
				contents, err := os.ReadDir(payload)
				if err != nil {
					t.Fatal(err)
				}
				if len(contents) != 0 {
					t.Fatal("unauthorized directories or files written")
				}
			})
		}
	}
	scanned = 0
	source.revalidates = 0
	tr, err := transfer()
	boundaryBytes := scanned
	if err != nil {
		t.Fatal(err)
	}
	if insideChecks == 0 {
		t.Fatal("missing live internal authorization checks")
	}
	beforeResume := insideChecks
	t.Logf("pending-file checks=%d, full permits=%d, source revalidations=%d", insideChecks, boundaryBytes/int64(len(point)), source.revalidates)
	if source.revalidates != 4 || len(source.opened) != 2 || !receipts[plan.DatabaseImages[0]] || !receipts["db/app.dump"] {
		t.Fatal("unexpected database source reads")
	}
	if _, err := transfer(); err != nil || len(source.opened) != 2 || insideChecks != beforeResume || scanned <= boundaryBytes {
		t.Fatalf("confirmed transfers must verify without rewriting: %v", err)
	}
	if p := registry.Snapshot(jobID); p == nil || p.TransferConfirmedBytes == nil || *p.TransferConfirmedBytes != archiveBytes+23 || p.TransferredBytes != nil || p.ItemIndex != nil {
		t.Fatal("Y receipt recheck repeated an upload or lost confirmed bytes")
	}
	for _, entry := range m.entriesByPlanItem {
		name := entry.composed.RelativePath
		execution := ordinaryOperationExecution{entry: entry.entry, hasEntry: true}
		execution.handoff.operation.Kind = RecoveryOperationCreate
		execution.handoff.operation.TargetRelativeLocator = guidedPayloadPrefix + name
		execution.handoff.expectation = TargetVerifyExpectation{Kind: TargetPresencePresent, Present: &PresentExpectation{IdentityDigest: entry.entry.ExpectedDigest, Bytes: entry.entry.ExpectedSize}}
		result, x, err := tr.route(execution)
		if err != nil {
			t.Fatalf("route %q: %v", name, err)
		}
		switch name {
		case "db", "db/app.dump":
			if x || !result.observationReturned {
				t.Fatal("database file routed to X")
			}
		case backupsource.InventoryPath, "app/.xirang-volumes/old", "app/.xirang-volumes/old/PG_VERSION":
			if x || result.observationReturned || result.splitRetainedRevision == "" {
				t.Fatal("private inventory or old PG data sent to target")
			}
		default:
			if !x {
				t.Fatalf("missing application file %q", name)
			}
		}
	}
	if archiveBytes == 31 {
		t.Run("all checkpoints", func(t *testing.T) { testSplitCheckpointSequence(t, entries, allocation, tr) })
	}
	var last *GuidedProgress
	for _, item := range allocation.Application {
		if item.Type == "regular" {
			tr.startFile(ctx, int64(item.Size))
			last = registry.Snapshot(jobID)
			tr.confirmFile(ctx, int64(item.Size))
		}
	}
	if len(entries) != 14 || last == nil || last.ItemIndex == nil || *last.ItemIndex != 8 || last.TransferConfirmedBytes == nil {
		t.Fatal("last transfer must expose file 8 for the 14-entry point")
	}
	wire.Operation = "publish"
	wire.Items = allocation.Database
	wire.ExpectedPayloadIdentity = prepared.PayloadIdentity
	got := recoverytarget.Execute(wire)
	if got.Outcome != recoverytarget.Published || got.ItemCount != 6 || got.LogicalBytes != uint64(archiveBytes+23) || got.FidelityLimited {
		t.Fatalf("publication: %+v", got)
	}
	for name, size := range map[string]int64{"db/app.dump": 23, plan.DatabaseImages[0]: archiveBytes} {
		data, err := os.ReadFile(filepath.Join(fixture.root, wire.Name, name))
		if err != nil || string(data) != recoveryExecutionPayload(size) {
			t.Fatalf("wrong published bytes: %v", err)
		}
	}
	return boundaryBytes, chunks
}
