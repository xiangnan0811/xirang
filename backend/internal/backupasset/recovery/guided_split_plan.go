package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
)

var ErrSplitTargetUnavailable = errors.New("split recovery prerequisites unavailable")

// Resolve is server-owned. It is never invoked on an idempotent plan replay.
type GuidedDatabaseTarget struct {
	NodeID    uint
	Directory string
	Resolve   func(context.Context) (GuidedSplitSource, error) `json:"-"`
}
type GuidedSplitSource struct {
	Plan           recoverylaunch.SplitPlan      `json:"-"`
	Clients        []recoverytarget.PGClient     `json:"-"`
	Entries        []provider.RsyncComposedEntry `json:"-"`
	ManifestDigest string                        `json:"-"`
}

type splitEndpoint struct {
	NodeID                                                                           uint
	Directory, RootID, LocatorDigest, RootRevision, NodeRevision, CredentialRevision string
	Parent                                                                           recoverytarget.Identity
	Filesystem, Bytes, Inodes                                                        uint64
	Registry                                                                         string
	Network                                                                          recoverytarget.PGNetwork
}

type splitTarget struct {
	TransferItems                                     map[string]splitTransferItem `json:"transfer_items,omitempty"`
	X, Y                                              splitEndpoint
	ManifestDigest, AllocationDigest, SelectionDigest string
	Plan                                              recoverylaunch.SplitPlan
	Clients                                           []recoverytarget.PGClient
	Imports                                           []recoverytarget.PGImportCommand
	ApplicationItems                                  []recoverytarget.Item
}

func (splitTarget) String() string     { return "[private recovery targets]" }
func (s splitTarget) GoString() string { return s.String() }

func (s *splitTarget) digest() string {
	data, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return framedDigest("xirang/recovery/split-target/v1", string(data))
}

// Existing registered roots remain a closed allowlist, including reserves.
func splitRegistry(ctx context.Context, tx *gorm.DB, node uint, parent string) (string, settings.RecoveryTargetRootPolicy, error) {
	registry := settings.NewService(tx)
	roots, err := registry.ListRecoveryTargetRoots(ctx, node)
	var policy settings.RecoveryTargetRootPolicy
	if err != nil {
		return "", policy, ErrRecoveryPlanUnavailable
	}
	if len(roots) == 0 {
		return "", policy, nil
	}
	for _, root := range roots {
		resolved, err := registry.ResolveRecoveryTargetRootTx(ctx, tx, node, root.RootID)
		if err != nil {
			return "", policy, ErrSplitTargetUnavailable
		}
		if resolved.Locator == parent || strings.HasPrefix(parent, resolved.Locator+"/") {
			return framedDigest("xirang/split/registry/v1", root.RootID, resolved.AuthorityRevision, resolved.LocatorDigest, resolved.RootObservationRevision), resolved.Policy, nil
		}
	}
	return "", policy, ErrSplitTargetUnavailable
}
func validateGuidedParent(ctx context.Context, tx *gorm.DB, node uint, parent string, split bool) error {
	if split {
		_, _, err := splitRegistry(ctx, tx, node, parent)
		return err
	}
	roots, err := settings.NewService(tx).ListRecoveryTargetRoots(ctx, node)
	if err != nil || len(roots) != 0 {
		return ErrRecoveryTargetChanged
	}
	return nil
}

func (e splitEndpoint) credential(ctx context.Context, tx *gorm.DB, planID string, purpose TargetPurpose, now time.Time) (guidedCredentialCandidate, error) {
	c, err := captureGuidedCredentialSnapshotTx(ctx, tx, e.NodeID, purpose, now)
	if err != nil || c.revisions.NodeRevision != e.NodeRevision || c.revisions.CredentialRevision != e.CredentialRevision {
		return guidedCredentialCandidate{}, ErrSplitTargetUnavailable
	}
	registry, _, err := splitRegistry(ctx, tx, e.NodeID, path.Dir(e.Directory))
	if err != nil {
		return guidedCredentialCandidate{}, err
	}
	if registry != e.Registry {
		return guidedCredentialCandidate{}, ErrSplitTargetUnavailable
	}
	c.planID, c.rootRevision, c.rootLocatorDigest, c.parentIdentity = planID, e.RootRevision, e.LocatorDigest, e.Parent
	return c, nil
}
func (e splitEndpoint) request(jobID string) GuidedDeliveryRequest {
	leaf := path.Base(e.Directory)
	return GuidedDeliveryRequest{JobID: jobID, NodeID: e.NodeID, NodeRevision: e.NodeRevision, CredentialRevision: e.CredentialRevision, RootID: e.RootID, RootRevision: e.RootRevision, RootLocatorDigest: e.LocatorDigest, RootLocator: path.Dir(e.Directory), Name: leaf, Destination: leaf, Direct: true, ExpectedParent: e.Parent, RequiredBytes: e.Bytes}
}

