package recoverytarget

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

func standalonePGImport(c *LaunchCommand) bool {
	if c == nil || c.Action != "pg_import" || c.Service != "" || len(c.PGImports) != 1 || c.PGContainers != nil || !validPGImports(c.PGImports) {
		return false
	}
	cmd := c.PGImports[0]
	return cmd.Scope == "cluster" && cmd.Service == "" && c.ManifestSHA256 == cmd.SHA256
}

func pgClusterMetadata(a *pgArchive) (pgClusterHeader, bool) {
	prefix := make([]byte, min(a.stat.Size, 4<<20))
	if _, err := a.file.ReadAt(prefix, 0); err != nil {
		return pgClusterHeader{}, false
	}
	tail := prefix[max(0, len(prefix)-1024):]
	if a.stat.Size > int64(len(prefix)) {
		tail = make([]byte, 1024)
		if _, err := a.file.ReadAt(tail, a.stat.Size-int64(len(tail))); err != nil {
			return pgClusterHeader{}, false
		}
	}
	return legacyPGMetadata(prefix, tail)
}

// A historical package has no authenticated image reference. Only consider
// already-local official images of the archived major, and pin the exact ID.
func cachedPGImage(ctx context.Context, major string) string {
	var images []struct {
		ID                    string
		RepoTags, RepoDigests []string
	}
	filters := url.Values{"filters": {`{"reference":["postgres"]}`}}
	if pgAPI(ctx, "/images/json?"+filters.Encode(), nil, http.StatusOK, &images) != nil {
		return ""
	}
	var fallback string
	for _, image := range images {
		id := image.ID
		if !strings.HasPrefix(id, "sha256:") || !lowerHex(strings.TrimPrefix(id, "sha256:"), 64) {
			continue
		}
		official, preferred := false, false
		for _, ref := range image.RepoTags {
			if recoverylaunch.IsPostgres(ref) {
				official = true
				preferred = preferred || ref == "postgres:"+major || ref == "postgres:"+major+"-alpine"
			}
		}
		for _, ref := range image.RepoDigests {
			if recoverylaunch.IsPostgres(ref) {
				official = true
			}
		}
		if !official {
			continue
		}
		var info struct {
			ID     string
			Config struct{ Env []string }
		}
		if pgAPI(ctx, "/images/"+id+"/json", nil, http.StatusOK, &info) != nil || info.ID != id {
			continue
		}
		for _, entry := range info.Config.Env {
			if entry == "PG_MAJOR="+major {
				if preferred {
					return id
				}
				if fallback == "" {
					fallback = id
				}
			}
		}
	}
	return fallback
}

func importLegacyCluster(req Request, publishedFD int, stable func() bool) Response {
	failure := func(status recoverydocker.Status) Response { return launchResponse(LaunchResult{Status: status}) }
	if !standalonePGImport(req.Launch) || !stable() {
		return failure(recoverydocker.Rejected)
	}
	cmd := req.Launch.PGImports[0]
	var selected *Item
	for i := range req.Items {
		item := &req.Items[i]
		if item.Type == "directory" {
			continue
		}
		if item.Type != "regular" || selected != nil || item.SHA256 != cmd.SHA256 {
			return failure(recoverydocker.Rejected)
		}
		selected = item
	}
	if selected == nil {
		return failure(recoverydocker.Rejected)
	}
	archive, err := openPGArchive(publishedFD, *selected, cmd)
	if err != nil {
		return failure(recoverydocker.Rejected)
	}
	defer func() { _ = archive.file.Close() }()
	header, ok := pgClusterMetadata(archive)
	if !ok {
		return failure(recoverydocker.Rejected)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	image := cachedPGImage(ctx, header.major)
	if image == "" {
		return failure(recoverydocker.Unavailable)
	}
	project := "xirang-" + req.JobID
	s := &pgServer{service: recoverylaunch.ComposeService{Name: "postgres", Image: image}, bootstrap: header.admin}
	archive.server = s
	pg := preparedPGImport{archives: []*pgArchive{archive}, servers: []*pgServer{s}}
	client, status := recoverydocker.Open(ctx)
	if status != recoverydocker.OK {
		return failure(status)
	}
	name := recoverylaunch.ComposeContainerName(project, s.service)
	if status = client.ComposeVacant(ctx, project, []string{name}); status != recoverydocker.OK {
		return failure(status)
	}
	binding := pg.binding(project, s)
	if !stable() || !archive.stable() {
		return failure(recoverydocker.Rejected)
	}
	if s.create(ctx, project, "none", image, binding) != nil || s.ready(ctx) != nil || !stable() || !archive.stable() {
		return failure(recoverydocker.Unknown)
	}
	// Require the native client to consume the complete SQL, including a private
	// end marker. Never return the dump, client diagnostics or login material.
	marker := rand.Text()
	input := io.MultiReader(io.NewSectionReader(archive.file, 0, header.skipStart), io.NewSectionReader(archive.file, header.skipEnd, archive.stat.Size-header.skipEnd), strings.NewReader("\n\\echo "+marker+"\n"))
	out := &pgOutput{limit: 1024}
	if s.exec(ctx, []string{"psql", "-X", "-w", "-q", "-o", "/dev/null", "-v", "ON_ERROR_STOP=1", "-U", header.admin, "-d", "postgres", "-f", "-"}, nil, input, out) != nil || strings.TrimSpace(out.String()) != marker || !archive.stable() || !stable() {
		return failure(recoverydocker.Unknown)
	}
	if !s.legacyIdentity(ctx, image, name, binding) || !stable() {
		return failure(recoverydocker.Unknown)
	}
	return launchResponse(LaunchResult{Status: recoverydocker.OK, PGImported: []string{cmd.SHA256}, PGContainers: []string{s.id}})
}

func (s *pgServer) legacyIdentity(ctx context.Context, image, name, binding string) bool {
	var info struct {
		ID, Image, Name string
		Config          struct{ Labels map[string]string }
		HostConfig      struct {
			NetworkMode     string
			PortBindings    map[string]any
			PublishAllPorts bool
		}
		State  struct{ Running bool }
		Mounts []struct{ Type, Name string }
	}
	if pgAPI(ctx, "/containers/"+s.id+"/json", nil, http.StatusOK, &info) != nil || info.ID != s.id || info.Image != image || info.Name != "/"+name || info.Config.Labels[pgBindingLabel] != binding || !info.State.Running || info.HostConfig.NetworkMode != "none" || len(info.HostConfig.PortBindings) != 0 || info.HostConfig.PublishAllPorts || len(info.Mounts) == 0 {
		return false
	}
	for _, mount := range info.Mounts {
		if mount.Type != "volume" || mount.Name == "" {
			return false
		}
	}
	return true
}
