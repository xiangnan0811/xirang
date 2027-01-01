package recovery

import (
	"strconv"
	"time"
)

// These phases are private authority inputs derived from locked job history.
// They never replace the immutable plan/preflight identity.
type recoveryAuthorityTargetPhase uint8

const (
	recoveryAuthorityTargetPreJob recoveryAuthorityTargetPhase = iota
	recoveryAuthorityTargetFreshFirstWrite
	recoveryAuthorityTargetCheckpointed
	recoveryAuthorityTargetCurrentPost
)

type recoveryAuthorityTargetIntent struct {
	splitPostVerified bool
	phase             recoveryAuthorityTargetPhase
	itemID            string
}

type recoveryAuthorityTargetExpectation struct {
	splitRemaining         splitCapacity
	phase                  recoveryAuthorityTargetPhase
	jobID                  string
	jobTransitionRevision  uint64
	chainRevision          string
	historyDigest          string
	workerID               string
	attemptID              string
	attemptFence           uint64
	nodeLeaseID            string
	nodeFence              uint64
	sourceLeaseID          string
	sourceFenceDigest      string
	absoluteDeadline       time.Time
	anchorItemID           string
	anchorOperationDigest  string
	anchorCheckpointID     string
	currentItemID          string
	currentOperationDigest string
	expectedDigest         string
	expectedBytes          int64
}

func (expectation recoveryAuthorityTargetExpectation) verifiesContent(mode TargetMode) bool {
	return mode == TargetModeInPlace && expectation.expectedDigest != "" &&
		(expectation.phase == recoveryAuthorityTargetCheckpointed || expectation.phase == recoveryAuthorityTargetCurrentPost)
}

func (expectation recoveryAuthorityTargetExpectation) valid(mode TargetMode) bool {
	if expectation.phase == recoveryAuthorityTargetPreJob {
		return expectation == (recoveryAuthorityTargetExpectation{})
	}
	if expectation.phase != recoveryAuthorityTargetFreshFirstWrite &&
		expectation.phase != recoveryAuthorityTargetCheckpointed && expectation.phase != recoveryAuthorityTargetCurrentPost {
		return false
	}
	if !validOpaqueID(expectation.jobID) || expectation.jobTransitionRevision == 0 ||
		!validOpaqueRevision(expectation.chainRevision) || !validDigest(expectation.historyDigest) ||
		!validRecoveryWorkerID(expectation.workerID) || !validOpaqueID(expectation.attemptID) || expectation.attemptFence == 0 ||
		!validOpaqueID(expectation.nodeLeaseID) || expectation.nodeFence == 0 ||
		!validOpaqueID(expectation.sourceLeaseID) || !validDigest(expectation.sourceFenceDigest) {
		return false
	}
	if (expectation.currentItemID == "") != (expectation.currentOperationDigest == "") ||
		(expectation.currentItemID != "" && (!validOpaqueID(expectation.currentItemID) || !validDigest(expectation.currentOperationDigest))) {
		return false
	}
	if expectation.phase == recoveryAuthorityTargetFreshFirstWrite && expectation.currentItemID != "" {
		return false
	}
	if expectation.splitRemaining.creditedCurrent && (!expectation.splitRemaining.bound || mode != TargetModeIsolated || expectation.phase != recoveryAuthorityTargetCheckpointed || expectation.currentItemID == "") {
		return false
	}
	if mode == TargetModeIsolated {
		return expectation.phase != recoveryAuthorityTargetCurrentPost && expectation.anchorItemID == "" &&
			expectation.anchorOperationDigest == "" && expectation.anchorCheckpointID == "" &&
			expectation.expectedDigest == "" && expectation.expectedBytes == 0
	}
	if mode != TargetModeInPlace || !validOpaqueID(expectation.anchorItemID) || !validDigest(expectation.anchorOperationDigest) {
		return false
	}
	if expectation.phase == recoveryAuthorityTargetCurrentPost {
		return expectation.currentItemID == expectation.anchorItemID &&
			expectation.currentOperationDigest == expectation.anchorOperationDigest && expectation.anchorCheckpointID == "" &&
			validDigest(expectation.expectedDigest) && expectation.expectedBytes >= 0
	}
	if expectation.anchorCheckpointID == "" {
		return expectation.expectedDigest == "" && expectation.expectedBytes == 0
	}
	return expectation.phase == recoveryAuthorityTargetCheckpointed && validOpaqueID(expectation.anchorCheckpointID) &&
		validDigest(expectation.expectedDigest) && expectation.expectedBytes >= 0
}

