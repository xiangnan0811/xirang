package recovery

import (
	"context"
	"errors"
	"sync"
	"time"

	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/logger"

	"golang.org/x/crypto/ssh"
	"gorm.io/gorm"
)

type guidedClaimHelperKey struct{}

// guidedClaimHelper owns the exclusive helper transport for one execution claim.
// Its borrowed handles never close the underlying transport.
type guidedClaimHelper struct {
	mu         sync.Mutex
	ctx        context.Context
	claim      RecoveryWorkerClaim
	request    GuidedDeliveryRequest
	binding    recoveryTargetSessionBinding
	helper     guidedHelper
	client     *ssh.Client
	knownHosts [32]byte
	identity   string
	done       chan struct{}
	closed     bool
	unsafe     bool
	stageCount int
}

func withGuidedClaimHelper(ctx context.Context, claim RecoveryWorkerClaim, request GuidedDeliveryRequest) (context.Context, func(bool)) {
	owner := &guidedClaimHelper{ctx: ctx, claim: claim, request: request, binding: guidedDeliveryBinding(request), done: make(chan struct{})}
	go func() {
		select {
		case <-ctx.Done():
			owner.close(true)
		case <-owner.done:
		}
	}()
	return context.WithValue(ctx, guidedClaimHelperKey{}, owner), owner.close
}

func guidedDeliveryBinding(request GuidedDeliveryRequest) recoveryTargetSessionBinding {
	binding := recoveryTargetSessionBinding{PlanID: request.PlanID, PlanBindingDigest: request.PlanBindingDigest,
		NodeID: request.NodeID, NodeRevision: request.NodeRevision, CredentialRevision: request.CredentialRevision,
		RootID: request.RootID, RootRevision: request.RootRevision, RootLocator: request.RootLocator, RootLocatorDigest: request.RootLocatorDigest}
	if request.Direct {
		binding.Direct, binding.DirectLeaf = true, request.Name
		binding.ParentDevice, binding.ParentInode, binding.ParentMountID = request.ExpectedParent.Device, request.ExpectedParent.Inode, request.ExpectedParent.MountID
	}
	binding.bindingDigest = binding.digest()
	return binding
}

func (owner *guidedClaimHelper) matchesWorkspace(binding recoveryTargetSessionBinding, permit TargetWritePermit) bool {
	p := permit.permit
	return binding == owner.binding && p.JobID == owner.claim.JobID && p.AttemptID == owner.claim.AttemptID &&
		p.NodeLeaseID == owner.claim.NodeLeaseID && p.AttemptFence == owner.claim.AttemptFence && p.NodeFence == owner.claim.NodeFence
}

type borrowedGuidedHelper struct {
	owner  *guidedClaimHelper
	helper guidedHelper
}

func (borrowed *borrowedGuidedHelper) Run(ctx context.Context, frame recoveryhelpertransport.Frame, wire recoverytarget.Request, beforeStart func(context.Context) error) ([]byte, error) {
	return borrowed.helper.Run(ctx, frame, wire, beforeStart)
}
func (borrowed *borrowedGuidedHelper) Invalidate() {
	borrowed.owner.mu.Lock()
	defer borrowed.owner.mu.Unlock()
	borrowed.owner.unsafe = true
	borrowed.helper.Invalidate()
}
func (*borrowedGuidedHelper) Close(context.Context) {}

// Known delivery failures leave no uncertain helper execution. Unknown errors,
// cancellation, fence loss and target drift retain the staged objects.
func guidedClaimHelperUnsafe(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrGuidedDeliveryUnknown) ||
		errors.Is(err, ErrRecoveryWorkerFenceLost) || errors.Is(err, errRecoveryWorkerClaimConflict) ||
		errors.Is(err, ErrRecoveryTargetChanged) {
		return true
	}
	// A confirmed destination conflict says nothing about ownership of the
	// private helper. Staged.Close still verifies that identity before removal.
	_, unknown := guidedFailureCode(err)
	return unknown
}

func invalidateBorrowedGuidedHelper(helper guidedHelper) {
	if borrowed, ok := helper.(*borrowedGuidedHelper); ok && borrowed.owner != nil {
		borrowed.Invalidate()
	}
}

func invalidateGuidedClaim(ctx context.Context) {
	if owner, ok := ctx.Value(guidedClaimHelperKey{}).(*guidedClaimHelper); ok && owner != nil {
		owner.mu.Lock()
		owner.unsafe = true
		owner.mu.Unlock()
	}
}

func (owner *guidedClaimHelper) close(unsafe bool) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.closed {
		return
	}
	owner.closed = true
	close(owner.done)
	if owner.helper != nil {
		if unsafe || owner.unsafe || owner.ctx.Err() != nil {
			owner.helper.Invalidate()
		}
		ctx, cancel := context.WithTimeout(context.Background(), guidedCloseTimeout)
		defer cancel()
		owner.helper.Close(ctx)
	}
}

