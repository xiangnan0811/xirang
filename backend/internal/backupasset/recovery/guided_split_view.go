package recovery

import (
	"context"
	"slices"
	"strconv"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
)

// GuidedSplitView is internal to the authorized batch and follow-up callers.
type GuidedSplitView struct {
	ApplicationDirectory                                                     string                    `json:"-"`
	DatabaseNodeID                                                           uint                      `json:"-"`
	DatabaseDirectory, DatabaseNodeRevision, DatabaseCredentialRevision      string                    `json:"-"`
	ApplicationBytes, DatabaseBytes, ApplicationAvailable, DatabaseAvailable uint64                    `json:"-"`
	ApplicationFilesystem, DatabaseFilesystem, AllocationDigest              string                    `json:"-"`
	ApplicationNetwork, DatabaseNetwork                                      recoverytarget.PGNetwork  `json:"-"`
	Plan                                                                     recoverylaunch.SplitPlan  `json:"-"`
	Application, Database                                                    GuidedLaunchEffectReceipt `json:"-"`
	Verified                                                                 bool                      `json:"-"`
	MatchesDatabaseNode                                                      func(model.Node) bool     `json:"-"`
}

func (GuidedSplitView) String() string     { return "[private split recovery evidence]" }
func (v GuidedSplitView) GoString() string { return v.String() }
func splitFilesystem(e splitEndpoint) string {
	return batchFilesystem(e.Filesystem)
}