// Each probe has a private, host-key-checked SSH connection. It may not
// borrow the application helper even if the job and attempt IDs coincide.
func splitProbeNetwork(ctx context.Context, c guidedCredentialCandidate, e splitEndpoint, jobID string, containers []string) (recoverytarget.PGNetwork, error) {
	var empty recoverytarget.PGNetwork
	wire := guidedFrame(e.request(jobID), "pg_network")
	wire.DirectParent = nil
	wire.PGContainers = containers
	result, err := runSplitRead(ctx, c, e, wire, func(ctx context.Context) error {
		return c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return c.revalidateTx(ctx, tx, time.Now().UTC()) })
	})
	if err != nil || result.PGNetwork == nil || result != (recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: recoverytarget.Ready, PGNetwork: result.PGNetwork}) {
		return empty, ErrSplitTargetUnavailable
	}
	return *result.PGNetwork, nil
}

func observeSplitEndpoint(ctx context.Context, db *gorm.DB, e splitEndpoint, jobID string, published *GuidedPublicationReceipt, containers []string) (splitEndpoint, uint64, error) {
	// Plain HTTP requests need not have a deadline. Bound credential capture,
	// physical inspection and network verification without extending a caller's budget.
	ctx, cancel := context.WithTimeout(ctx, guidedCommandTimeout)
	defer cancel()
	var c guidedCredentialCandidate
	var policy settings.RecoveryTargetRootPolicy
	parent, leaf, ok := splitGuidedAbsoluteDestination(e.Directory)
	if !ok {
		return e, 0, ErrSplitTargetUnavailable
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		c, err = captureGuidedCredentialCandidateTx(ctx, tx, e.NodeID, TargetPurposePreflight, time.Now().UTC())
		if err != nil {
			return err
		}
		e.Registry, policy, err = splitRegistry(ctx, tx, e.NodeID, parent)
		return err
	})
	if err != nil {
		return e, 0, ErrSplitTargetUnavailable
	}
	e.NodeRevision, e.CredentialRevision = c.revisions.NodeRevision, c.revisions.CredentialRevision
	obs, err := observeGuidedDirectTargetWithLeafPolicy(ctx, c, parent, leaf, published == nil)
	if err != nil || obs.authenticatedNodeIdentity == "" || !guidedIdentityValid(obs.identity) || obs.filesystemID == 0 || published != nil && (!obs.leafExists || obs.publishedIdentity != published.Identity) {
		return e, 0, ErrSplitTargetUnavailable
	}
	if policy.ReserveBytes < 0 || policy.ReserveInodes < 0 {
		return e, 0, ErrSplitTargetUnavailable
	}
	available := obs.freeBytes - min(obs.freeBytes, uint64(policy.ReserveBytes))
	if published == nil && (available < e.Bytes || obs.freeInodes-min(obs.freeInodes, uint64(policy.ReserveInodes)) < e.Inodes) {
		return e, 0, ErrSplitTargetUnavailable
	}
	e.Parent, e.Filesystem = obs.identity, obs.filesystemID
	e.LocatorDigest, err = settings.RecoveryTargetRootLocatorDigest(e.NodeID, e.RootID, parent)
	if err != nil {
		return e, 0, ErrSplitTargetUnavailable
	}
	e.RootRevision = guidedDirectRootRevision(e.LocatorDigest, e.Parent, obs.authenticatedNodeIdentity)
	e.Network, err = splitProbeNetwork(ctx, c, e, jobID, containers)
	if err != nil {
		return e, 0, ErrSplitTargetUnavailable
	}
	return e, available, nil
}

