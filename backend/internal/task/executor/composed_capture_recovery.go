package executor

import (
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// RecoverySourceEvidence comes only from an authorized, durable delivery
// receipt. Never populate it from a caller's backup_sources request.
type RecoverySourceEvidence struct {
	ApplicationBridgeID       string                                `json:"application_bridge_id,omitempty"`
	ApplicationBridgeServices []string                              `json:"application_bridge_services,omitempty"`
	JobID                     string                                `json:"job_id"`
	ProjectName               string                                `json:"project_name"`
	Directory                 string                                `json:"directory"`
	ServiceIDs                map[string]string                     `json:"service_ids"`
	ServiceImages             map[string]string                     `json:"service_images"`
	ServiceRepositoryDigests  map[string]string                     `json:"service_repository_digests,omitempty"`
	PGDigests                 map[string][]string                   `json:"pg_digests,omitempty"`
	PGCredentials             map[uint]string                       `json:"pg_credentials,omitempty"`
	DatabaseNodeID            uint                                  `json:"database_node_id,omitempty"`
	DatabaseServiceIDs        map[string]string                     `json:"database_service_ids,omitempty"`
	DatabaseSources           map[string]string                     `json:"database_sources,omitempty"`
	DatabaseNetworkID         string                                `json:"database_network_id,omitempty"`
	DatabaseNetworkName       string                                `json:"database_network_name,omitempty"`
	DatabaseServices          []recoverylaunch.SplitDatabaseService `json:"database_services,omitempty"`
}

type recoverySourceKey struct{}

func (e RecoverySourceEvidence) clone() RecoverySourceEvidence {
	e.ServiceIDs = maps.Clone(e.ServiceIDs)
	e.ApplicationBridgeServices = slices.Clone(e.ApplicationBridgeServices)
	e.ServiceImages = maps.Clone(e.ServiceImages)
	e.ServiceRepositoryDigests = maps.Clone(e.ServiceRepositoryDigests)
	e.PGDigests = maps.Clone(e.PGDigests)
	e.PGCredentials = maps.Clone(e.PGCredentials)
	e.DatabaseServiceIDs = maps.Clone(e.DatabaseServiceIDs)
	e.DatabaseSources = maps.Clone(e.DatabaseSources)
	e.DatabaseServices = slices.Clone(e.DatabaseServices)
	for name, digests := range e.PGDigests {
		e.PGDigests[name] = slices.Clone(digests)
	}
	return e
}

func (e RecoverySourceEvidence) ValidRepositoryDigests() bool {
	for service, digest := range e.ServiceRepositoryDigests {
		if e.ServiceIDs[service] == "" || e.ServiceImages[service] == "" || !recoverylaunch.ValidAuxiliaryDigest(digest) {
			return false
		}
	}
	return true
}

func WithRecoverySourceEvidence(ctx context.Context, evidence RecoverySourceEvidence) context.Context {
	return context.WithValue(ctx, recoverySourceKey{}, evidence.clone())
}

func RecoverySourceEvidenceFromContext(ctx context.Context) (RecoverySourceEvidence, bool) {
	evidence, ok := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
	return evidence.clone(), ok
}

var errRecoverySourceDrift = errors.New("recovered application identity or source layout changed")

func recoveryManagedName(name string) bool {
	return name == ".xirang-images" || name == ".xirang-volumes" || strings.HasPrefix(name, ".xirang-compose-") && strings.HasSuffix(name, ".json")
}

// Validate the receipt scope before starting a reader, particularly before a
// writer can be paused. The generated project file is outside every output.
func validateRecoverySources(ctx context.Context, task model.Task, cfg backupsource.Config) error {
	evidence, ok := RecoverySourceEvidenceFromContext(ctx)
	if !ok {
		return nil
	}
	if cfg.Version != 2 || backupasset.ValidateOpaqueID(evidence.JobID) != nil || evidence.ProjectName != "xirang-"+evidence.JobID || !path.IsAbs(evidence.Directory) || path.Clean(evidence.Directory) != evidence.Directory || evidence.Directory == "/" || len(evidence.ServiceIDs) == 0 {
		return errRecoverySourceDrift
	}
	if len(evidence.ServiceImages) != len(evidence.ServiceIDs) || !evidence.ValidRepositoryDigests() {
		return errRecoverySourceDrift
	}
	dumpCount := 0
	for name, digests := range evidence.PGDigests {
		if evidence.ServiceIDs[name] == "" || len(digests) == 0 {
			return errRecoverySourceDrift
		}
		for _, digest := range digests {
			if !composeFullID.MatchString(digest) {
				return errRecoverySourceDrift
			}
		}
		dumpCount += len(digests)
	}
	seen := make(map[string]bool, len(evidence.ServiceIDs))
	for name, id := range evidence.ServiceIDs {
		digest, ok := strings.CutPrefix(evidence.ServiceImages[name], "sha256:")
		if name == "" || !composeFullID.MatchString(id) || seen[id] || !ok || !composeFullID.MatchString(digest) {
			return errRecoverySourceDrift
		}
		seen[id] = true
	}
	if !evidence.ValidSplitBinding(task.NodeID) {
		return errRecoverySourceDrift
	}
	for _, src := range cfg.Sources {
		owner := task.NodeID
		if src.Kind == backupsource.KindPostgres && evidence.DatabaseNodeID != 0 {
			owner = evidence.DatabaseNodeID
		}
		if src.NodeID != owner || (src.Kind != backupsource.KindPostgres && src.Path != path.Join(evidence.Directory, src.Output)) {
			return errRecoverySourceDrift
		}
		if src.Kind == backupsource.KindPostgres {
			if evidence.DatabaseNodeID != 0 && evidence.PGCredentials[src.CredentialID] == "" {
				return errRecoverySourceDrift
			}
			dumpCount--
		}
	}
	if dumpCount != 0 {
		return errRecoverySourceDrift
	}
	return nil
}

func matchRecoveryServices(ctx context.Context, projects map[string]*ComposeDiscovery) error {
	evidence, ok := RecoverySourceEvidenceFromContext(ctx)
	if !ok {
		return nil
	}
	found := make(map[string]string, len(evidence.ServiceIDs))
	for _, app := range projects {
		ids := app.RecoveryServiceIDs()
		if len(ids) == 0 || !app.EncryptionAvailable {
			return errRecoverySourceDrift
		}
		for name, id := range ids {
			if found[name] != "" || evidence.ServiceIDs[name] != id {
				return errRecoverySourceDrift
			}
			found[name] = id
		}
	}
	if !maps.Equal(found, evidence.ServiceIDs) {
		return errRecoverySourceDrift
	}
	return nil
}

// The managed launch converts named volumes to binds. Only those exact binds
// can be omitted from the first pass and read separately by PreserveCompose.
// An extra child here may be live data and must never be silently dropped.
func validateRecoveryLayout(ctx context.Context, node model.Node, src backupsource.Source, app *ComposeDiscovery) error {
	if _, ok := RecoverySourceEvidenceFromContext(ctx); !ok || app == nil {
		return nil
	}
	entries, err := composeInventory(ctx, node, src.Path)
	if err != nil {
		return errRecoverySourceDrift
	}
	return checkRecoveryEntries(src, app, entries)
}

func checkRecoveryEntries(src backupsource.Source, app *ComposeDiscovery, entries []recoverylaunch.Entry) error {
	volumes := make(map[string]bool)
	images := make(map[string]bool)
	for dir, project := range app.projects {
		images[path.Join(dir, ".xirang-images")] = true
		for key, retired := range project.RetiredPGVolumes {
			if !retired || project.Volumes[key] != "" {
				return errRecoverySourceDrift
			}
			volumes[path.Join(dir, ".xirang-volumes", key)] = false
		}
		for key, live := range project.Volumes {
			rel := path.Join(dir, ".xirang-volumes", key)
			if live != path.Join(src.Path, rel) {
				return errRecoverySourceDrift
			}
			volumes[rel] = false
		}
	}
	for _, entry := range entries {
		parent, base := path.Dir(entry.Path), path.Base(entry.Path)
		if !recoveryManagedName(base) && !images[parent] && path.Base(parent) != ".xirang-volumes" {
			continue
		}
		if images[parent] {
			digest, archive := strings.CutSuffix(base, ".tar")
			if entry.Type != recoverylaunch.RegularFile || (base != "index.json" && base != "pg-import.json" && base != "bridge.json" && (!archive || !composeFullID.MatchString(digest))) {
				return errRecoverySourceDrift
			}
		}
		if base == ".xirang-images" && (!images[entry.Path] || entry.Type != recoverylaunch.Directory) {
			return errRecoverySourceDrift
		}
		if base == ".xirang-volumes" {
			if parent == "." {
				parent = ""
			}
			if !hasProjectVolumeDirectory(app.projects[parent]) || entry.Type != recoverylaunch.Directory {
				return errRecoverySourceDrift
			}
		}
		if path.Base(parent) == ".xirang-volumes" {
			if _, known := volumes[entry.Path]; !known || entry.Type != recoverylaunch.Directory {
				return errRecoverySourceDrift
			}
			volumes[entry.Path] = true
		}
		if strings.HasPrefix(base, ".xirang-compose-") && strings.HasSuffix(base, ".json") {
			return errRecoverySourceDrift
		}
	}
	for _, seen := range volumes {
		if !seen {
			return errRecoverySourceDrift
		}
	}
	return nil
}

// Rsync filter rules are patterns. Escape project names literally and anchor
// at each verified project, not every directory with a reserved basename.
var recoveryLiteral = strings.NewReplacer("*", "[*]", "?", "[?]", "[", "[[]", `\`, `[\\]`)

func hasProjectVolumeDirectory(project composeProject) bool {
	return len(project.Volumes) > 0 || len(project.RetiredPGVolumes) > 0
}

// Only discovered, instance-bound PGDATA can stop namespace descent. Never
// infer this authority from a user-supplied rsync exclusion pattern.
func verifiedPGDataPaths(app *ComposeDiscovery) []string {
	if app == nil {
		return nil
	}
	var paths []string
	for _, dir := range slices.Sorted(maps.Keys(app.projects)) {
		for _, rel := range app.projects[dir].PGDataBindPaths {
			paths = append(paths, path.Join(dir, rel))
		}
	}
	return paths
}

// Use the same anchored selection for preflight, pre-pause checks and copy.
// Only restored sources and the final staging comparison have managed exports.
func composedFileSelection(src backupsource.Source, sources []backupsource.Source, app *ComposeDiscovery, managed bool) backupsource.Source {
	src.Excludes = backupsource.FileExcludes(src, sources)
	src = excludeVerifiedPGData(src, verifiedPGDataPaths(app))
	if managed {
		return projectExcludes(src, app)
	}
	return src
}

func excludeVerifiedPGData(src backupsource.Source, paths []string) backupsource.Source {
	for _, rel := range paths {
		prefix := path.Join(path.Base(src.Path), rel)
		src.Excludes = append(src.Excludes, "/"+recoveryLiteral.Replace(prefix)+"/")
	}
	return src
}

func projectExcludes(src backupsource.Source, app *ComposeDiscovery) backupsource.Source {
	if app == nil {
		return src
	}
	src.Excludes = slices.Clone(src.Excludes)
	for _, dir := range slices.Sorted(maps.Keys(app.projects)) {
		prefix := "/" + recoveryLiteral.Replace(path.Join(path.Base(src.Path), dir)) + "/"
		src.Excludes = append(src.Excludes, prefix+".xirang-images/")
		if hasProjectVolumeDirectory(app.projects[dir]) {
			src.Excludes = append(src.Excludes, prefix+".xirang-volumes/")
		}
	}
	return src
}
