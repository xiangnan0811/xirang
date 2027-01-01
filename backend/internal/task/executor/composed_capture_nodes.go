package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

// ComposedNodeResolver resolves a node under the caller's current authorization.
type ComposedNodeResolver func(context.Context, uint) (model.Node, error)

func composedReader(ctx context.Context, task model.Task, source backupsource.Source, nodes ComposedNodeResolver) (model.Task, error) {
	if source.NodeID == 0 {
		return task, nil
	} // v1 only, enforced by Decode
	if nodes == nil {
		return model.Task{}, errors.New("composed node resolver unavailable")
	}
	node, err := nodes(ctx, source.NodeID)
	if err != nil || node.ID != source.NodeID || node.Archived || (node.SSHKeyID != nil && (node.SSHKey == nil || node.SSHKey.ID != *node.SSHKeyID)) {
		return model.Task{}, fmt.Errorf("composed source %q: node unavailable", source.ID)
	}
	task.NodeID, task.Node = node.ID, node
	return task, nil
}

type composedBatch struct {
	task       model.Task
	nodes      ComposedNodeResolver
	resolve    composedResolver
	policy     rsyncconfinement.Policy
	workspace  string
	capture    *ComposedBackupCapture
	originals  map[uint]model.Node
	projects   map[string]*ComposeDiscovery
	baseCounts map[string]int
	releases   []func() error
}

func (b *composedBatch) reader(ctx context.Context, src backupsource.Source) (model.Task, error) {
	task, err := composedReader(ctx, b.task, src, b.nodes)
	if err != nil || src.NodeID == 0 {
		return task, err
	}
	node := task.Node
	if before, ok := b.originals[node.ID]; ok {
		if before.ConfigRevision != node.ConfigRevision || before.Host != node.Host || before.Port != node.Port || before.Username != node.Username || before.UseSudo != node.UseSudo || before.AuthType != node.AuthType || before.Tags != node.Tags || before.PrivateKey != node.PrivateKey || before.Password != node.Password || !sameSourceKey(before.SSHKey, node.SSHKey) {
			return model.Task{}, errors.New("composed source node changed")
		}
	} else {
		b.originals[node.ID] = node
	}
	return task, nil
}

func sameSourceKey(a, b *model.SSHKey) bool {
	if a == nil || b == nil {
		return a == b
	}
	first, second := *a, *b
	first.LastUsedAt, second.LastUsedAt = nil, nil
	first.UpdatedAt = second.UpdatedAt
	return reflect.DeepEqual(first, second)
}

func validApplicationSnapshots(src backupsource.Source, sources []backupsource.Source) bool {
	for _, db := range sources {
		if db.Kind != backupsource.KindSQLite || db.NodeID != src.NodeID {
			continue
		}
		if rel, ok := strings.CutPrefix(db.Path, src.Path+"/"); ok && filepath.Join(src.Output, rel) != db.Output {
			return false
		}
	}
	return true
}

func inspectComposedApplication(ctx context.Context, node model.Node, src backupsource.Source, sources []backupsource.Source, policy rsyncconfinement.Policy, resolve composedResolver) (*ComposeDiscovery, error) {
	if err := policy.ValidateSource(src.Path, "composed source"); err != nil {
		return nil, err
	}
	var app *ComposeDiscovery
	var err error
	if len(policy.SourceRoots) == 0 {
		// Rediscovery must compare the credential's current target with the
		// live container, not substitute our earlier pinned export ID.
		app, err = discoverComposeSource(withComposePGProof(ctx, nil), node, src, sources, resolve)
	}
	if err != nil || (app != nil && (!app.Ready || !validApplicationSnapshots(src, sources))) {
		return app, errors.New("application dependencies unavailable")
	}
	if src.PauseWriters && (len(src.PauseTargets) == 0 || !app.SelectPauseTargets(src.PauseTargets) || len(app.WriterIDs) != len(src.PauseTargets)) {
		return app, errors.New("application pause targets require confirmation")
	}
	if app != nil {
		for _, project := range app.projects {
			for _, rel := range project.PGDataBindPaths {
				if !filepath.IsLocal(rel) || rel == "." || filepath.Clean(rel) != rel {
					return nil, errors.New("invalid database mount")
				}
			}
		}
	}
	return app, validateRecoveryLayout(ctx, node, src, app)
}

func composeSealBudgetExceeded(projects map[string]*ComposeDiscovery) bool {
	var total int64
	for _, app := range projects {
		total += app.sealBytes
	}
	return total > backupsource.MaxSealedTotalBytes
}

