package runtime

import (
	"context"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/catalog"
	"xirang/backend/internal/backupasset/content"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/recovery"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/task"
	"xirang/backend/internal/task/executor"
)

// Scope facts are private. They never travel through the request or response.
type followupScope struct {
	config          backupsource.Config
	configs         map[string][]string
	volumes         map[string][]string
	services        map[string]string
	pgContainers    map[uint]string
	databaseSources map[string]string
}

func (r *Runtime) resolveFollowupScope(ctx context.Context, actor content.DeliveryActor, session content.DeliverySession, plan model.BackupAssetRecoveryPlan, delivery GuidedRecoveryDeliveryView, point catalog.RecoveryPointView, action, revision string, out *task.RecoveryFollowupSource) error {
	db := r.guidedReadDB().WithContext(ctx)
	var original model.Task
	if err := db.Select("id, node_id, executor_type, executor_config, rsync_source, backup_sources_json, updated_at, policy_id, archived_at, depends_on_task_id").First(&original, out.TaskID).Error; err != nil {
		return recovery.ErrRecoveryAPIUnavailable
	}
	if task.TaskRevision(original) != revision {
		return backupasset.ErrConflict
	}
	if action == "migrate" && (original.ArchivedAt != nil || original.PolicyID != nil || original.DependsOnTaskID != nil || delivery.FidelityLimited) {
		return task.ErrFollowupScope
	}
	snapshot, err := loadGuidedPlanSnapshot(ctx, db, actor.UserID, plan.ID)
	if err != nil {
		return err
	}
	if action == "migrate" {
		out.WholePoint = r.wholeBatchSelection(ctx, actor, plan, point, snapshot)
		if !out.WholePoint {
			return task.ErrFollowupScope
		}
	}
	refs := make([]backupasset.AssetRef, len(snapshot.items))
	for i, item := range snapshot.items {
		refs[i] = backupasset.AssetRef{RecoveryPointID: plan.RecoveryPointID, EntryID: item.EntryID}
	}
	if !point.ComposedSource {
		if original.ExecutorType != "rsync" || original.BackupSourcesJSON != "" || delivery.StartRequested || delivery.DatabaseStatus == "imported" || original.PolicyID != nil {
			return task.ErrFollowupScope
		}
		var names []string
		if err := db.Table("catalog_entries AS e").Joins("JOIN backup_asset_recovery_plan_items i ON i.entry_id=e.entry_id AND i.catalog_generation_id=e.generation_id AND i.recovery_point_id=e.recovery_point_id").Where("i.plan_id = ?", plan.ID).Pluck("e.name", &names).Error; err != nil {
			return recovery.ErrRecoveryAPIUnavailable
		}
		if len(names) != len(refs) || slices.ContainsFunc(names, protectedOutput) {
			return task.ErrFollowupScope
		}
		if action == "migrate" {
			cfg, err := task.ParseRsyncPublicationConfigV1(original.ExecutorConfig)
			if err != nil || cfg.PublicationMode != backupasset.PublicationVersionedFullCopy && cfg.PublicationMode != backupasset.PublicationVersionedHardlink || !point.SourceProofStored || point.ProducingNodeID != original.NodeID {
				return task.ErrFollowupScope
			}
			var captured model.RecoveryPoint
			if err := db.Select("id,repository_id,producing_task_id,producing_task_run_id,encrypted_rsync_namespace").First(&captured, "id = ?", point.ID).Error; err != nil || !matchesVersionedSource(captured, original) {
				return task.ErrFollowupScope
			}
			out.VersionMode = cfg.PublicationMode
			out.VerifySources = func(ctx context.Context) (map[uint]time.Time, error) {
				if r.contentSession.Validate(ctx, session) != nil {
					return nil, backupasset.ErrForbidden
				}
				var links int64
				err := db.WithContext(ctx).Model(&model.TaskRepositoryLink{}).Where("task_id=? AND repository_id=? AND publication_mode=? AND unlinked_at IS NULL", original.ID, plan.RepositoryID, cfg.PublicationMode).Count(&links).Error
				if err != nil || links != 1 {
					return nil, task.ErrFollowupScope
				}
				return nil, nil
			}
		}
		return nil
	}
	if r.repository == nil || original.ExecutorType != backupsource.ExecutorType {
		return task.ErrFollowupScope
	}
	entries, err := r.repository.ResolveRsyncComposedSelection(ctx, provider.RsyncComposedSelectionRequest{RequesterID: actor.UserID, RepositoryID: plan.RepositoryID, RecoveryPointID: plan.RecoveryPointID, CatalogGenerationID: plan.CatalogGenerationID, SelectionDigest: plan.SelectionDigest, SourceRevisionDigest: plan.SourceRevisionDigest, ManifestDigest: point.ManifestDigest, AssetRefs: refs})
	if err != nil {
		return task.ErrFollowupScope
	}
	if _, err := recovery.ValidateComposedRecoveryEntries(entries, refs); err != nil || len(entries) == 0 || entries[0].Inventory == nil {
		return task.ErrFollowupScope
	}
	inventory := *entries[0].Inventory
	if action == "create" {
		if delivery.StartRequested {
			return task.ErrFollowupScope
		}
		for _, entry := range entries {
			if entry.SealedConfig != nil || protectedOutput(path.Base(entry.RelativePath)) {
				return task.ErrFollowupScope
			}
			for _, item := range inventory.Sources {
				if item.Kind != backupsource.KindFiles && item.Output == entry.RelativePath {
					return task.ErrFollowupScope
				}
			}
		}
		return nil
	}
	var detection GuidedRecoveryLaunchDetection
	var retiredVolumes []string
	if delivery.StartRequested {
		if delivery.AppStarted == nil || !*delivery.AppStarted || delivery.Management != "compose" || delivery.ProjectName == "" || len(delivery.Services) == 0 {
			return task.ErrFollowupScope
		}
		if plan.DatabaseTargetNodeID != 0 {
			delivery, retiredVolumes, err = r.splitFollowupApplication(ctx, plan, delivery, entries, inventory, out)
		} else {
			out.Evidence, err = r.followupApplication(ctx, actor.UserID, delivery, out.Directory)
		}
		if err != nil {
			return err
		}
		detection, err = r.guidedPlanLaunchDetection(ctx, actor, session, plan.ID)
		if err != nil {
			return task.ErrFollowupScope
		}
	}
	scope, err := rebuildScope(original.BackupSourcesJSON, *out, inventory, entries, delivery, detection.previewServices)
	if err != nil {
		return err
	}
	if len(retiredVolumes) > 0 {
		scope.excludeRetiredVolumes(retiredVolumes)
	}
	if err := r.bindFollowupCredentials(ctx, &scope); err != nil {
		return err
	}
	if len(scope.pgContainers) > 0 {
		out.Evidence.PGCredentials = scope.pgContainers
		out.Evidence.DatabaseSources = scope.databaseSources
	}
	out.MappedSources, err = backupsource.Encode(scope.config)
	if err != nil {
		return task.ErrFollowupScope
	}
	out.VerifySources = func(ctx context.Context) (map[uint]time.Time, error) {
		if r.contentSession.Validate(ctx, session) != nil {
			return nil, backupasset.ErrForbidden
		}
		if plan.DatabaseTargetNodeID != 0 {
			if err := recovery.VerifyGuidedSplitConnection(ctx, db, plan, delivery.JobID); err != nil {
				return nil, task.ErrFollowupScope
			}
		}
		return r.probeFollowup(ctx, *out, scope)
	}
	if out.Evidence.DatabaseNodeID != 0 {
		out.RecheckSplit = func(ctx context.Context) error {
			if r.contentSession.Validate(ctx, session) != nil {
				return backupasset.ErrForbidden
			}
			// After export recheck the exact X/Y membership and credentials.
			// No additional application login or database export is needed.
			current, err := recovery.LoadGuidedSplit(ctx, db, plan, delivery.JobID)
			if err != nil || current == nil || !current.Verified || current.ApplicationNetwork != out.SplitNetwork.Application || current.DatabaseNetwork != out.SplitNetwork.Database || current.AllocationDigest != out.SplitNetwork.AllocationDigest {
				return task.ErrFollowupScope
			}
			return r.contentSession.Validate(ctx, session)
		}
	}
	return nil
}

