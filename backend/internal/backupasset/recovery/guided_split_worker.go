package recovery

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

var errSplitFileRecorded = errors.New("split file previously confirmed")

type splitFileTargets struct {
	Application, Database []recoverytarget.Item
	DatabaseRequest       GuidedDeliveryRequest
	DatabasePermit        GuidedDeliveryPermit
	ChunkPermit           GuidedDeliveryPermit
	DatabasePayload       GuidedPayloadReceipt
	DatabaseInspection    GuidedDeliveryInspection
	BeginFile, RecordFile func(context.Context, string) error
	Plan                  recoverylaunch.SplitPlan
	Digest                string
}

// Stored in the same encrypted CAS row as the primary delivery. This keeps
// takeover, cancellation and terminal reads atomic across both destinations.
type splitDeliveryReceipt struct {
	TargetDigest, Directory, NetworkID string
	NodeID                             uint
	Pending, ClaimDigest               string
	Marker                             string
	Workspace                          bool
	Inspection                         *GuidedDeliveryInspection
	Payload                            *GuidedPayloadReceipt
	Files                              map[string]bool `json:",omitempty"`
	Publication                        *GuidedPublicationReceipt
	PublicationDigest                  string
	Verified                           bool
	Cleaned                            bool
}

func (s *splitDeliveryReceipt) begin(op, claim string) error {
	if s.Pending != "" {
		return ErrGuidedDeliveryUnknown
	}
	if s.Cleaned && op != "pg_verify" || op == "" || !validDigest(claim) {
		return ErrRecoveryWorkerFenceLost
	}
	s.Pending, s.ClaimDigest = op, claim
	return nil
}
func (s *splitDeliveryReceipt) finish(op, claim string) error {
	if op == "" || s.Pending != op || s.ClaimDigest != claim {
		return ErrRecoveryWorkerFenceLost
	}
	s.Pending, s.ClaimDigest = "", ""
	return nil
}
func validSplitReceipts(r guidedReceipts) bool {
	s := r.Split
	if r.Management != "compose" || r.DatabaseScope != "database" || !validDigest(s.TargetDigest) || s.NodeID == 0 || !ValidGuidedAbsoluteDestination(s.Directory) || !guidedServiceNetwork(s.NetworkID, s.NetworkID) || s.NetworkID == "" || (s.Pending != "") != (s.ClaimDigest != "") || s.Pending != "" && !validDigest(s.ClaimDigest) {
		return false
	}
	if s.Payload != nil && (!s.Workspace || s.Inspection == nil || !validDigest(s.Marker) || !guidedIdentityValid(s.Payload.Identity)) {
		return false
	}
	if s.Publication != nil && (s.Payload == nil || s.Publication.Identity != s.Payload.Identity || !validDigest(s.PublicationDigest)) {
		return false
	}
	if r.Database != nil && (s.Publication == nil || !validGuidedContainers(r.Database.PGIdentities, len(r.Database.PGImported))) {
		return false
	}
	if s.Pending == "pg_verify" && (r.Database == nil || r.PendingEffect != nil || s.Verified || len(r.Effects) != 0) {
		return false
	}
	if s.Verified && r.Database == nil {
		return false
	}
	if r.PendingEffect != nil && r.PendingEffect.Kind == GuidedLaunchComposeUp && !s.Verified {
		return false
	}
	return len(r.Effects) == 0 || len(r.Effects) == 1 && s.Verified && r.Effects[0].SplitNetwork == s.NetworkID
}
func guidedServiceNetwork(splitID, id string) bool {
	if splitID == "" {
		return guidedObjectID(id, false)
	}
	if len(id) != 25 || id != splitID {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}
func (s *splitTarget) accepts(plan model.BackupAssetRecoveryPlan, r GuidedStartRequest) bool {
	return s != nil && plan.DatabaseTargetNodeID == s.Y.NodeID && s.X.NodeID == plan.TargetNodeID && s.SelectionDigest == plan.SelectionDigest && r.Management == "compose" && r.DatabaseScope == "database" && r.LaunchManifestDigest == s.ManifestDigest
}
func (s *splitTarget) request(x GuidedDeliveryRequest) GuidedDeliveryRequest {
	y := s.Y.request(x.JobID)
	y.DatabaseNodeID, y.PlanID, y.PlanBindingDigest = x.DatabaseNodeID, x.PlanID, x.PlanBindingDigest
	y.AttemptID, y.NodeLeaseID, y.WorkerID = x.AttemptID, x.NodeLeaseID, x.WorkerID
	y.AttemptFence, y.NodeFence, y.TransitionRevision = x.AttemptFence, x.NodeFence, x.TransitionRevision
	y.Management, y.LaunchManifestDigest = x.Management, x.LaunchManifestDigest
	y.IntentDigest = framedDigest("xirang/recovery/database-delivery/v1", x.IntentDigest, s.digest())
	return y
}

type splitLaunch struct {
	// Only the committed beginFile revision permits writes to the open stream.
	uploadRevision    uint64
	coordinator       *WorkerCoordinator
	claim             RecoveryWorkerClaim
	x, y              GuidedDeliveryRequest
	target            *splitTarget
	allocation        SplitAllocation
	inspection        GuidedDeliveryInspection
	publication       GuidedPublicationReceipt
	authorizeImport   GuidedDeliveryPermit
	verifyTargets     func(context.Context, GuidedPublicationReceipt, []string) error
	beginConnection   func(context.Context, GuidedLaunchEffectReceipt) error
	confirmConnection func(context.Context, GuidedLaunchEffectReceipt, bool) error
}

func (c *WorkerCoordinator) splitExecution(ctx context.Context, claim RecoveryWorkerClaim, m ordinarySourceMaterialization) (*splitLaunch, error) {
	x := m.snapshot.guidedRequest
	if x.DatabaseNodeID == 0 {
		return nil, nil
	}
	s, err := readSplitTarget(ctx, c.db, x.PlanID, x.DatabaseNodeID)
	if err != nil {
		return nil, err
	}
	a, err := splitMaterializedManifest(m, s.Plan)
	if err != nil || a.Digest != s.AllocationDigest || s.ManifestDigest != x.LaunchManifestDigest || !x.Direct || s.X.NodeID != x.NodeID || s.X.Parent != x.ExpectedParent {
		return nil, ErrRecoverySourceChanged
	}
	imports, err := guidedDatabaseImports(m, a.Database, "database")
	if err != nil || !sameSplitImports(s.Imports, imports) || recoverytarget.ValidateSplitPGImports(s.Plan.DatabaseServices, s.Clients, imports) != nil {
		return nil, ErrRecoverySourceChanged
	}
	return &splitLaunch{coordinator: c, claim: claim, x: x, y: s.request(x), target: s, allocation: a}, nil
}
func sameSplitImports(left, right []recoverytarget.PGImportCommand) bool {
	return len(left) > 0 && slices.EqualFunc(left, right, func(a, b recoverytarget.PGImportCommand) bool {
		return a.Scope == b.Scope && a.Service == b.Service && a.ProjectPath == b.ProjectPath && a.SHA256 == b.SHA256 && slices.Equal(a.RoleEvidence, b.RoleEvidence)
	})
}
func (c *WorkerCoordinator) checkSplitBeforeWrite(ctx context.Context, claim RecoveryWorkerClaim, m ordinarySourceMaterialization) error {
	l, err := c.splitExecution(ctx, claim, m)
	if err != nil || l == nil {
		return err
	}
	var plan model.BackupAssetRecoveryPlan
	if err := c.db.WithContext(ctx).Where("id = ? AND binding_digest = ?", l.x.PlanID, l.x.PlanBindingDigest).Take(&plan).Error; err != nil {
		return ErrRecoveryWorkerFenceLost
	}
	if m.snapshot.pristine {
		if _, err := LoadGuidedSplit(ctx, c.db, plan, ""); err != nil {
			return err
		}
	}
	var d model.BackupAssetRecoveryDelivery
	if err := c.db.WithContext(ctx).Where("job_id=? AND intent_digest=?", claim.JobID, l.x.IntentDigest).Take(&d).Error; err != nil {
		return ErrRecoveryWorkerFenceLost
	}
	r, err := readGuidedReceipts(d)
	if err != nil || r.Split == nil || r.Split.TargetDigest != l.target.digest() {
		return ErrRecoveryWorkerFenceLost
	}
	if r.Split.Pending != "" || r.PendingEffect != nil || r.Split.Publication != nil {
		return ErrGuidedDeliveryUnknown
	}
	if !m.snapshot.pristine {
		current, err := captureRecoveryAuthorityTarget(ctx, c.db, claim, recoveryAuthorityTargetIntent{phase: recoveryAuthorityTargetCheckpointed}, c.now().UTC())
		if err != nil {
			return err
		}
		if !current.splitRemaining.bound {
			return ErrRecoveryWorkerFenceLost
		}
		resume := *l.target
		resume.X.Bytes, resume.X.Inodes = uint64(current.splitRemaining.bytes), uint64(current.splitRemaining.inodes)
		for _, item := range resume.TransferItems {
			if item.FileKey != "" && r.Split.Files[item.FileKey] {
				if item.Bytes < 0 || uint64(item.Bytes) > resume.Y.Bytes || resume.Y.Inodes == 0 {
					return ErrRecoveryWorkerFenceLost
				}
				resume.Y.Bytes -= uint64(item.Bytes)
				resume.Y.Inodes--
			}
		}
		if _, _, err := resume.observe(ctx, c.db, claim.JobID, nil, nil, nil, nil); err != nil {
			return err
		}
	}
	return nil
}
func (l *splitLaunch) transaction(ctx context.Context, write bool, fn func(*guidedReceipts, model.BackupAssetRecoveryDelivery) error) error {
	c := l.coordinator
	transaction := c.guidedEffectTx
	if !write {
		transaction = c.guidedPermitTx
	}
	return transaction(ctx, l.claim, &l.x, func(tx *gorm.DB, _ recoveryAuthorityTargetFacts, d model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
		r, err := readGuidedReceipts(d)
		if err != nil || r.Split == nil || r.Split.TargetDigest != l.target.digest() || r.Split.NodeID != l.y.NodeID {
			return ErrRecoveryWorkerFenceLost
		}
		if err := fn(&r, d); err != nil {
			return err
		}
		if !write {
			return nil
		}
		if !validSplitReceipts(r) {
			return ErrRecoveryWorkerFenceLost
		}
		return saveGuidedDeliveryTx(ctx, tx, d, d.Phase, r, d.PublicationEvidenceDigest, d.PublishedAt, "", c.now().UTC())
	})
}
func (l *splitLaunch) permit(stage string) GuidedDeliveryPermit {
	return GuidedDeliveryPermit{request: l.y, validate: func(ctx context.Context) error {
		return l.transaction(ctx, false, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
			s := r.Split
			if s.Pending != "" && s.ClaimDigest != guidedDispatchClaimDigest(l.claim, l.y) {
				return ErrRecoveryWorkerFenceLost
			}
			if stage == "import" {
				if d.Phase == "starting" && s.Publication != nil && r.Database == nil && r.PendingEffect != nil && r.PendingEffect.Kind == guidedLaunchPGImport && r.EffectClaimDigest == guidedDispatchClaimDigest(l.claim, l.x) {
					return nil
				}
				return ErrRecoveryWorkerFenceLost
			}
			if s.Cleaned {
				return ErrRecoveryWorkerFenceLost
			}
			if stage == "cleanup" && s.Workspace && s.Pending == stage && r.PendingEffect == nil {
				return nil
			}
			if d.Phase != "awaiting_files" || s.Publication != nil {
				return ErrRecoveryWorkerFenceLost
			}
			if stage == "files" && s.Payload != nil && (s.Pending == "" || validDigest(s.Pending)) {
				return nil
			}
			if stage == "inspect" && s.Pending == "" && s.Payload == nil {
				return nil
			}
			if stage == s.Pending && (stage == "workspace" || stage == "prepare" || stage == "publish") {
				return nil
			}
			return ErrRecoveryWorkerFenceLost
		})
	}}
}
func (l *splitLaunch) begin(ctx context.Context, op string) error {
	return l.transaction(ctx, true, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
		if d.Phase != "awaiting_files" || r.Split.Publication != nil {
			return ErrRecoveryWorkerFenceLost
		}
		return r.Split.begin(op, guidedDispatchClaimDigest(l.claim, l.y))
	})
}
func (l *splitLaunch) finish(ctx context.Context, op string, mutate func(*splitDeliveryReceipt)) error {
	return l.transaction(ctx, true, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
		if d.Phase != "awaiting_files" {
			return ErrRecoveryWorkerFenceLost
		}
		if err := r.Split.finish(op, guidedDispatchClaimDigest(l.claim, l.y)); err != nil {
			return err
		}
		if mutate != nil {
			mutate(r.Split)
		}
		return nil
	})
}
func (l *splitLaunch) refused(ctx context.Context, op string, cause error) error {
	if _, unknown := guidedFailureCode(cause); unknown {
		return ErrGuidedDeliveryUnknown
	}
	if err := l.finish(ctx, op, nil); err != nil {
		return err
	}
	return cause
}
func (l *splitLaunch) fileKey(name string) (string, error) {
	_, found := slices.BinarySearchFunc(l.allocation.Database, name, func(item recoverytarget.Item, key string) int {
		if item.Path < key {
			return -1
		}
		if item.Path > key {
			return 1
		}
		return 0
	})
	if !found || name == "" {
		return "", ErrRecoveryWorkerFenceLost
	}
	return framedDigest("xirang/split/file/v1", l.allocation.Digest, name), nil
}
func (l *splitLaunch) beginFile(ctx context.Context, name string) error {
	key, err := l.fileKey(name)
	if err != nil {
		return err
	}
	l.uploadRevision = 0
	var revision uint64
	err = l.transaction(ctx, true, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
		if d.Phase != "awaiting_files" || r.Split.Payload == nil || r.Split.Publication != nil {
			return ErrRecoveryWorkerFenceLost
		}
		if r.Split.Files[key] {
			return errSplitFileRecorded
		}
		revision = d.Revision + 1
		return r.Split.begin(key, guidedDispatchClaimDigest(l.claim, l.y))
	})
	if err == nil {
		l.uploadRevision = revision
	}
	return err
}
func (l *splitLaunch) recordFile(ctx context.Context, name string) error {
	key, err := l.fileKey(name)
	if err != nil {
		return err
	}
	return l.finish(ctx, key, func(s *splitDeliveryReceipt) {
		if s.Files == nil {
			s.Files = make(map[string]bool)
		}
		s.Files[key] = true
	})
}
func (c *WorkerCoordinator) splitFileTargets(ctx context.Context, claim RecoveryWorkerClaim, m ordinarySourceMaterialization) (*splitFileTargets, error) {
	l, err := c.splitExecution(ctx, claim, m)
	if err != nil || l == nil {
		return nil, err
	}
	_, d, r, err := c.guidedReadState(ctx, claim)
	if err != nil || d.Phase != "awaiting_files" || r.Payload == nil || r.Split == nil || r.Split.TargetDigest != l.target.digest() {
		return nil, ErrRecoveryWorkerFenceLost
	}
	s := r.Split
	if s.Pending != "" || s.Publication != nil {
		return nil, ErrGuidedDeliveryUnknown
	}
	if s.Payload == nil {
		if s.Workspace {
			return nil, ErrRecoveryWorkerFenceLost
		}
		inspection, err := c.guidedDelivery.Inspect(ctx, l.permit("inspect"), l.y)
		if err != nil {
			return nil, err
		}
		if !guidedInspectionValid(inspection) || inspection.AvailableBytes < l.y.RequiredBytes {
			return nil, ErrSplitTargetUnavailable
		}
		marker := make([]byte, 32)
		if _, err := rand.Read(marker); err != nil {
			return nil, err
		}
		digest := sha256.Sum256(marker)
		s.Marker = hex.EncodeToString(digest[:])
		transport, ok := c.guidedDelivery.(*guidedTransport)
		if !ok {
			return nil, ErrRecoveryTargetUnavailable
		}
		if err := l.begin(ctx, "workspace"); err != nil {
			return nil, err
		}
		if err := transport.splitWorkspace(ctx, l.permit("workspace"), l.y, marker, nil); err != nil {
			return nil, l.refused(ctx, "workspace", err)
		}
		s.Inspection = &inspection
		if err := l.finish(ctx, "workspace", func(y *splitDeliveryReceipt) { y.Workspace = true; y.Marker = s.Marker; y.Inspection = &inspection }); err != nil {
			return nil, err
		}
		if err := l.begin(ctx, "prepare"); err != nil {
			return nil, err
		}
		payload, err := c.guidedDelivery.Prepare(ctx, l.permit("prepare"), l.y, inspection, s.Marker, nil)
		if err != nil {
			return nil, l.refused(ctx, "prepare", err)
		}
		if err := l.finish(ctx, "prepare", func(y *splitDeliveryReceipt) { y.Payload = &payload }); err != nil {
			return nil, err
		}
		s.Payload = &payload
	}
	s.Payload.MarkerSHA256 = s.Marker
	return &splitFileTargets{
		Application: l.allocation.Application, Database: l.allocation.Database, Plan: l.target.Plan, Digest: l.allocation.Digest,
		DatabaseRequest: l.y, DatabasePermit: l.permit("files"), DatabasePayload: *s.Payload, DatabaseInspection: *s.Inspection,
		BeginFile: l.beginFile, RecordFile: l.recordFile,
		ChunkPermit: GuidedDeliveryPermit{request: l.y, validate: l.validateUploadChunk},
	}, nil
}
func (c *WorkerCoordinator) publishSplitDatabase(ctx context.Context, claim RecoveryWorkerClaim, x GuidedDeliveryRequest, m ordinarySourceMaterialization, r guidedReceipts) (*splitLaunch, error) {
	l, err := c.splitExecution(ctx, claim, m)
	if err != nil || l == nil || l.x != x {
		return nil, ErrRecoveryWorkerFenceLost
	}
	s := r.Split
	if s.Pending != "" || r.PendingEffect != nil {
		return nil, ErrGuidedDeliveryUnknown
	}
	if s.TargetDigest != l.target.digest() || s.Payload == nil || s.Inspection == nil {
		return nil, ErrRecoveryWorkerFenceLost
	}
	l.inspection = *s.Inspection
	if s.Publication == nil {
		for _, item := range l.allocation.Database {
			if item.Type == "regular" {
				key, err := l.fileKey(item.Path)
				if err != nil || !s.Files[key] {
					return nil, ErrRecoveryWorkerFenceLost
				}
			}
		}
		if err := l.begin(ctx, "publish"); err != nil {
			return nil, err
		}
		payload := *s.Payload
		payload.MarkerSHA256 = s.Marker
		receipt, err := c.guidedDelivery.Publish(ctx, l.permit("publish"), l.y, l.inspection, payload, l.allocation.Database)
		if err != nil {
			return nil, l.refused(ctx, "publish", err)
		}
		binding, err := guidedPublicationEvidence(l.y, guidedDispatchClaimDigest(claim, l.y), l.inspection, payload, receipt, l.allocation.Database)
		if err != nil {
			return nil, err
		}
		if err := l.finish(ctx, "publish", func(y *splitDeliveryReceipt) { y.Publication = &receipt; y.PublicationDigest = binding; y.Files = nil }); err != nil {
			return nil, err
		}
		s.Publication = &receipt
	}
	l.publication = *s.Publication
	l.authorizeImport = l.permit("import")
	l.verifyTargets = func(ctx context.Context, pub GuidedPublicationReceipt, ids []string) error {
		_, _, err := l.target.observe(ctx, c.db, x.JobID, &pub, &l.publication, nil, uniqueSplitIDs(ids))
		if err != nil {
			return err
		}
		// The final SSH gate has already observed the full source. The two
		// network probes took time, so re-lock the very same authorization
		// before exec, without another full repository read or a new expiry.
		observed, _ := ctx.Value(guidedPermitEvidenceKey{}).(*observedRecoveryAuthority)
		if observed == nil {
			return nil
		}
		return c.guidedEffectWithObservationTx(ctx, claim, &x, *observed, func(_ *gorm.DB, _ recoveryAuthorityTargetFacts, d model.BackupAssetRecoveryDelivery, _ GuidedDeliveryRequest) error {
			r, err := readGuidedReceipts(d)
			if err != nil || d.Phase != "starting" || r.Split == nil || !r.Split.Verified || r.Split.Pending != "" || r.Database == nil || !slices.Equal(ids, r.Database.PGContainers) || r.PendingEffect == nil || r.PendingEffect.Kind != GuidedLaunchComposeUp || r.EffectClaimDigest != guidedDispatchClaimDigest(claim, x) {
				return ErrRecoveryWorkerFenceLost
			}
			return nil
		})
	}
	l.beginConnection = l.beginProbe
	l.confirmConnection = l.recordConnection
	return l, nil
}

