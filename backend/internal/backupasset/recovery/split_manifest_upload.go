package recovery

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"strings"

	"xirang/backend/internal/backupasset/provider"
)

// The ordinary writer is bound to X. Never give that writer an entry unless
// the authenticated application projection explicitly includes it.
type splitTransfers struct {
	confirmed   int64
	fileIndex   int
	application map[string]bool
	database    map[string]TargetVerifyObservation
	retained    map[string]bool
	digest      string
}

func (coordinator *WorkerCoordinator) prepareSplitTransfers(ctx context.Context, claim RecoveryWorkerClaim, source provider.RsyncRestoreSource, m ordinarySourceMaterialization) (*splitTransfers, error) {
	if !m.snapshot.guided || m.snapshot.guidedRequest.DatabaseNodeID == 0 {
		return nil, nil
	}
	targets, err := coordinator.splitFileTargets(ctx, claim, m)
	if err != nil {
		return nil, err
	}
	if targets == nil || !m.snapshot.composed || targets.DatabaseRequest.NodeID != m.snapshot.guidedRequest.DatabaseNodeID || !validDigest(targets.Digest) || len(targets.Application) == 0 || len(targets.Database) == 0 {
		return nil, ErrRecoveryWorkerFenceLost
	}
	// splitFileTargets has just recomputed the assignment from these pinned
	// entries and compared its digest with the persisted authorization.
	allocation := SplitAllocation{Application: targets.Application, Database: targets.Database, Digest: targets.Digest}
	req := targets.DatabaseRequest
	binding := guidedDeliveryBinding(req)
	payload := targets.DatabasePayload
	if !binding.valid() || !binding.Direct || req.NodeID == m.snapshot.guidedRequest.NodeID || req.PlanID != m.snapshot.planID || req.JobID != claim.JobID || req.AttemptID != claim.AttemptID || req.AttemptFence != claim.AttemptFence || !validDigest(payload.MarkerSHA256) || !guidedIdentityValid(payload.Identity) || payload.Identity.Device != req.ExpectedParent.Device || payload.Identity.MountID != req.ExpectedParent.MountID || targets.DatabaseInspection.Identity.Root != req.ExpectedParent || targets.DatabaseInspection.Identity.Parent != req.ExpectedParent || targets.BeginFile == nil || targets.RecordFile == nil {
		return nil, ErrRecoveryWorkerFenceLost
	}
	target, ok := coordinator.target.(*recoverySFTPTarget)
	if !ok || target.sessions == nil {
		return nil, ErrRecoveryWorkerFenceLost
	}
	ctx, release, err := beginSplitUpload(ctx, claim)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := targets.DatabasePermit.Validate(ctx, req); err != nil {
		return nil, err
	}
	session, err := target.sessions.Open(ctx, binding, TargetPurposeWrite, req.JobID)
	if err != nil {
		return nil, err
	}
	transfers, err := transferSplitDatabase(ctx, session, source, m, targets, allocation)
	closeErr := session.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, ErrRecoveryTargetUnavailable
	}
	return transfers, nil
}