func matchesVersionedSource(point model.RecoveryPoint, original model.Task) bool {
	if point.EncryptedRsyncNamespace == nil || point.ProducingTaskID == nil || point.ProducingTaskRunID == nil || !secure.IsEncrypted(*point.EncryptedRsyncNamespace) {
		return false
	}
	raw, err := secure.DecryptString(*point.EncryptedRsyncNamespace)
	if err != nil {
		return false
	}
	env, err := backupsource.DecodeNamespaceEnvelope(raw)
	if err != nil || env.TaskID != original.ID || env.TaskID != *point.ProducingTaskID || env.TaskRunID != *point.ProducingTaskRunID || env.RepositoryID != point.RepositoryID || env.RecoveryPointID != point.ID || len(env.Evidence.Operands) != 1 {
		return false
	}
	op := env.Evidence.Operands[0]
	return op.Kind == backupsource.KindFiles && path.IsAbs(original.RsyncSource) && path.Clean(original.RsyncSource) == op.Path
}

func protectedOutput(name string) bool {
	name = strings.ToLower(name)
	return recoverylaunch.IsManifest(name) || name == ".env" || strings.HasPrefix(name, ".env.") || strings.HasPrefix(name, ".xirang-") || strings.HasSuffix(name, ".dump") || strings.HasSuffix(name, ".sql")
}

