package executor

import (
	"context"
	"path"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

type composePGSource struct{ ID, ProjectPath, Service, CredentialTarget string }
type composePGContext struct{}

func withComposePGProof(ctx context.Context, apps map[string]*ComposeDiscovery) context.Context {
	return context.WithValue(ctx, composePGContext{}, apps)
}
func pgSourceFor(ctx context.Context, id string) (composePGSource, bool) {
	apps, _ := ctx.Value(composePGContext{}).(map[string]*ComposeDiscovery)
	var proof composePGSource
	var found bool
	for _, app := range apps {
		if app == nil {
			continue
		}
		if pg, ok := app.pgSources[id]; ok {
			if found {
				return composePGSource{}, true
			}
			proof = pg
			found = true
		}
	}
	return proof, found
}
func composePGProof(ctx context.Context, source string) (id, projectPath, service string, ok bool) {
	p, ok := pgSourceFor(ctx, source)
	return p.ID, p.ProjectPath, p.Service, ok
}
func composePGCredentialMatches(ctx context.Context, source, target string) bool {
	p, ok := pgSourceFor(ctx, source)
	return ok && p.ID != "" && p.CredentialTarget == target
}

func discoverComposeSource(ctx context.Context, node model.Node, src backupsource.Source, sources []backupsource.Source, resolve composedResolver) (*ComposeDiscovery, error) {
	app, err := discoverCompose(ctx, node, src.Path, src.Output)
	if err != nil || app == nil {
		return app, err
	}
	return bindPGSources(ctx, node, src, sources, resolve, app)
}

func bindPGSources(ctx context.Context, node model.Node, src backupsource.Source, sources []backupsource.Source, resolve composedResolver, app *ComposeDiscovery) (*ComposeDiscovery, error) {
	dbNode := node.ID
	evidence, split := ctx.Value(recoverySourceKey{}).(RecoverySourceEvidence)
	split = split && evidence.DatabaseNodeID != 0
	if split {
		if !evidence.ValidSplitBinding(node.ID) {
			return app.block("dependency")
		}
		dbNode = evidence.DatabaseNodeID
	}
	for dir, p := range app.projects {
		for _, service := range p.ImportedPG {
			c := p.Containers[service]
			if !c.Running || !composeFullID.MatchString(c.ID) {
				return app.block("dependency")
			}
			matched := false
			for _, logical := range sources {
				if logical.Kind != backupsource.KindPostgres || logical.NodeID != dbNode || split && evidence.DatabaseServiceIDs[evidence.DatabaseSources[logical.ID]] != c.ID {
					continue
				}
				req, err := composedDatabaseRequestFor(ctx, logical, resolve)
				if err != nil {
					return app.block("dependency")
				}
				if req.Type != "docker-postgres" || req.Container != c.ID && (c.Name == "" || strings.TrimPrefix(req.Container, "/") != c.Name) {
					continue
				}
				if app.pgSources == nil {
					app.pgSources = map[string]composePGSource{}
				}
				if _, duplicate := app.pgSources[logical.ID]; duplicate {
					return app.block("dependency")
				}
				app.pgSources[logical.ID] = composePGSource{ID: c.ID, ProjectPath: path.Join(src.Output, dir), Service: service, CredentialTarget: req.Container}
				matched = true
			}
			if !matched {
				return app.block("dependency")
			}
		}
	}
	return app, nil
}

const pgParent = "/var/lib/postgresql"
const pg18Data = pgParent + "/18/docker"

func verifiedPGLayout(target, data string) bool {
	return target == pgParent+"/data" && data == target || target == pgParent && (data == target || data == pg18Data)
}

func retirePhysicalMount(project *composeProject, s recoverylaunch.ComposeService, c composeContainer, root, dir string) bool {
	if !recoverylaunch.IsPostgres(s.Image) || !c.Running || !c.PGDataVerified || len(s.Mounts) != 1 {
		return false
	}
	m := s.Mounts[0]
	if m.ReadOnly || m.Type != recoverylaunch.Directory || !verifiedPGLayout(m.Target, c.PGData) {
		return false
	}
	local := strings.TrimPrefix(m.Source, dir+"/")
	if key, volume := strings.CutPrefix(local, ".xirang-volumes/"); volume {
		if project.Volumes[key] == "" || c.Mounts[m.Target] != key {
			return false
		}
		delete(project.Volumes, key)
	} else {
		if local == "." || local == "" || strings.ContainsAny(local, "*?[]\\") || c.Mounts[m.Target] != path.Join(root, dir, local) {
			return false
		}
		project.PGDataBindPaths = append(project.PGDataBindPaths, local)
		// Only these exact directories may have returned EACCES on the host.
		// The container has independently enumerated the versioned parents.
		project.pgBindComponents = append(project.pgBindComponents, local)
		if c.PGData == pg18Data {
			project.pgBindComponents = append(project.pgBindComponents, path.Join(local, "18"), path.Join(local, "18/docker"))
		}
	}
	project.ImportedPG = append(project.ImportedPG, s.SourceName)
	return true
}