func (b *composedBatch) begin(ctx context.Context, cfg backupsource.Config) error {
	b.originals = make(map[uint]model.Node)
	b.projects = make(map[string]*ComposeDiscovery)
	for _, src := range cfg.Sources {
		task, err := b.reader(ctx, src)
		if err != nil {
			return err
		}
		if src.Kind != backupsource.KindPostgres && strings.TrimSpace(task.Node.Host) == "" {
			canonical, err := filepath.EvalSymlinks(src.Path)
			if err != nil || captureOverlap(canonical, filepath.Dir(b.workspace)) || (task.RsyncTarget != "" && captureOverlap(canonical, task.RsyncTarget)) {
				return errors.New("composed local source unavailable or overlaps storage")
			}
		}
		if src.Kind != backupsource.KindFiles {
			continue
		}
		project, err := inspectComposedApplication(ctx, task.Node, src, cfg.Sources, b.policy, b.resolve)
		if err != nil {
			return fmt.Errorf("composed source %q: application dependencies unavailable", src.ID)
		}
		if project != nil {
			b.projects[src.ID] = project
		}
	}
	if composeSealBudgetExceeded(b.projects) {
		return errors.New("sealed configuration exceeds supported size")
	}
	if err := matchRecoveryServices(ctx, b.projects); err != nil {
		return err
	}
	if err := verifySplitDatabase(ctx, b.nodes); err != nil {
		return err
	}
	if !matchesSplitPGProof(ctx, cfg, b.projects) {
		return errRecoverySourceDrift
	}
	if requiresWriterPause(cfg.Sources) {
		probeCtx := withComposePGProof(ctx, b.projects)
		for _, src := range cfg.Sources {
			reader, err := b.reader(probeCtx, src)
			if err != nil {
				return err
			}
			if code, err := checkComposedSource(probeCtx, reader, b.policy, src, cfg.Sources, b.projects[src.ID], true, b.resolve); err != nil {
				var unknown *RemoteExecutionUnknownError
				if errors.As(err, &unknown) {
					return err
				}
				return errors.Join(ctx.Err(), fmt.Errorf("composed source %q: pre-pause check failed (%s)", src.ID, code))
			}
		}
	}
	// Discover and authorize all sources before interrupting a single writer.
	for _, src := range cfg.Sources {
		if !src.PauseWriters {
			continue
		}
		task, err := b.reader(ctx, src)
		if err != nil {
			return err
		}
		// Other sources can take time to inspect. Re-resolve the entire approved
		// set immediately before handing real container IDs to the lease owner.
		current, err := inspectComposedApplication(ctx, task.Node, src, cfg.Sources, b.policy, b.resolve)
		if err != nil || !slices.Equal(current.WriterIDs, b.projects[src.ID].WriterIDs) {
			return errors.New("application pause targets changed")
		}
		release, err := pauseComposedWriters(ctx, task.Node, current.WriterIDs)
		if err != nil {
			return err
		}
		b.releases = append(b.releases, release)
	}
	return nil
}

func captureOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || a == "/" || b == "/" || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (b *composedBatch) resume() error {
	var err error
	for i := len(b.releases) - 1; i >= 0; i-- {
		err = errors.Join(err, b.releases[i]())
	}
	b.releases = nil
	return err
}

func (b *composedBatch) completeSource(ctx context.Context, task model.Task, src backupsource.Source, output string, item *backupsource.InventoryItem) error {
	info, err := os.Lstat(output)
	if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) || (src.Kind != backupsource.KindFiles && (!info.Mode().IsRegular() || info.Size() == 0)) {
		return fmt.Errorf("composed source %q: incomplete output", src.ID)
	}
	if src.Kind == backupsource.KindPostgres {
		return nil
	}
	if len(b.policy.SourceRoots) > 0 {
		// A confined file reader cannot inspect Docker or read additional inputs.
		// Never silently publish recognized application configuration as plaintext.
		if err := rejectConfinedApplication(output); err != nil {
			return err
		}
		return validateApplicationDatabases(ctx, output)
	}
	item.Fidelity, err = sourceFileMetadata(ctx, task.Node, src, output)
	if err != nil {
		return fmt.Errorf("composed source %q: metadata capture failed", src.ID)
	}
	// Before preservation there must be no inherited managed artifacts. In
	// particular a missing original manifest must not turn a generated config
	// containing secrets into an ordinary plaintext file backup.
	for _, entry := range item.Fidelity {
		if recoveryManagedName(filepath.Base(entry.Path)) {
			return errRecoverySourceDrift
		}
	}
	if app := b.projects[src.ID]; app != nil {
		if !info.IsDir() {
			return errors.New("application directory missing")
		}
		before, err := observeComposedVolumes(ctx, task, app, src)
		if err != nil {
			return err
		}
		// PreserveCompose appends volume rows. The source output is user-defined
		// and can itself contain a .xirang-volumes path component.
		if b.baseCounts == nil {
			b.baseCounts = make(map[string]int, len(b.projects))
		}
		b.baseCounts[src.ID] = len(item.Fidelity)
		if err := PreserveCompose(ctx, task.Node, src, output, item, app); err != nil {
			return fmt.Errorf("composed source %q: application preservation failed", src.ID)
		}
		after, err := observeComposedVolumes(ctx, task, app, src)
		if err != nil || !reflect.DeepEqual(before, after) {
			return errors.New("volume namespace changed")
		}
		for _, volume := range after {
			if err := b.capture.mergeSourceEvidence(volume, src); err != nil {
				return err
			}
		}
	}
	if src.Kind == backupsource.KindFiles {
		return validateApplicationDatabases(ctx, output)
	}
	return nil
}