func transferSplitDatabase(ctx context.Context, session *recoveryTargetSession, source provider.RsyncRestoreSource, m ordinarySourceMaterialization, targets *splitFileTargets, allocation SplitAllocation) (*splitTransfers, error) {
	req := targets.DatabaseRequest
	binding := guidedDeliveryBinding(req)
	client := session.client
	entries := make(map[string]provider.RestoreEntry, len(m.entriesByPlanItem))
	for _, entry := range m.entriesByPlanItem {
		entries[entry.composed.RelativePath] = entry.entry
	}
	transfers := &splitTransfers{application: make(map[string]bool, len(allocation.Application)), database: make(map[string]TargetVerifyObservation, len(allocation.Database)), retained: map[string]bool{}, digest: allocation.Digest}
	for _, item := range allocation.Application {
		transfers.application[item.Path] = true
	}
	// A probe is read-only. Its caller must recheck authority before any
	// mutation, either through the file transaction or the pending-file fence.
	probe := func(permit GuidedDeliveryPermit) error {
		if err := permit.Validate(ctx, req); err != nil {
			return err
		}
		if err := validateGuidedEffectParent(ctx, session.sshClient, binding); err != nil {
			return err
		}
		job := path.Join(binding.RootLocator, binding.workspaceLocator(req.JobID))
		if err := validateRecoveryWorkspaceDirectories(client, binding, path.Dir(job), job); err != nil {
			return err
		}
		marker, _, err := readRecoveryMarkerFile(client, path.Join(job, recoveryWorkspaceMarkerFileName))
		if err != nil {
			return err
		}
		hash := sha256.Sum256(marker)
		if hex.EncodeToString(hash[:]) != targets.DatabasePayload.MarkerSHA256 {
			return ErrRecoveryTargetChanged
		}
		id := targets.DatabasePayload.Identity
		payload := binding
		payload.RootLocator = path.Join(job, "payload")
		payload.ParentDevice, payload.ParentInode, payload.ParentMountID = id.Device, id.Inode, id.MountID
		if err := validateRecoveryCanonicalDirectory(client, payload.RootLocator, true); err != nil {
			return err
		}
		return validateGuidedEffectParent(ctx, session.sshClient, payload)
	}
	validate := func(permit GuidedDeliveryPermit) error {
		if err := probe(permit); err != nil {
			return err
		}
		return permit.Validate(ctx, req)
	}
	// Only between successful BeginFile and RecordFile does the revision
	// identify this exact outstanding write. Keep both sides of the SSH probe
	// fenced, including chmod, rename and temporary-file cleanup.
	validatePending := func() error { return validate(targets.ChunkPermit) }
	// Y has no links, original directories or configuration. Its private
	// parents are created under their first child's durable dispatch.
	for _, item := range allocation.Database {
		if item.Type == "directory" {
			continue
		}
		entry, found := entries[item.Path]
		if !found || item.Type != "regular" || !item.Generated || item.SealedConfig != nil || entry.ExpectedDigest != item.SHA256 || uint64(entry.ExpectedSize) != item.Size {
			return nil, ErrRecoverySourceChanged
		}
		if err := source.Revalidate(ctx); err != nil {
			return nil, err
		}
		// BeginFile performs the full post-probe authorization transaction,
		// including on takeover of an already recorded file.
		if err := probe(targets.DatabasePermit); err != nil {
			return nil, err
		}
		object, err := splitDatabaseObject(binding, req.JobID, item.Path)
		if err != nil {
			return nil, err
		}
		begin := targets.BeginFile(ctx, item.Path)
		recorded := errors.Is(begin, errSplitFileRecorded)
		if begin != nil && !recorded {
			return nil, begin
		}
		var observed TargetVerifyObservation
		if recorded {
			mode := os.FileMode(0o600)
			observed, err = verifyRecoveryPresentRegularFileMode(guidedObserveReadClient(ctx, client), binding, req.JobID, TargetModeIsolated, object, PresentExpectation{IdentityDigest: item.SHA256, Bytes: entry.ExpectedSize}, &mode)
		} else {
			transfers.startFile(ctx, entry.ExpectedSize)
			writeCtx := context.WithValue(ctx, splitUploadPermitKey{}, targets.ChunkPermit)
			observed, err = writeSplitDatabaseFile(writeCtx, client, binding, req.JobID, object, source, entry, validatePending)
		}
		if err != nil {
			return nil, ErrGuidedDeliveryUnknown
		}
		if err := source.Revalidate(ctx); err != nil {
			return nil, err
		}
		if recorded {
			// No pending revision exists on read-only takeover.
			err = validate(targets.DatabasePermit)
		} else {
			err = validatePending()
		}
		if err != nil {
			return nil, ErrGuidedDeliveryUnknown
		}
		if !recorded && targets.RecordFile(ctx, item.Path) != nil {
			return nil, ErrGuidedDeliveryUnknown
		}
		transfers.database[item.Path] = observed
		transfers.confirmFile(ctx, entry.ExpectedSize)
	}
	for _, item := range allocation.Database {
		if item.Path == "" || item.Type != "directory" {
			continue
		}
		object, err := splitDatabaseObject(binding, req.JobID, item.Path)
		if err != nil {
			return nil, err
		}
		observed, err := observeRecoveryStructural(client, binding, req.JobID, object, TargetStructuralExpectation{Kind: TargetEntryDirectory})
		if err != nil {
			return nil, err
		}
		transfers.database[item.Path] = observed
	}
	if err := validate(targets.DatabasePermit); err != nil {
		return nil, err
	}
	for name := range entries {
		if transfers.application[name] {
			continue
		}
		if _, ok := transfers.database[name]; !ok {
			transfers.retained[name] = true
		}
	}
	return transfers, nil
}

type splitUploadPermitKey struct{}