// Only file and SQLite outputs become paths. A PostgreSQL output is an
// archive; the successor must instead connect to the proven live database.
func rebuildScope(raw string, out task.RecoveryFollowupSource, inv backupsource.Inventory, entries []provider.RsyncComposedEntry, delivery GuidedRecoveryDeliveryView, services []guidedPreviewService) (followupScope, error) {
	var empty followupScope
	cfg, err := backupsource.Decode(raw)
	if err != nil || len(cfg.Sources) != len(inv.Sources) || cfg.Version != inv.Version {
		return empty, task.ErrFollowupScope
	}
	s := followupScope{config: cfg, configs: map[string][]string{}, volumes: map[string][]string{}, services: map[string]string{}, pgContainers: map[uint]string{}}
	s.config.Version = 2
	byID := map[string]backupsource.InventoryItem{}
	for _, item := range inv.Sources {
		if !item.Verified {
			return empty, task.ErrFollowupScope
		}
		byID[item.ID] = item
	}
	byPath := make(map[string]provider.RsyncComposedEntry, len(entries))
	for _, e := range entries {
		byPath[e.RelativePath] = e
	}
	for _, svc := range delivery.Services {
		if svc.Name == "" || svc.ContainerID == "" || s.services[svc.Name] != "" {
			return empty, task.ErrFollowupScope
		}
		s.services[svc.Name] = svc.ContainerID
	}
	if len(s.services) != len(services) {
		return empty, task.ErrFollowupScope
	}
	imports := map[string]string{}
	for name, digests := range out.Evidence.PGDigests {
		if s.services[name] == "" || len(digests) == 0 {
			return empty, task.ErrFollowupScope
		}
		for _, digest := range digests {
			if imports[digest] != "" {
				return empty, task.ErrFollowupScope
			}
			imports[digest] = name
		}
	}
	for i := range s.config.Sources {
		src := &s.config.Sources[i]
		item, ok := byID[src.ID]
		entry, present := byPath[src.Output]
		if !ok || !present || item.Output != src.Output || item.Kind != src.Kind || src.PauseWriters {
			return empty, task.ErrFollowupScope
		}
		src.NodeID = out.NodeID
		if src.Kind == backupsource.KindPostgres && out.Evidence.DatabaseNodeID != 0 {
			src.NodeID = out.Evidence.DatabaseNodeID
		}
		switch src.Kind {
		case backupsource.KindFiles, backupsource.KindSQLite:
			src.Path = path.Join(out.Directory, item.Output)
			if src.Kind == backupsource.KindFiles && entry.Type != backupasset.CatalogEntryDirectory && (entry.Type != backupasset.CatalogEntryFile || protectedOutput(path.Base(entry.RelativePath)) || entry.SealedConfig != nil) {
				return empty, task.ErrFollowupScope
			}
			if src.Kind == backupsource.KindSQLite && entry.Type != backupasset.CatalogEntryFile {
				return empty, task.ErrFollowupScope
			}
			for _, name := range item.SealedConfigs {
				relative, inside := strings.CutPrefix(name, item.Output+"/")
				if !inside || byPath[name].SealedConfig == nil || len(services) == 0 {
					return empty, task.ErrFollowupScope
				}
				s.configs[src.ID] = append(s.configs[src.ID], relative)
			}
			slices.Sort(s.configs[src.ID])
			for _, e := range entries {
				rel, inside := strings.CutPrefix(e.RelativePath, item.Output+"/")
				if !inside {
					continue
				}
				base := path.Base(rel)
				if base != ".xirang-volumes" && base != ".xirang-images" && (protectedOutput(base) || e.SealedConfig != nil) && !slices.Contains(s.configs[src.ID], rel) {
					return empty, task.ErrFollowupScope
				}
				if path.Base(rel) == ".xirang-volumes" || path.Base(rel) == ".xirang-images" {
					if len(s.configs[src.ID]) == 0 || e.Type != backupasset.CatalogEntryDirectory {
						return empty, task.ErrFollowupScope
					}
				}
				if path.Base(path.Dir(rel)) == ".xirang-volumes" {
					if e.Type != backupasset.CatalogEntryDirectory || len(services) == 0 {
						return empty, task.ErrFollowupScope
					}
					s.volumes[src.ID] = append(s.volumes[src.ID], rel)
				}
			}
			slices.Sort(s.volumes[src.ID])
		case backupsource.KindPostgres:
			if delivery.DatabaseStatus != "imported" || item.PGRoleEvidence == "" || entry.Type != backupasset.CatalogEntryFile {
				return empty, task.ErrFollowupScope
			}
			evidence, err := backupsource.OpenSealedConfig(item.Output, []byte(item.PGRoleEvidence))
			var proof struct {
				Digest string `json:"digest"`
				Roles  struct {
					Database string `json:"database"`
				} `json:"roles"`
			}
			if err != nil || json.Unmarshal(evidence, &proof) != nil || proof.Digest != entry.ContentDigest || proof.Roles.Database != src.Database {
				return empty, task.ErrFollowupScope
			}
			container := ""
			for _, svc := range services {
				if svc.name != imports[entry.ContentDigest] {
					continue
				}
				if container != "" || s.services[svc.name] == "" {
					return empty, task.ErrFollowupScope
				}
				container = recoverylaunch.ComposeContainerName(delivery.ProjectName, recoverylaunch.ComposeService{Name: svc.name, ContainerName: svc.containerName})
			}
			if out.Evidence.DatabaseNodeID != 0 {
				name := imports[entry.ContentDigest]
				if src.NodeID == out.NodeID || out.Evidence.DatabaseServiceIDs[name] == "" {
					return empty, task.ErrFollowupScope
				}
				if s.databaseSources == nil {
					s.databaseSources = make(map[string]string)
				}
				s.databaseSources[src.ID] = name
			}
			if container == "" || (s.pgContainers[src.CredentialID] != "" && s.pgContainers[src.CredentialID] != container) {
				return empty, task.ErrFollowupScope
			}
			s.pgContainers[src.CredentialID] = container
			delete(imports, entry.ContentDigest)
		default:
			return empty, task.ErrFollowupScope
		}
	}
	if len(imports) != 0 {
		return empty, task.ErrFollowupScope
	}
	return s, nil
}