// acquire recaptures credentials and host trust on every borrow. No authority
// or physical parent observation is cached between effect boundaries.
func (owner *guidedClaimHelper) acquire(ctx context.Context, factory *recoveryTargetSessionFactory, binding recoveryTargetSessionBinding, jobID string, frame recoveryhelpertransport.Frame, requireAbsent bool, validate func(context.Context) error) (guidedHelper, error) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.closed || owner.unsafe || owner.ctx.Err() != nil || ctx.Err() != nil || !time.Now().Before(owner.claim.AbsoluteDeadline) ||
		factory == nil || binding != owner.binding || !binding.valid() || jobID != owner.claim.JobID || validate == nil {
		owner.unsafe = true
		return nil, ErrRecoveryTargetUnavailable
	}
	resolver, ok := factory.resolver.(*productionRecoveryTargetNodeSessionResolver)
	if !ok || resolver.db == nil {
		owner.unsafe = true
		return nil, ErrRecoveryTargetUnavailable
	}
	var candidate guidedCredentialCandidate
	err := resolver.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var captureErr error
		candidate, captureErr = capturePersistedGuidedCredentialTx(ctx, tx, binding.PlanID, binding.NodeID, TargetPurposeWrite, time.Now().UTC())
		return captureErr
	})
	if err != nil || candidate.revisions.NodeRevision != binding.NodeRevision || candidate.revisions.CredentialRevision != binding.CredentialRevision ||
		candidate.rootRevision != binding.RootRevision || candidate.rootLocatorDigest != binding.RootLocatorDigest ||
		candidate.parentIdentity != owner.request.ExpectedParent {
		owner.unsafe = true
		return nil, ErrRecoveryTargetUnavailable
	}
	knownHosts, err := guidedKnownHostsDigest()
	if err != nil {
		owner.unsafe = true
		return nil, ErrRecoveryTargetUnavailable
	}
	if owner.helper == nil {
		client, identity, dialErr := dialGuidedDirectSSHWithIdentity(ctx, candidate)
		if dialErr != nil || client == nil {
			return nil, ErrRecoveryTargetUnavailable
		}
		stop := context.AfterFunc(ctx, func() { _ = client.Close() })
		defer stop()
		confirmed, trustErr := guidedKnownHostsDigest()
		if trustErr != nil || confirmed != knownHosts || identity == "" || guidedDirectRootRevision(binding.RootLocatorDigest, owner.request.ExpectedParent, identity) != binding.RootRevision {
			_ = client.Close()
			return nil, ErrRecoveryTargetChanged
		}
		// The direct probe pins and reopens the parent, checks its device,
		// inode and mount ID, and also checks the destination leaf.
		var actual recoverytarget.Identity
		actual, _, _, err = probeGuidedDirectSSH(ctx, client, binding.RootLocator, binding.DirectLeaf, requireAbsent)
		if err == nil && actual != owner.request.ExpectedParent {
			err = ErrRecoveryTargetChanged
		}
		if err == nil {
			err = validate(ctx)
		}
		if err != nil {
			_ = client.Close()
			return nil, err
		}
		owner.stageCount++
		logger.Module("backupasset.recovery").Info().Str("job_id", jobID).Str("attempt_id", owner.claim.AttemptID).Int("stage_count", owner.stageCount).Msg("快捷恢复辅助程序暂存")
		staged, stageErr := recoveryhelpertransport.Stage(ctx, client, frame)
		if stageErr != nil {
			owner.unsafe = true
			return nil, ErrRecoveryTargetUnavailable
		}
		owner.client, owner.identity, owner.knownHosts = client, identity, knownHosts
		owner.helper = &productionGuidedHelper{staged: staged}
	} else {
		stop := context.AfterFunc(ctx, func() { _ = owner.client.Close() })
		defer stop()
		if knownHosts != owner.knownHosts || guidedDirectRootRevision(binding.RootLocatorDigest, owner.request.ExpectedParent, owner.identity) != binding.RootRevision {
			owner.unsafe = true
			return nil, ErrRecoveryTargetChanged
		}
		var actual recoverytarget.Identity
		actual, _, _, err = probeGuidedDirectSSH(ctx, owner.client, binding.RootLocator, binding.DirectLeaf, requireAbsent)
		if err == nil && actual != owner.request.ExpectedParent {
			err = ErrRecoveryTargetChanged
		}
		if err != nil {
			owner.unsafe = true
			return nil, err
		}
	}
	return &borrowedGuidedHelper{owner: owner, helper: owner.helper}, nil
}