func checkSplitUploadChunk(ctx context.Context) error {
	permit, ok := ctx.Value(splitUploadPermitKey{}).(GuidedDeliveryPermit)
	if !ok {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := permit.Validate(ctx, permit.request); err != nil {
		return err
	}
	return ctx.Err()
}

func (t *splitTransfers) startFile(ctx context.Context, size int64) {
	base := t.confirmed
	guidedTransferItem(ctx, t.fileIndex+1, size, &base)
}

func (t *splitTransfers) confirmFile(ctx context.Context, size int64) {
	t.fileIndex++
	t.confirmed += size
	base := t.confirmed
	guidedTransferItem(ctx, 0, 0, &base)
}

// A replacement attempt rechecks all Y receipts but executes only pending X
// operations. Seed its X base from completed declarations, never from Y-only
// or source-only job rows.
func (t *splitTransfers) resumeApplication(ctx context.Context, m ordinarySourceMaterialization) {
	if t == nil || len(m.snapshot.pendingJobItemIDs) == len(m.entriesByPlanItem) {
		return
	}
	pending := make(map[string]bool, len(m.snapshot.pendingJobItemIDs))
	for _, id := range m.snapshot.pendingJobItemIDs {
		pending[id] = true
	}
	for _, entry := range m.entriesByPlanItem {
		if !pending[entry.declaration.jobItemID] && entry.declaration.displayClass == RecoveryDisplayClassRegular && t.application[entry.composed.RelativePath] {
			t.confirmed += entry.entry.ExpectedSize
			t.fileIndex++
		}
	}
	base := t.confirmed
	guidedTransferItem(ctx, 0, 0, &base)
}

func splitDatabaseObject(binding recoveryTargetSessionBinding, jobID, name string) (TargetObjectRef, error) {
	if !validTargetRelativeLocator(name) {
		return TargetObjectRef{}, ErrRecoverySourceChanged
	}
	locator := binding.workspaceLocator(jobID) + "/" + guidedPayloadPrefix + name
	digest, err := TargetPathDigest(binding.RootID, binding.RootLocatorDigest, locator)
	if err != nil {
		return TargetObjectRef{}, err
	}
	return TargetObjectRef{RootID: binding.RootID, RootLocatorDigest: binding.RootLocatorDigest, PrivateRelativeLocator: locator, TargetPathDigest: digest}, nil
}

func writeSplitDatabaseFile(ctx context.Context, client recoveryTargetSFTPClient, binding recoveryTargetSessionBinding, jobID string, object TargetObjectRef, source provider.RsyncRestoreSource, entry provider.RestoreEntry, validate func() error) (TargetVerifyObservation, error) {
	var empty TargetVerifyObservation
	authority := targetItemWriteAuthority{sessionBinding: binding, jobID: jobID, targetMode: TargetModeIsolated, operation: RecoveryOperationCreate, expectedPrior: ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}}
	if err := validate(); err != nil {
		return empty, err
	}
	parents, err := prepareRecoveryCreateParents(client, binding, authority, object, validate)
	if err != nil {
		return empty, err
	}
	if err := revalidateRecoveryCreateParents(client, binding, authority, object, parents); err != nil {
		return empty, err
	}
	stream, err := source.OpenDeclaredRegular(ctx, entry)
	if err != nil {
		return empty, err
	}
	temp := path.Join(path.Dir(parents.finalPath), recoveryPayloadTempPrefix+rand.Text())
	request := TargetWriteAtomicRequest{Object: object, Content: stream, ExpectedDigest: entry.ExpectedDigest, ExpectedBytes: entry.ExpectedSize}
	// writeRecoveryRegularCreate verifies the final named file after rename.
	written, writeErr := writeRecoveryRegularCreate(ctx, guidedObserveReadClient(ctx, client), binding, authority, object, request, parents, temp, validate)
	if err := errors.Join(writeErr, stream.Close()); err != nil {
		return empty, err
	}
	return TargetVerifyObservation{Kind: TargetPresencePresent, Present: &PresentObservation{Bytes: written.BytesWritten, IdentityDigest: written.IdentityDigest}, ObservedRevision: written.TargetRevision}, nil
}

// Non-application entries never reach the X writer, including on takeover.
func (t *splitTransfers) route(execution ordinaryOperationExecution) (ordinaryOperationResult, bool, error) {
	var result ordinaryOperationResult
	if t == nil {
		return result, true, nil
	}
	name, ok := strings.CutPrefix(execution.handoff.operation.TargetRelativeLocator, guidedPayloadPrefix)
	if !ok || !execution.hasEntry || execution.handoff.operation.Kind != RecoveryOperationCreate || !validTargetRelativeLocator(name) {
		return result, false, ErrRecoveryWorkerFenceLost
	}
	if t.application[name] {
		return result, true, nil
	}
	if observed, ok := t.database[name]; ok {
		if observed.ValidateAgainst(execution.handoff.expectation) != nil {
			return result, false, ErrRecoveryTargetChanged
		}
		result.observation, result.observationReturned = observed, true
		return result, false, nil
	}
	if !t.retained[name] {
		return result, false, ErrRecoveryWorkerFenceLost
	}
	// The committed inventory and retired database data are authenticated by
	// source materialization and its paired revalidations. No target has them.
	// The digest domain already distinguishes this from a target observation.
	result.splitRetainedRevision = framedDigest("xirang/recovery/split-retained/v1", t.digest, name, execution.entry.ExpectedDigest)
	return result, false, nil
}