// No remote cleanup is attempted while any mutation is unresolved.
func (c *WorkerCoordinator) cleanupSplitWorkspace(ctx context.Context, claim RecoveryWorkerClaim, x GuidedDeliveryRequest) error {
	if x.DatabaseNodeID == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_, _, r, err := c.guidedReadState(ctx, claim)
	if err != nil {
		return err
	}
	s := r.Split
	if s == nil || s.Cleaned || !s.Workspace || s.Pending != "" || r.PendingEffect != nil {
		return nil
	}
	target, err := readSplitTarget(ctx, c.db, x.PlanID, x.DatabaseNodeID)
	if err != nil {
		return err
	}
	l := splitLaunch{coordinator: c, claim: claim, x: x, y: target.request(x), target: target}
	transport, ok := c.guidedDelivery.(*guidedTransport)
	if !ok {
		return ErrRecoveryTargetUnavailable
	}
	if err := l.transaction(ctx, true, func(r *guidedReceipts, d model.BackupAssetRecoveryDelivery) error {
		if d.Phase != "awaiting_files" || r.PendingEffect != nil || r.Split.Marker != s.Marker || r.Split.PublicationDigest != s.PublicationDigest {
			return ErrRecoveryWorkerFenceLost
		}
		return r.Split.begin("cleanup", guidedDispatchClaimDigest(claim, l.y))
	}); err != nil {
		return err
	}
	if err := transport.splitWorkspace(ctx, l.permit("cleanup"), l.y, nil, s); err != nil {
		return ErrGuidedDeliveryUnknown
	}
	return l.finish(ctx, "cleanup", func(s *splitDeliveryReceipt) { s.Cleaned = true })
}
