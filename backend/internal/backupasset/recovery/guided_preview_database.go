package recovery

import (
	"context"
	"path"

	"gorm.io/gorm"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

// A missing image is not an error when the point supplies its archive. False
// dominates unknown, and only two positive observations prove a cache hit.
func bothObserved(x, y *bool) *bool {
	if x != nil && !*x || y != nil && !*y {
		return new(false)
	}
	if x == nil || y == nil {
		return nil
	}
	return new(true)
}

// The direct SSH preview retains the lowest raw X sample. The independent
// split observations already deducted their reserves. Normalize only the raw
// minimum against the policy bound to X, leaving public AvailableBytes intact.
func (p *GuidedLaunchPreview) observeSplitCapacity(ctx context.Context, db *gorm.DB, split *splitTarget, availableX, availableY uint64) error {
	if p.BatchFilesystem == "" || p.BatchFilesystem != splitFilesystem(split.X) || split.Y.Filesystem == 0 {
		return ErrSplitTargetUnavailable
	}
	var reserve uint64
	if split.X.Registry != "" {
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			registry, policy, err := splitRegistry(ctx, tx, split.X.NodeID, path.Dir(split.X.Directory))
			if err != nil || registry != split.X.Registry || policy.ReserveBytes < 0 {
				return ErrSplitTargetUnavailable
			}
			reserve = uint64(policy.ReserveBytes)
			return nil
		})
		if err != nil {
			return err
		}
	}
	p.BatchAvailable = min(p.BatchAvailable-min(p.BatchAvailable, reserve), availableX)
	p.DatabaseFilesystem, p.DatabaseAvailable = splitFilesystem(split.Y), availableY
	return nil
}

// X runs Compose and the temporary client. Y needs the exact database images
// but no Compose plugin. This probe never connects to an application database.
func previewDatabaseImages(ctx context.Context, db *gorm.DB, target TargetPort, requester uint, initial guidedObservationSnapshot, result *GuidedLaunchPreview) error {
	plan := initial.plan
	split, err := readSplitTarget(ctx, db, plan.ID, plan.DatabaseTargetNodeID)
	if err != nil || !split.compatiblePlatforms() {
		return ErrSplitTargetUnavailable
	}
	availableX, availableY, err := split.observe(ctx, db, plan.ID, nil, nil, nil, nil)
	if err != nil || result.observeSplitCapacity(ctx, db, split, availableX, availableY) != nil {
		return ErrSplitTargetUnavailable
	}
	input := &GuidedPreviewInput{Ports: []GuidedPreviewPort{}}
	for _, svc := range split.Plan.DatabaseServices {
		input.Images = append(input.Images, svc.ImageID)
		input.Platforms = append(input.Platforms, svc.Platform)
		input.Bundled++
	}
	command, err := guidedImageProbeCommand(input, true)
	if err != nil {
		return err
	}
	candidate, err := split.Y.credential(ctx, db, plan.ID, TargetPurposeVerify, guidedObservationNow(target))
	if err != nil {
		return ErrSplitTargetUnavailable
	}
	client, identity, err := dialGuidedDirectSSHWithIdentity(ctx, candidate)
	if err != nil {
		return ErrSplitTargetUnavailable
	}
	defer closeSplitSSH(client)
	if guidedDirectRootRevision(split.Y.LocatorDigest, split.Y.Parent, identity) != split.Y.RootRevision {
		return ErrSplitTargetUnavailable
	}
	var compatible *bool
	_, cached, _, err := runGuidedPreviewSSH(ctx, client, command, &compatible, func(ctx context.Context) error {
		if err := guidedObservationRevalidate(ctx, db, target, requester, initial); err != nil {
			return err
		}
		return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return candidate.revalidateTx(ctx, tx, guidedObservationNow(target)) })
	})
	if err != nil || compatible == nil {
		return ErrSplitTargetUnavailable
	}
	result.ApplicationPorts = new(append([]recoverylaunch.SplitPort{}, split.Plan.ApplicationPorts...))
	result.ApplicationBridgeServices = new(append([]string{}, split.Plan.ApplicationBridgeServices...))
	result.ImagesCached = bothObserved(result.ImagesCached, cached)
	result.PlatformCompatible = bothObserved(result.PlatformCompatible, compatible)
	return nil
}