func recoveryAuthorityTargetDigest(expectation recoveryAuthorityTargetExpectation) string {
	domain := "xirang/recovery/authority-target-expectation/v1"
	if r := expectation.splitRemaining; r.bound {
		domain = framedDigest("xirang/recovery/split-remaining/v2", strconv.FormatInt(r.bytes, 10), strconv.FormatInt(r.inodes, 10), strconv.FormatBool(r.creditedCurrent))
	}
	return framedDigest(domain,
		strconv.Itoa(int(expectation.phase)), expectation.jobID, strconv.FormatUint(expectation.jobTransitionRevision, 10),
		expectation.chainRevision, expectation.historyDigest, expectation.workerID, expectation.attemptID,
		strconv.FormatUint(expectation.attemptFence, 10), expectation.nodeLeaseID, strconv.FormatUint(expectation.nodeFence, 10),
		expectation.sourceLeaseID, expectation.sourceFenceDigest, expectation.absoluteDeadline.UTC().Format(time.RFC3339Nano), expectation.anchorItemID, expectation.anchorOperationDigest,
		expectation.anchorCheckpointID, expectation.currentItemID, expectation.currentOperationDigest,
		expectation.expectedDigest, strconv.FormatInt(expectation.expectedBytes, 10))
}

// Both an isolated create and its verification use the checkpointed phase.
// Preserve only the credit actually applied to this item, never an inferred
// permission to discount a future write. The locked reload recalculates it.
func (expectation recoveryAuthorityTargetExpectation) intent() recoveryAuthorityTargetIntent {
	return recoveryAuthorityTargetIntent{phase: expectation.phase, itemID: expectation.currentItemID, splitPostVerified: expectation.splitRemaining.creditedCurrent}
}

// Only callers that have already validated the real operation observation may
// request the pending anchor's post-state. New mutation permits use checkpointed.
func recoveryAuthorityVerifiedTargetIntent(handoff interruptedOperationHandoff) recoveryAuthorityTargetIntent {
	intent := recoveryAuthorityTargetIntent{phase: recoveryAuthorityTargetCheckpointed, itemID: handoff.item.ID}
	intent.splitPostVerified = handoff.plan.DatabaseTargetNodeID != 0 && TargetMode(handoff.plan.TargetMode) == TargetModeIsolated && handoff.operation.Kind == RecoveryOperationCreate
	if TargetMode(handoff.plan.TargetMode) == TargetModeInPlace &&
		handoff.operation.TargetRelativeLocator == handoff.plan.EncryptedTargetRelativePath &&
		handoff.operation.TargetPathDigest == handoff.plan.PathDigest &&
		(handoff.operation.Kind == RecoveryOperationCreate || handoff.operation.Kind == RecoveryOperationOverwrite) {
		intent.phase = recoveryAuthorityTargetCurrentPost
	}
	return intent
}

func (recoveryAuthorityTargetExpectation) String() string {
	return "recoveryAuthorityTargetExpectation{redacted}"
}
func (recoveryAuthorityTargetExpectation) GoString() string {
	return "recoveryAuthorityTargetExpectation{redacted}"
}
func (recoveryAuthorityTargetIntent) String() string {
	return "recoveryAuthorityTargetIntent{redacted}"
}
func (recoveryAuthorityTargetIntent) GoString() string {
	return "recoveryAuthorityTargetIntent{redacted}"
}
