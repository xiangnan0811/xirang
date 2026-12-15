package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
)

type claimHelperTestDouble struct {
	mu            sync.Mutex
	runs          int
	invalidations int
	closes        int
	response      []byte
	err           error
	closed        chan struct{}
}

func (h *claimHelperTestDouble) Run(ctx context.Context, _ recoveryhelpertransport.Frame, _ recoverytarget.Request, beforeStart func(context.Context) error) ([]byte, error) {
	if err := beforeStart(ctx); err != nil {
		return nil, recoveryhelpertransport.ErrNotStarted
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs++
	return h.response, h.err
}
func (h *claimHelperTestDouble) Invalidate() { h.mu.Lock(); defer h.mu.Unlock(); h.invalidations++ }
func (h *claimHelperTestDouble) Close(context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closes++
	if h.closed != nil {
		close(h.closed)
	}
}

func TestGuidedClaimBorrowedHelperSurvivesPhaseContexts(t *testing.T) {
	request, permit, inspection, payload, items := guidedTestValues()
	ctx, closeOwner := withGuidedClaimHelper(context.Background(), RecoveryWorkerClaim{}, request)
	owner := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper)
	helper := &guidedTestHelper{}
	helper.run = func(_ context.Context, wire recoverytarget.Request) (recoverytarget.Response, error) {
		switch wire.Operation {
		case "":
			return guidedTestResponse(recoverytarget.Ready), nil
		case "inspect":
			result := guidedTestResponse(recoverytarget.Ready)
			result.Identity, result.AvailableBytes = &inspection.Identity, &inspection.AvailableBytes
			return result, nil
		case "prepare":
			result := guidedTestResponse(recoverytarget.Prepared)
			result.PayloadIdentity = &payload.Identity
			return result, nil
		case "publish":
			result := guidedTestResponse(recoverytarget.Published)
			result.PublishedIdentity, result.ItemCount, result.LogicalBytes = &payload.Identity, 2, 4
			return result, nil
		default:
			t.Fatalf("unexpected operation %q", wire.Operation)
			return recoverytarget.Response{}, nil
		}
	}
	owner.helper = helper
	transport := &guidedTransport{open: func(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, recoveryhelpertransport.Frame, string) (guidedHelper, error) {
		return &borrowedGuidedHelper{owner: owner, helper: helper}, nil
	}}
	if err := runGuidedDirectWorkspace(ctx, &borrowedGuidedHelper{owner: owner, helper: helper}, recoveryhelpertransport.Frame{}, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("workspace: %v", err)
	}
	observed, err := transport.Inspect(ctx, permit, request)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	prepared, err := transport.Prepare(ctx, permit, request, observed, payload.MarkerSHA256, &payload)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if _, err := transport.Publish(ctx, permit, request, observed, prepared, items); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if helper.closed || helper.invalidated || len(helper.requests) != 4 {
		t.Fatalf("helper closed=%v invalidated=%v runs=%d", helper.closed, helper.invalidated, len(helper.requests))
	}
	closeOwner(false)
	closeOwner(false)
	if !helper.closed {
		t.Fatal("claim did not close helper")
	}
}

func TestGuidedClaimReusedHelperValidatesImmediatelyBeforeEveryDispatch(t *testing.T) {
	request, _, _, _, _ := guidedTestValues()
	checks := 0
	revokeAt := 0
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error {
		checks++
		if checks == revokeAt {
			return ErrRecoveryWorkerFenceLost
		}
		return nil
	}}
	response, err := json.Marshal(guidedTestResponse(recoverytarget.Ready))
	if err != nil {
		t.Fatal(err)
	}
	helper := &claimHelperTestDouble{response: response}
	owner := &guidedClaimHelper{helper: helper}
	borrowed := &borrowedGuidedHelper{owner: owner, helper: helper}
	wire := recoverytarget.Request{Operation: "inspect"}
	if _, err := guidedRun(context.Background(), borrowed, permit, request, recoveryhelpertransport.Frame{}, wire); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	if checks != 2 || helper.runs != 1 {
		t.Fatalf("checks=%d runs=%d", checks, helper.runs)
	}
	// Lose authority after the pre-run check, before exec.
	revokeAt = 4
	if _, err := guidedRun(context.Background(), borrowed, permit, request, recoveryhelpertransport.Frame{}, wire); err == nil {
		t.Fatal("dispatch accepted revoked permit")
	}
	if checks != 4 || helper.runs != 1 || !owner.unsafe {
		t.Fatalf("checks=%d runs=%d unsafe=%v", checks, helper.runs, owner.unsafe)
	}
}