// Capacity is shared across mount aliases. Keep plan and mount revisions
// separate from this ephemeral node-local grouping key.
func batchFilesystem(fsid uint64) string {
	if fsid == 0 {
		return ""
	}
	return strconv.FormatUint(fsid, 10)
}
func uniqueSplitIDs(ids []string) []string {
	var unique []string
	for _, id := range ids {
		if !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	return unique
}
func (s *splitTarget) observe(ctx context.Context, db *gorm.DB, jobID string, xPublished, yPublished *GuidedPublicationReceipt, xIDs, yIDs []string) (uint64, uint64, error) {
	x, availableX, err := observeSplitEndpoint(ctx, db, s.X, jobID, xPublished, xIDs)
	if err != nil || x != s.X {
		return 0, 0, ErrSplitTargetUnavailable
	}
	y, availableY, err := observeSplitEndpoint(ctx, db, s.Y, jobID, yPublished, yIDs)
	if err != nil || y != s.Y || !recoverytarget.MatchPGNetworks(x.Network, y.Network) {
		return 0, 0, ErrSplitTargetUnavailable
	}
	return availableX, availableY, nil
}
func splitFullFidelity(pub *GuidedPublicationReceipt) bool {
	return pub != nil && pub.FidelityLimited != nil && !*pub.FidelityLimited
}
func (s *splitTarget) serviceEvidence(receipt GuidedLaunchEffectReceipt) (GuidedLaunchEffectReceipt, error) {
	if !matchesGuidedImports(s.Imports, receipt.PGImported) || !validGuidedContainers(receipt.PGContainers, len(s.Imports)) || !validGuidedContainers(receipt.PGIdentities, len(s.Imports)) {
		return GuidedLaunchEffectReceipt{}, ErrSplitTargetUnavailable
	}
	seen := make(map[string]bool)
	for _, svc := range s.Plan.DatabaseServices {
		id := ""
		for i, cmd := range s.Imports {
			if cmd.ProjectPath != svc.ProjectDir || cmd.Service != svc.SourceName {
				continue
			}
			if id != "" && id != receipt.PGContainers[i] {
				return GuidedLaunchEffectReceipt{}, ErrSplitTargetUnavailable
			}
			id = receipt.PGContainers[i]
		}
		if id == "" || seen[id] {
			return GuidedLaunchEffectReceipt{}, ErrSplitTargetUnavailable
		}
		seen[id] = true
		receipt.ServicesEvidence = append(receipt.ServicesEvidence, recoverytarget.LaunchServiceEvidence{Service: svc.Name, ImageID: svc.ImageID, ContainerID: id, NetworkID: s.Y.Network.ID, Started: new(true), Metadata: &recoverytarget.LaunchServiceMetadata{Image: svc.Image, Restart: svc.Restart, Ports: []recoverytarget.LaunchPort{}, Mounts: []recoverytarget.LaunchMount{}}})
	}
	return receipt, nil
}

func LoadGuidedSplit(ctx context.Context, db *gorm.DB, plan model.BackupAssetRecoveryPlan, jobID string) (*GuidedSplitView, error) {
	if plan.DatabaseTargetNodeID == 0 {
		return nil, nil
	}
	s, err := readSplitTarget(ctx, db, plan.ID, plan.DatabaseTargetNodeID)
	if err != nil {
		return nil, err
	}
	if plan.TargetNodeID != s.X.NodeID || plan.SelectionDigest != s.SelectionDigest || plan.RootRevision != s.X.RootRevision {
		return nil, ErrSplitTargetUnavailable
	}
	v := &GuidedSplitView{DatabaseNodeID: s.Y.NodeID, DatabaseDirectory: s.Y.Directory, DatabaseNodeRevision: s.Y.NodeRevision, DatabaseCredentialRevision: s.Y.CredentialRevision, ApplicationBytes: s.X.Bytes, DatabaseBytes: s.Y.Bytes, Plan: s.Plan, AllocationDigest: s.AllocationDigest, ApplicationNetwork: s.X.Network, DatabaseNetwork: s.Y.Network, ApplicationFilesystem: splitFilesystem(s.X), DatabaseFilesystem: splitFilesystem(s.Y), MatchesDatabaseNode: splitNodeMatch(s.Y)}
	v.ApplicationDirectory = s.X.Directory
	var xPub, yPub *GuidedPublicationReceipt
	var xIDs, yIDs []string
	if jobID == "" {
		jobID = plan.ID
	} else {
		d, r, err := completedSplit(ctx, db, plan, jobID, s)
		if err != nil {
			return nil, err
		}
		if d.Phase != "succeeded" || !splitFullFidelity(r.Publication) || !splitFullFidelity(r.Split.Publication) {
			return nil, ErrSplitTargetUnavailable
		}
		xPub, yPub = r.Publication, r.Split.Publication
		v.Application = r.Effects[0]
		v.Database, err = s.serviceEvidence(*r.Database)
		if err != nil {
			return nil, err
		}
		for _, svc := range v.Application.ServicesEvidence {
			xIDs = append(xIDs, svc.ContainerID)
		}
		yIDs = uniqueSplitIDs(v.Database.PGContainers)
	}
	v.ApplicationAvailable, v.DatabaseAvailable, err = s.observe(ctx, db, jobID, xPub, yPub, xIDs, yIDs)
	if err != nil {
		return nil, err
	}
	v.Verified = true
	return v, nil
}

// Readiness describes the current service state. It can recover after an
// initial timeout and is independent of ownership/mode fidelity. Migration
// still goes through completedSplit and requires full fidelity on both sides.
func (s *splitTarget) readinessBound(initial guidedObservationSnapshot) bool {
	r, d, p := initial.receipts, initial.delivery, initial.plan
	if r.Split == nil || r.Split.Pending != "" || !r.Split.Verified || r.Split.TargetDigest != s.digest() || r.Split.Publication == nil || r.Database == nil || r.PendingEffect != nil || len(r.Effects) != 1 || r.Effects[0].SplitNetwork != s.X.Network.ID {
		return false
	}
	if p.TargetNodeID != s.X.NodeID || p.DatabaseTargetNodeID != s.Y.NodeID || p.RootRevision != s.X.RootRevision || p.SelectionDigest != s.SelectionDigest || d.LaunchManifestDigest != s.ManifestDigest || !matchesGuidedImports(s.Imports, r.Database.PGImported) {
		return false
	}
	if _, err := guidedRecheckServices(d, r); err != nil || !s.matchesApplicationPorts(r.Effects[0].ServicesEvidence) {
		return false
	}
	return d.Phase == "succeeded" && initial.job.State == string(JobStateSucceeded) || d.Phase == "failed" && initial.job.FailureCategory == "guided_delivery_failed" && (d.FailureCode == "readiness_timeout" || d.FailureCode == "readiness_failed" || d.FailureCode == "execution_timeout" || d.FailureCode == "unavailable")
}

func completedSplit(ctx context.Context, db *gorm.DB, plan model.BackupAssetRecoveryPlan, jobID string, s *splitTarget) (model.BackupAssetRecoveryDelivery, guidedReceipts, error) {
	var job model.BackupAssetRecoveryJob
	var d model.BackupAssetRecoveryDelivery
	var r guidedReceipts
	if db.WithContext(ctx).Where("id=? AND plan_id=? AND state=? AND plan_binding_digest=?", jobID, plan.ID, JobStateSucceeded, plan.BindingDigest).Take(&job).Error != nil {
		return d, r, ErrSplitTargetUnavailable
	}
	d, ok, err := loadGuidedDeliveryTx(ctx, db, plan, job)
	if err != nil || !ok || d.Phase != "succeeded" || d.PublishedAt == nil || !validDigest(d.PublicationEvidenceDigest) {
		return d, r, ErrSplitTargetUnavailable
	}
	r, err = readGuidedReceipts(d)
	if err != nil || r.Split == nil || r.Split.TargetDigest != s.digest() || r.Split.Pending != "" || r.PendingEffect != nil || !r.Split.Verified || r.Database == nil || r.Inspection == nil || len(r.Effects) != 1 || !guidedAllServicesStarted(d, r) {
		return d, r, ErrSplitTargetUnavailable
	}
	return d, r, nil
}

func VerifyGuidedSplitConnection(ctx context.Context, db *gorm.DB, plan model.BackupAssetRecoveryPlan, jobID string) error {
	s, err := readSplitTarget(ctx, db, plan.ID, plan.DatabaseTargetNodeID)
	if err != nil {
		return err
	}
	_, r, err := completedSplit(ctx, db, plan, jobID, s)
	if err != nil {
		return err
	}
	var ids []string
	for _, service := range r.Effects[0].ServicesEvidence {
		ids = append(ids, service.ContainerID)
	}
	if _, _, err = s.observe(ctx, db, jobID, r.Publication, r.Split.Publication, ids, uniqueSplitIDs(r.Database.PGContainers)); err != nil {
		return err
	}
	var c guidedCredentialCandidate
	validate := func(ctx context.Context) error {
		return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := BindSplitPlan(ctx, tx, plan); err != nil {
				return err
			}
			var err error
			c, err = s.X.credential(ctx, tx, plan.ID, TargetPurposeVerify, time.Now().UTC())
			return err
		})
	}
	if err := validate(ctx); err != nil {
		return err
	}
	wire := guidedFrame(s.X.request(jobID), "launch")
	command := s.verifyCommand(*r.Database, ids)
	wire.Items, wire.Expected, wire.ExpectedPublishedIdentity, wire.Launch = s.ApplicationItems, &r.Inspection.Identity, &r.Publication.Identity, &command
	response, err := runSplitRead(ctx, c, s.X, wire, validate)
	if err != nil {
		return ErrSplitTargetUnavailable
	}
	result, err := guidedLaunchResult(response)
	if err != nil || !verifiedSplitConnection(result, r.Database.PGIdentities) {
		return ErrSplitTargetUnavailable
	}
	return nil
}

func (r guidedReceipts) databasePhase(d model.BackupAssetRecoveryDelivery) string {
	if r.Database != nil {
		return "succeeded"
	}
	if d.Phase == "failed" || d.Phase == "unknown" {
		if r.Split.Pending != "" || r.PendingEffect != nil && r.PendingEffect.Kind == guidedLaunchPGImport {
			return "unknown"
		}
		return "failed"
	}
	if r.PendingEffect != nil && r.PendingEffect.Kind == guidedLaunchPGImport {
		return "starting"
	}
	if r.Split.Publication != nil {
		return "published"
	}
	if r.Split.Pending == "publish" {
		return "publishing"
	}
	return "awaiting_files"
}