// Only an existing, unambiguous credential for the imported container may
// replace a source reference. Never mutate the credential or its old owners.
func (r *Runtime) bindFollowupCredentials(ctx context.Context, scope *followupScope) error {
	if len(scope.pgContainers) == 0 {
		return nil
	}
	wanted, err := task.RecoveryCredentialIDs(r.guidedReadDB().WithContext(ctx), scope.pgContainers)
	if err != nil {
		return err
	}
	bound := map[uint]string{}
	for i := range scope.config.Sources {
		src := &scope.config.Sources[i]
		if src.Kind != backupsource.KindPostgres {
			continue
		}
		name := scope.pgContainers[src.CredentialID]
		id := wanted[name]
		if id == 0 {
			return task.ErrFollowupScope
		}
		src.CredentialID = id
		bound[id] = name
	}
	scope.pgContainers = bound
	return nil
}

func (r *Runtime) probeFollowup(ctx context.Context, out task.RecoveryFollowupSource, scope followupScope) (map[uint]time.Time, error) {
	budget := 30 * time.Second
	if out.Evidence.DatabaseNodeID != 0 {
		budget = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	db := r.guidedReadDB().WithContext(ctx)
	var node model.Node
	if err := db.Preload("SSHKey").First(&node, out.NodeID).Error; err != nil || !out.MatchesNode(node) || node.Archived || strings.TrimSpace(node.Host) == "" {
		return nil, task.ErrFollowupScope
	}
	var database model.Node
	if id := out.Evidence.DatabaseNodeID; id != 0 {
		if id == node.ID || out.MatchesDatabaseNode == nil || db.Preload("SSHKey").First(&database, id).Error != nil || database.Archived || strings.TrimSpace(database.Host) == "" || !out.MatchesDatabaseNode(database) {
			return nil, task.ErrFollowupScope
		}
	}
	versions := map[uint]time.Time{}
	load := func(ctx context.Context, id uint) (model.AppCredential, error) {
		var cred model.AppCredential
		var cfg struct {
			Container string `json:"container_name"`
		}
		if err := db.WithContext(ctx).First(&cred, id).Error; err != nil || cred.Type != "docker-postgres" || json.Unmarshal([]byte(cred.Config), &cfg) != nil || cfg.Container == "" || cfg.Container != scope.pgContainers[id] {
			return model.AppCredential{}, task.ErrFollowupScope
		}
		if stamp, ok := versions[id]; ok && !stamp.Equal(cred.UpdatedAt) {
			return model.AppCredential{}, task.ErrFollowupScope
		}
		versions[id] = cred.UpdatedAt
		return cred, nil
	}
	resolve := func(_ context.Context, id uint) (model.Node, error) {
		if id != 0 && id == database.ID {
			return database, nil
		}
		if id != node.ID {
			return model.Node{}, task.ErrFollowupScope
		}
		return node, nil
	}
	if out.Evidence.JobID != "" {
		ctx = executor.WithRecoverySourceEvidence(ctx, out.Evidence)
	}
	probes := executor.ProbeComposedSourcesWithNodes(ctx, model.Task{NodeID: out.NodeID, Node: node, ExecutorType: backupsource.ExecutorType, BackupSourcesJSON: out.MappedSources}, load, resolve)
	if len(probes) != len(scope.config.Sources) || len(versions) != len(scope.pgContainers) {
		return nil, task.ErrFollowupScope
	}
	seen := map[string]string{}
	for i, p := range probes {
		if p.Status != "ready" || p.ID != scope.config.Sources[i].ID {
			return nil, task.ErrFollowupScope
		}
		if p.Compose == nil {
			if len(scope.configs[p.ID]) > 0 || len(scope.volumes[p.ID]) > 0 {
				return nil, task.ErrFollowupScope
			}
			continue
		}
		ids := p.Compose.RecoveryServiceIDs()
		if !p.Compose.Ready || !p.Compose.EncryptionAvailable || len(ids) == 0 || !slices.Equal(p.Compose.ConfigPaths, scope.configs[p.ID]) || !matchedRecoveryVolumes(scope.volumes[p.ID], p.Compose.RecoveryVolumeKeys(), p.Compose.RecoveryRetiredPGVolumeKeys(), len(out.Evidence.PGDigests) > 0) {
			return nil, task.ErrFollowupScope
		}
		for name, id := range ids {
			if seen[name] != "" || id == "" {
				return nil, task.ErrFollowupScope
			}
			seen[name] = id
		}
	}
	if !maps.Equal(seen, scope.services) {
		return nil, task.ErrFollowupScope
	}
	return versions, nil
}

// A former PG mount is accounted for by the verified live database dump.
// No other missing, duplicated or additional volume is safe to ignore.
func matchedRecoveryVolumes(expected, live, retired []string, imported bool) bool {
	if live == nil || len(retired) > 0 && !imported || len(expected) != len(live)+len(retired) {
		return false
	}
	if len(retired) == 0 {
		return slices.Equal(live, expected)
	}
	all := slices.Concat(live, retired)
	slices.Sort(all)
	return slices.Equal(all, expected)
}
