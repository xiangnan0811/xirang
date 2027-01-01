package repository

import (
	"context"
	"errors"
	"reflect"

	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/fileaccess"
)

// pinnedRsyncPoint owns both the authenticated provider tree and the strict
// descriptor used for payload streams. The map never contains a mutable grant.
type pinnedRsyncPoint struct {
	fileaccess.PinnedStrictTree
	tree  *provider.RsyncRecoveryTree
	proof *composedSourceProof
}

func (point *pinnedRsyncPoint) Close() error {
	return errors.Join(point.PinnedStrictTree.Close(), point.tree.Close())
}
func (point *pinnedRsyncPoint) Revalidate(ctx context.Context) error {
	if err := point.PinnedStrictTree.Revalidate(ctx); err != nil {
		return err
	}
	return point.tree.Revalidate(ctx)
}

func pinComposedPoint(ctx context.Context, snapshot rsyncRestoreDurableSnapshot) (*pinnedRsyncPoint, error) {
	if !snapshot.composed || !snapshot.guided {
		return nil, nil
	}
	tree, err := provider.OpenRsyncRecoveryTree(ctx, snapshot.request)
	if err != nil || tree == nil {
		return nil, err
	}
	strict, err := fileaccess.OpenPinnedStrictTree(ctx, fileaccess.Root{Path: tree.Root()}, fileaccess.RootLocator())
	if err != nil {
		_ = tree.Close()
		return nil, err
	}
	point := &pinnedRsyncPoint{PinnedStrictTree: strict, tree: tree}
	manifest, inventory, err := tree.ComposedManifest(ctx)
	if err == nil {
		point.proof, err = validateComposedSourceProof(manifest, inventory)
	}
	if err != nil {
		_ = point.Close()
		return nil, err
	}
	return point, nil
}

type pinnedObservationKey struct{}

// The selection stays bound to its plan even when the filesystem cannot
// support the watched-tree optimization.
func scopedRecoverySource(ctx context.Context) *repositoryRsyncRestoreSource {
	if ctx == nil {
		return nil
	}
	source, _ := ctx.Value(pinnedObservationKey{}).(*repositoryRsyncRestoreSource)
	return source
}

func pinnedObservation(ctx context.Context) *repositoryRsyncRestoreSource {
	s := scopedRecoverySource(ctx)
	if s == nil || s.observation == nil {
		return nil
	}
	return s
}

func (s *repositoryRsyncRestoreSource) WithPinnedRecoveryObservation(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.observation == nil && (!s.snapshot.guided || !s.snapshot.composed) {
		return ctx
	}
	return context.WithValue(ctx, pinnedObservationKey{}, s)
}

// The namespace observer owns and closes this particular borrow, not the
// executor's root handle. Keep closure local to the borrow and check the
// original owner's liveness on every use (including retained contexts).
func (service *Service) resolveObservationSource(ctx context.Context, ref provider.RsyncRestoreSourceRef) (provider.RsyncRestoreSource, error) {
	s := pinnedObservation(ctx)
	if s == nil || s.owner != service || s.ref != ref {
		return service.ResolveRsyncRestoreSource(ctx, ref)
	}
	if !s.live() {
		return nil, provider.ErrRsyncRestoreSourceDrift
	}
	return &repositoryRsyncRestoreSource{owner: service, observation: s.observation, borrowedFrom: s, ref: ref, snapshot: s.snapshot, tree: s.tree, entries: s.entries, ordered: s.ordered, composed: s.composed, revalidateSnapshot: s.revalidateSnapshot}, nil
}

func (s *repositoryRsyncRestoreSource) live() bool {
	for current := s; current != nil; current = current.borrowedFrom {
		if current.closed.Load() {
			return false
		}
	}
	return true
}

func (s *repositoryRsyncRestoreSource) revalidatePinnedPoint(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.live() {
		return provider.ErrRsyncRestoreSourceDrift
	}
	// Never hold the repository snapshot transaction while touching the tree.
	verifyDB := func() error { return s.owner.revalidateRsyncRestoreSnapshot(ctx, s.ref, s.snapshot, s.entries) }
	if err := verifyDB(); err != nil {
		return pinnedPointError(ctx)
	}
	point := s.observation
	scoped := pinnedObservation(ctx)
	if scoped != nil && scoped.observation == point && scoped.ref == s.ref {
		if !scoped.live() || point.Revalidate(ctx) != nil {
			return pinnedPointError(ctx)
		}
	} else {
		// Unscoped first-write, publication and finalization checks always read
		// the actual bytes again. They never replace the original proof.
		if point.PinnedStrictTree.Revalidate(ctx) != nil || point.tree.Verify(ctx) != nil {
			return pinnedPointError(ctx)
		}
	}
	if verifyDB() != nil || !s.live() || point.PinnedStrictTree.Revalidate(ctx) != nil {
		return pinnedPointError(ctx)
	}
	return nil
}

func pinnedPointError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return provider.ErrRsyncRestoreSourceDrift
}

// Scope must agree both with the complete durable selection and with the
// independently reloaded Catalog. A caller cannot widen a subset by borrowing
// a manifest for the same point. Existing DB checks still bracket this call.
func (s *repositoryRsyncRestoreSource) resolveSelection(ctx context.Context, request provider.RsyncComposedSelectionRequest, current provider.RsyncCommittedPointReadRequest, declared []rsyncRestoreDeclaredEntry) ([]provider.RsyncComposedEntry, error) {
	ref := s.ref
	if !s.live() || ref.RepositoryID != request.RepositoryID || ref.RecoveryPointID != request.RecoveryPointID || ref.CatalogGenerationID != request.CatalogGenerationID || ref.SelectionDigest != request.SelectionDigest || ref.SourceRevisionDigest != request.SourceRevisionDigest || ref.ManifestDigest != request.ManifestDigest || s.snapshot.requester != request.RequesterID || len(declared) != len(s.snapshot.declared) {
		return nil, invalidRsyncRestoreSourceRef()
	}
	for i, d := range declared {
		original := s.snapshot.declared[i]
		if original.restore.AssetRef != d.restore.AssetRef || original.restore.Type != d.restore.Type || original.restore.ExpectedDigest != d.restore.ExpectedDigest || original.physicalSize != d.physicalSize || original.path != d.path || original.name != d.name {
			return nil, invalidRsyncRestoreSourceRef()
		}
	}
	if s.observation == nil {
		if !reflect.DeepEqual(s.snapshot.request, current) {
			return nil, invalidRsyncRestoreSourceRef()
		}
		return composedManifestEntries(ctx, current, declared)
	}
	if !s.observation.tree.Matches(current) {
		return nil, invalidRsyncRestoreSourceRef()
	}
	if err := s.observation.Revalidate(ctx); err != nil {
		return nil, pinnedPointError(ctx)
	}
	return composedEntriesFromProof(s.observation.proof, declared)
}