func TestGuidedReadOnlyDispatchValidatesOnceImmediatelyBeforeStart(t *testing.T) {
	request, _, _, _, _ := guidedTestValues()
	checks := 0
	revoked := false
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error {
		checks++
		if revoked {
			return ErrRecoveryWorkerFenceLost
		}
		return nil
	}}
	response, err := json.Marshal(guidedTestResponse(recoverytarget.Ready))
	if err != nil {
		t.Fatal(err)
	}
	helper := &claimHelperTestDouble{response: response}
	owner := &guidedClaimHelper{helper: helper}
	borrowed := &borrowedGuidedHelper{owner: owner, helper: helper}
	wire := recoverytarget.Request{Operation: "recheck"}
	if _, err := guidedRun(context.Background(), borrowed, permit, request, recoveryhelpertransport.Frame{}, wire); err != nil {
		t.Fatal(err)
	}
	if checks != 1 || helper.runs != 1 {
		t.Fatalf("read-only dispatch validations=%d runs=%d", checks, helper.runs)
	}
	revoked = true
	if _, err := guidedRun(context.Background(), borrowed, permit, request, recoveryhelpertransport.Frame{}, wire); err == nil {
		t.Fatal("read-only dispatch accepted a revoked permit")
	}
	if checks != 2 || helper.runs != 1 || !owner.unsafe {
		t.Fatalf("revoked validations=%d runs=%d unsafe=%v", checks, helper.runs, owner.unsafe)
	}
}

func TestGuidedReadOnlyExpiredObservationDoesNotInvalidateHelper(t *testing.T) {
	request, _, _, _, _ := guidedTestValues()
	validations := 0
	permit := GuidedDeliveryPermit{request: request, validate: func(context.Context) error {
		validations++
		if validations == 1 {
			return errors.Join(ErrRecoveryTargetUnavailable, errRecoveryTargetObservationExpired)
		}
		return nil
	}}
	response, err := json.Marshal(guidedTestResponse(recoverytarget.Ready))
	if err != nil {
		t.Fatal(err)
	}
	helper := &claimHelperTestDouble{response: response}
	owner := &guidedClaimHelper{helper: helper}
	borrowed := &borrowedGuidedHelper{owner: owner, helper: helper}
	wire := recoverytarget.Request{Operation: "recheck"}
	if _, err := guidedRun(context.Background(), borrowed, permit, request, recoveryhelpertransport.Frame{}, wire); !errors.Is(err, errRecoveryTargetObservationExpired) {
		t.Fatalf("expired observation: %v", err)
	}
	if helper.runs != 0 || owner.unsafe || helper.invalidations != 0 {
		t.Fatal("unstarted read-only check invalidated the helper")
	}
	if _, err := guidedRun(context.Background(), borrowed, permit, request, recoveryhelpertransport.Frame{}, wire); err != nil {
		t.Fatalf("refreshed check: %v", err)
	}
	if helper.runs != 1 || validations != 2 {
		t.Fatalf("runs=%d validations=%d", helper.runs, validations)
	}
}

func TestGuidedClaimWorkspaceMustMatchClaimAndBinding(t *testing.T) {
	claim := RecoveryWorkerClaim{JobID: "job", AttemptID: "attempt", NodeLeaseID: "lease", AttemptFence: 2, NodeFence: 3}
	binding := recoveryTargetSessionBinding{PlanID: "plan", Direct: true, DirectLeaf: "destination"}
	owner := &guidedClaimHelper{claim: claim, binding: binding}
	permit := TargetWritePermit{permit: TargetMutationPermit{JobID: claim.JobID, AttemptID: claim.AttemptID, NodeLeaseID: claim.NodeLeaseID, AttemptFence: claim.AttemptFence, NodeFence: claim.NodeFence}}
	if !owner.matchesWorkspace(binding, permit) {
		t.Fatal("matching claim rejected")
	}
	changed := permit
	changed.permit.NodeFence++
	if owner.matchesWorkspace(binding, changed) {
		t.Fatal("changed lease fence accepted")
	}
	changed = permit
	changed.permit.AttemptID = "other"
	if owner.matchesWorkspace(binding, changed) {
		t.Fatal("different claim accepted")
	}
	binding.DirectLeaf = "other"
	if owner.matchesWorkspace(binding, permit) {
		t.Fatal("different destination accepted")
	}
}

func TestGuidedClaimCleanupDependsOnOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		preserve bool
	}{
		{name: "success"},
		{name: "known readiness timeout", err: GuidedDeliveryFailure{Code: "readiness_timeout"}},
		{name: "known readiness failure", err: GuidedDeliveryFailure{Code: "readiness_failed"}},
		{name: "known rejection", err: GuidedDeliveryFailure{Code: "launch_failed"}},
		{name: "unknown outcome", err: fmt.Errorf("dispatch: %w", ErrGuidedDeliveryUnknown), preserve: true},
		{name: "canceled", err: context.Canceled, preserve: true},
		{name: "deadline", err: context.DeadlineExceeded, preserve: true},
		{name: "lost lease", err: fmt.Errorf("lease: %w", ErrRecoveryWorkerFenceLost), preserve: true},
		{name: "claim conflict", err: errRecoveryWorkerClaimConflict, preserve: true},
		{name: "identity drift", err: ErrRecoveryTargetChanged, preserve: true},
		{name: "confirmed publish conflict", err: GuidedDeliveryFailure{Code: "conflict"}},
		{name: "conflict with identity drift", err: errors.Join(GuidedDeliveryFailure{Code: "conflict"}, ErrRecoveryTargetChanged), preserve: true},
		{name: "unknown joined with known", err: errors.Join(GuidedDeliveryFailure{Code: "unavailable"}, ErrGuidedDeliveryUnknown), preserve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, closeOwner := withGuidedClaimHelper(context.Background(), RecoveryWorkerClaim{}, GuidedDeliveryRequest{})
			owner := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper)
			helper := &claimHelperTestDouble{}
			owner.helper = helper
			closeOwner(guidedClaimHelperUnsafe(tc.err))
			if helper.closes != 1 || (helper.invalidations != 0) != tc.preserve {
				t.Fatalf("closes=%d invalidations=%d preserve=%v", helper.closes, helper.invalidations, tc.preserve)
			}
		})
	}
}