func splitAllocationMatches(source GuidedSplitSource, request CreatePlanRequest) bool {
	if len(source.Entries) == 0 || len(source.Entries) != len(request.Selection.AssetRefs) || source.Entries[0].Inventory == nil || source.Entries[0].Inventory.Version != 2 || !validDigest(source.ManifestDigest) || len(source.Plan.DatabaseServices) == 0 || len(source.Clients) == 0 {
		return false
	}
	selected := make(map[string]bool, len(source.Entries))
	for _, ref := range request.Selection.AssetRefs {
		selected[ref.EntryID] = true
	}
	for _, entry := range source.Entries {
		if !selected[entry.AssetRef.EntryID] || entry.AssetRef.RecoveryPointID != request.Selection.RecoveryPointID {
			return false
		}
		delete(selected, entry.AssetRef.EntryID)
	}
	return len(selected) == 0
}
func prepareSplitPlan(ctx context.Context, db *gorm.DB, intent CreatePlanIntentRequest, request CreatePlanRequest) (*splitTarget, error) {
	y := intent.DatabaseTarget
	refs := make([]backupasset.AssetRef, len(intent.EntryIDs))
	for i, id := range intent.EntryIDs {
		refs[i] = backupasset.AssetRef{RecoveryPointID: intent.RecoveryPointID, EntryID: id}
	}
	all, err := selectedAllRoots(ctx, db, SourceSelectionRequest{RecoveryPointID: intent.RecoveryPointID, CatalogGenerationID: intent.CatalogGenerationID, AssetRefs: refs})
	if err != nil || !all {
		return nil, ErrSplitTargetUnavailable
	}
	source, err := y.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	if !splitAllocationMatches(source, request) {
		return nil, ErrSplitTargetUnavailable
	}
	allocation, err := SplitManifest(source.Entries, source.Plan)
	if err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	imports, err := guidedSelectedImports(allocation.Database, *source.Entries[0].Inventory, "database")
	if err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	s := &splitTarget{Plan: source.Plan, Clients: source.Clients, Imports: imports, SelectionDigest: request.Selection.SelectionDigest, AllocationDigest: allocation.Digest, ManifestDigest: source.ManifestDigest}
	s.TransferItems = splitTransferItems(source.Entries, allocation)
	if recoverytarget.ValidateSplitPGImports(s.Plan.DatabaseServices, s.Clients, s.Imports) != nil {
		return nil, ErrSplitTargetUnavailable
	}
	s.ApplicationItems, err = recoverytarget.PrepareConfigLaunch(allocation.Application)
	if err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	s.X = splitEndpoint{NodeID: intent.TargetNodeID, Directory: intent.AbsoluteDestination, RootID: intent.TargetRootID}
	s.Y = splitEndpoint{NodeID: y.NodeID, Directory: y.Directory, RootID: guidedDirectRootID(intent.RequesterID, "database:"+intent.IdempotencyKey)}
	s.X.Inodes, s.X.Bytes, err = guidedManifestTotals(allocation.Application)
	if err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	s.Y.Inodes, s.Y.Bytes, err = guidedManifestTotals(allocation.Database)
	if err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	id := request.Selection.RecoveryPointID
	s.X, _, err = observeSplitEndpoint(ctx, db, s.X, id, nil, nil)
	if err != nil {
		return nil, err
	}
	s.Y, _, err = observeSplitEndpoint(ctx, db, s.Y, id, nil, nil)
	if err != nil {
		return nil, err
	}
	if !s.compatiblePlatforms() {
		return nil, ErrSplitTargetUnavailable
	}
	if s.X.RootRevision != request.Plan.Binding.Target.RootRevision || !s.validPair() {
		return nil, ErrSplitTargetUnavailable
	}
	var point model.RecoveryPoint
	if err := db.WithContext(ctx).Where("id=? AND repository_id=? AND state=? AND composed_source=?", intent.RecoveryPointID, intent.RepositoryID, backupasset.RecoveryPointCommitted, true).Take(&point).Error; err != nil {
		return nil, ErrRecoverySourceChanged
	}
	plain, err := secure.DecryptString(point.EncryptedSourceNamespace)
	if err != nil {
		return nil, ErrComposedSourceNamespaceMissing
	}
	ns, err := backupsource.DecodeNamespaceEnvelope(plain)
	if err != nil || ns.RepositoryID != point.RepositoryID || ns.RecoveryPointID != point.ID || !guidedEntriesMatchNamespace(source.Entries, ns.Evidence) || composedNamespaceOverlaps(ns.Evidence, s.Y.Directory, s.Y.Filesystem) || composedNamespaceOverlaps(ns.Evidence, s.X.Directory, s.X.Filesystem) {
		return nil, ErrSplitTargetUnavailable
	}
	if err := s.validateFrames(id, allocation); err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	return s, nil
}
func (s *splitTarget) compatiblePlatforms() bool {
	if len(s.Plan.ApplicationPlatforms) == 0 || len(s.Plan.DatabaseServices) == 0 {
		return false
	}
	for _, platform := range s.Plan.ApplicationPlatforms {
		if platform != s.X.Network.Platform {
			return false
		}
	}
	for _, service := range s.Plan.DatabaseServices {
		if service.Platform != s.Y.Network.Platform {
			return false
		}
	}
	return true
}
func (s *splitTarget) validPair() bool {
	return s != nil && s.X.NodeID != 0 && s.Y.NodeID != 0 && s.X.NodeID != s.Y.NodeID && validDigest(s.ManifestDigest) && validDigest(s.AllocationDigest) && validDigest(s.SelectionDigest) && len(s.Imports) > 0 && recoverytarget.MatchPGNetworks(s.X.Network, s.Y.Network)
}
func persistSplitTarget(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, s *splitTarget) error {
	data, err := json.Marshal(s)
	if err != nil {
		return ErrSplitTargetUnavailable
	}
	row := model.BackupAssetRecoverySplitTarget{PlanID: plan.ID, TargetNodeID: s.Y.NodeID, BindingDigest: plan.BindingDigest, Evidence: string(data), CreatedAt: plan.CreatedAt}
	if err := ValidateSplitTargetTx(ctx, tx, plan, row); err != nil {
		return err
	}
	return StoreSplitTargetTx(tx.WithContext(ctx), row)
}
func decodeSplitTarget(row *model.BackupAssetRecoverySplitTarget, planID string, nodeID uint) (*splitTarget, error) {
	var s splitTarget
	if nodeID == 0 || row == nil || row.PlanID != planID || row.TargetNodeID != nodeID || !validDigest(row.BindingDigest) || json.Unmarshal([]byte(row.Evidence), &s) != nil || s.Y.NodeID != nodeID || !s.validPair() {
		return nil, ErrSplitTargetUnavailable
	}
	return &s, nil
}
func readSplitTarget(ctx context.Context, db *gorm.DB, planID string, nodeID uint) (*splitTarget, error) {
	row, err := LoadSplitTargetTx(db.WithContext(ctx), planID)
	if err != nil {
		return nil, ErrSplitTargetUnavailable
	}
	return decodeSplitTarget(row, planID, nodeID)
}
func ValidateSplitTargetTx(ctx context.Context, tx *gorm.DB, plan model.BackupAssetRecoveryPlan, row model.BackupAssetRecoverySplitTarget) error {
	s, err := decodeSplitTarget(&row, plan.ID, plan.DatabaseTargetNodeID)
	if err != nil || row.BindingDigest != plan.BindingDigest || plan.Endpoint != GuidedPlanEndpoint || s.X.NodeID != plan.TargetNodeID || s.X.RootRevision != plan.RootRevision || s.SelectionDigest != plan.SelectionDigest || s.X.RootID != plan.TargetRootID || path.Dir(s.X.Directory) != plan.EncryptedTargetRootLocator {
		return ErrSplitTargetUnavailable
	}
	for _, e := range []splitEndpoint{s.X, s.Y} {
		if _, err := e.credential(ctx, tx, plan.ID, TargetPurposePreflight, time.Now().UTC()); err != nil {
			return err
		}
	}
	return nil
}
func checkSplitPreflight(ctx context.Context, db *gorm.DB, request RecoveryPreflightRequest) (*GuidedSplitView, error) {
	var plan model.BackupAssetRecoveryPlan
	if err := db.WithContext(ctx).Where("id = ? AND requester_id = ?", request.PlanID, request.RequesterID).Take(&plan).Error; err != nil {
		return nil, ErrRecoveryPreflightConflict
	}
	return LoadGuidedSplit(ctx, db, plan, "")
}
func splitNodeMatch(e splitEndpoint) func(model.Node) bool {
	return func(n model.Node) bool {
		key := ""
		if n.SSHKeyID != nil {
			key = strconv.FormatUint(uint64(*n.SSHKeyID), 10)
		}
		return n.ID == e.NodeID && !n.Archived && framedDigest("xirang/recovery/guided-node-revision/v1", strconv.FormatUint(uint64(n.ID), 10), n.Host, strconv.Itoa(n.Port), n.Username, n.AuthType, key, n.Tags, n.BasePath, n.BackupDir, strconv.FormatBool(n.Archived)) == e.NodeRevision
	}
}
