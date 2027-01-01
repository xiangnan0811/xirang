package executor

import (
	"bytes"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"xirang/backend/internal/backupsource"
)

// Check the same envelope as capture with non-sensitive, disposable bytes.
// A development-only ephemeral key cannot protect a point across restarts.
func composeEncryptionAvailable() bool {
	if strings.TrimSpace(os.Getenv("DATA_ENCRYPTION_KEY")) == "" {
		return false
	}
	const name = "preflight/compose.yaml"
	probe := []byte("compose preflight")
	sealed, err := backupsource.SealConfig(name, probe)
	if err != nil {
		return false
	}
	plain, err := backupsource.OpenSealedConfig(name, sealed)
	return err == nil && bytes.Equal(plain, probe)
}

func (app *ComposeDiscovery) addMissing(code string) {
	if !slices.Contains(app.Missing, code) {
		app.Missing = append(app.Missing, code)
		slices.Sort(app.Missing)
	}
}
func (app *ComposeDiscovery) block(code string) (*ComposeDiscovery, error) {
	app.Ready = false
	app.WriterIDs = nil
	app.PauseCandidates = nil
	app.addMissing(code)
	return app, errComposeSource
}

// The capture stores one archive per immutable ID per project. Docker's Size
// is a source estimate, not a tar size, target free-space or repository quota.
func (app *ComposeDiscovery) measureImages() {
	complete := len(app.projects) == app.Projects
	var total int64
	for _, p := range app.projects {
		app.Services += len(p.Containers)
		app.NamedVolumes += len(p.Volumes)
		seen := make(map[string]bool, len(p.Images))
		for _, image := range p.Images {
			if seen[image.ID] {
				continue
			}
			seen[image.ID] = true
			app.Images++
			// The browser accepts safe integers only. Never round a capacity estimate.
			n, ok := p.Sizes[image.ID]
			if !ok || n < 0 || n > (1<<53-1)-total {
				complete = false
				app.addMissing("image")
				continue
			}
			total += n
		}
	}
	if complete && app.Images > 0 {
		app.ImageBytes = &total
		app.ImageBytesScope = "project_images"
		app.ImageStatus = "copy_planned"
	}
}

// RecoveryServiceIDs is for private receipt comparison only. An incomplete
// project must never qualify a different running subset for migration.
func (app *ComposeDiscovery) RecoveryServiceIDs() map[string]string {
	if app == nil || !app.Ready || app.Services == 0 || len(app.serviceIDs) != app.Services {
		return nil
	}
	return maps.Clone(app.serviceIDs)
}

func (app *ComposeDiscovery) RecoveryContainerIDs() []string {
	if app == nil || !app.Ready || app.Services == 0 || len(app.serviceIDs) != app.Services {
		return nil
	}
	return slices.Sorted(maps.Values(app.serviceIDs))
}

// RecoveryRetiredPGVolumeKeys identifies only historical mounts superseded by
// a verified database import. They must never be read as live PGDATA.
func (app *ComposeDiscovery) RecoveryRetiredPGVolumeKeys() []string {
	if app == nil || !app.Ready || app.Services == 0 || len(app.serviceIDs) != app.Services {
		return nil
	}
	var keys []string
	for dir, project := range app.projects {
		for key := range project.RetiredPGVolumes {
			keys = append(keys, path.Join(dir, ".xirang-volumes", key))
		}
	}
	slices.Sort(keys)
	return keys
}

// RecoveryVolumeKeys returns point-relative volume identities only for a
// completely verified running project. An empty set differs from missing proof.
func (app *ComposeDiscovery) RecoveryVolumeKeys() []string {
	if app == nil || !app.Ready || app.Services == 0 || len(app.serviceIDs) != app.Services {
		return nil
	}
	keys := make([]string, 0, app.NamedVolumes)
	for dir, project := range app.projects {
		for key := range project.Volumes {
			keys = append(keys, path.Join(dir, ".xirang-volumes", key))
		}
	}
	if len(keys) != app.NamedVolumes {
		return nil
	}
	slices.Sort(keys)
	return keys
}