func TestGuidedClaimRetainsHelperWhenRecheckOutcomeIsUnknown(t *testing.T) {
	request, permit, _, _, _ := guidedTestValues()
	ctx, closeOwner := withGuidedClaimHelper(context.Background(), RecoveryWorkerClaim{}, request)
	owner := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper)
	helper := &claimHelperTestDouble{err: recoveryhelpertransport.ErrUnknown}
	owner.helper = helper
	borrowed := &borrowedGuidedHelper{owner: owner, helper: helper}
	if _, err := guidedRun(ctx, borrowed, permit, request, recoveryhelpertransport.Frame{}, recoverytarget.Request{Operation: "recheck"}); !errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("recheck result: %v", err)
	}
	// The readiness caller reports unavailability for a read-only check;
	// the lost helper outcome must still prevent removal.
	closeOwner(guidedClaimHelperUnsafe(GuidedDeliveryFailure{Code: "unavailable"}))
	if helper.closes != 1 || helper.invalidations == 0 {
		t.Fatalf("closes=%d invalidations=%d", helper.closes, helper.invalidations)
	}
}

func TestGuidedClaimRetainsHelperWhenOpenLosesFence(t *testing.T) {
	request, permit, _, _, _ := guidedTestValues()
	permit.validate = func(context.Context) error { return ErrRecoveryWorkerFenceLost }
	ctx, closeOwner := withGuidedClaimHelper(context.Background(), RecoveryWorkerClaim{}, request)
	owner := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper)
	helper := &claimHelperTestDouble{}
	owner.helper = helper
	transport := &guidedTransport{open: func(context.Context, GuidedDeliveryPermit, GuidedDeliveryRequest, recoveryhelpertransport.Frame, string) (guidedHelper, error) {
		t.Fatal("opened after fence loss")
		return nil, nil
	}}
	_, err := guidedOpen(ctx, transport, permit, request, recoveryhelpertransport.Frame{}, "inspect")
	if err == nil {
		t.Fatal("lost fence accepted")
	}
	closeOwner(guidedClaimHelperUnsafe(err))
	if helper.closes != 1 || helper.invalidations == 0 {
		t.Fatalf("closes=%d invalidations=%d", helper.closes, helper.invalidations)
	}
}

func TestGuidedClaimCancellationInvalidatesBeforeClose(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	ctx, closeOwner := withGuidedClaimHelper(parent, RecoveryWorkerClaim{}, GuidedDeliveryRequest{})
	owner := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper)
	helper := &claimHelperTestDouble{closed: make(chan struct{})}
	owner.mu.Lock()
	owner.helper = helper
	owner.mu.Unlock()
	cancel()
	select {
	case <-helper.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled claim did not close helper")
	}
	closeOwner(false)
	helper.mu.Lock()
	defer helper.mu.Unlock()
	if helper.invalidations != 1 || helper.closes != 1 {
		t.Fatalf("invalidations=%d closes=%d", helper.invalidations, helper.closes)
	}
}

func TestGuidedWorkspaceUnknownInvalidatesClaimHelper(t *testing.T) {
	ctx, closeOwner := withGuidedClaimHelper(context.Background(), RecoveryWorkerClaim{}, GuidedDeliveryRequest{})
	owner := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper)
	helper := &claimHelperTestDouble{err: errors.New("lost response")}
	owner.helper = helper
	borrowed := &borrowedGuidedHelper{owner: owner, helper: helper}
	if err := runGuidedDirectWorkspace(ctx, borrowed, recoveryhelpertransport.Frame{}, func(context.Context) error { return nil }); !errors.Is(err, ErrGuidedDeliveryUnknown) {
		t.Fatalf("unknown result: %v", err)
	}
	if !owner.unsafe {
		t.Fatal("unknown workspace outcome did not invalidate claim ownership")
	}
	closeOwner(false)
	if helper.invalidations == 0 || helper.closes != 1 {
		t.Fatalf("invalidations=%d closes=%d", helper.invalidations, helper.closes)
	}
}