func (b *composedBatch) verifyFileSelection(ctx context.Context, task model.Task, src backupsource.Source, sources []backupsource.Source, output string, selection []backupsource.FileMetadata) error {
	app := b.projects[src.ID]
	baseCount := len(selection)
	if app != nil {
		baseCount = b.baseCounts[src.ID]
	}
	if err := verifySourceMetadata(ctx, task.Node, src, output, selection[:baseCount]); err != nil {
		return fmt.Errorf("composed source %q: metadata changed", src.ID)
	}
	filtered := composedFileSelection(src, sources, app, true)
	if err := verifyComposedFiles(ctx, task, b.policy, filtered, output); err != nil {
		return fmt.Errorf("composed source %q: files changed during capture", src.ID)
	}
	if app == nil {
		return nil
	}
	for dir, project := range app.projects {
		for key, volume := range project.Volumes {
			target := filepath.Join(output, dir, ".xirang-volumes", key)
			origin := backupsource.Source{ID: src.ID, Path: volume, Output: filepath.Join(src.Output, dir, ".xirang-volumes", key), Kind: backupsource.KindFiles}
			var rows []backupsource.FileMetadata
			for _, entry := range selection[baseCount:] {
				if entry.Path == origin.Output || strings.HasPrefix(entry.Path, origin.Output+"/") {
					rows = append(rows, entry)
				}
			}
			if err := verifySourceMetadata(ctx, task.Node, origin, target, rows); err != nil {
				return fmt.Errorf("composed source %q: volume metadata changed", src.ID)
			}
			if err := verifyComposedFiles(ctx, task, b.policy, origin, target); err != nil {
				return fmt.Errorf("composed source %q: volume changed during capture", src.ID)
			}
		}
	}
	return nil
}

func (b *composedBatch) finish(ctx context.Context, cfg backupsource.Config, inventory *backupsource.Inventory) error {
	if err := verifySplitDatabase(ctx, b.nodes); err != nil {
		return err
	}
	metadata := make(map[string][]backupsource.FileMetadata, len(inventory.Sources))
	for _, item := range inventory.Sources {
		metadata[item.ID] = item.Fidelity
	}
	for _, src := range cfg.Sources {
		task, err := b.reader(ctx, src)
		if err != nil {
			return err
		}
		if src.Kind == backupsource.KindPostgres || len(b.policy.SourceRoots) > 0 {
			continue
		}
		output := filepath.Join(b.workspace, "tree", src.Output)
		selection := metadata[src.ID]
		if src.Kind == backupsource.KindSQLite {
			if err := verifySourceMetadata(ctx, task.Node, src, output, selection); err != nil {
				return fmt.Errorf("composed source %q: metadata changed", src.ID)
			}
			continue
		}
		if err := b.verifyFileSelection(ctx, task, src, cfg.Sources, output, selection); err != nil {
			return err
		}
		app, err := inspectComposedApplication(ctx, task.Node, src, cfg.Sources, b.policy, b.resolve)
		if err != nil || !reflect.DeepEqual(app, b.projects[src.ID]) {
			return fmt.Errorf("composed source %q: application changed during capture", src.ID)
		}
	}
	if err := b.resume(); err != nil {
		return err
	}
	for i := range inventory.Sources {
		item := &inventory.Sources[i]
		if app := b.projects[item.ID]; app != nil {
			if err := sealComposedConfigs(filepath.Join(b.workspace, "tree", item.Output), item, app.ConfigPaths); err != nil {
				return fmt.Errorf("composed source %q: configuration protection failed", item.ID)
			}
		}
	}
	return ctx.Err()
}
