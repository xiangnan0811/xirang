package recoverytarget

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/url"
	"strings"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

const pgProjectLabel = "com.docker.compose.project"
const pgBindingLabel = "io.xirang.pg-import"

func (p *preparedPGImport) binding(project string, s *pgServer) string {
	var digests []string
	for _, a := range p.archives {
		if a.server == s {
			digests = append(digests, a.digest)
		}
	}
	return recoverylaunch.PGImportBinding(project, s.service.Name, s.service.Image, digests)
}

func (s *pgServer) restartPolicy() string {
	if s.service.Restart == "" {
		return "no"
	}
	return s.service.Restart
}

// Use the official image's own fresh anonymous PGDATA volume. Never attach
// the recovered project's raw bind, old volume, published ports or init files.
func (s *pgServer) create(ctx context.Context, project, network, image, binding string) error {
	if s.bootstrap == "" {
		s.bootstrap = pgAdmin
	}
	name := recoverylaunch.ComposeContainerName(project, s.service)
	labels := map[string]string{pgProjectLabel: project, "com.docker.compose.service": s.service.Name, "com.docker.compose.container-number": "1", "com.docker.compose.config-hash": binding, "com.docker.compose.oneoff": "False", pgBindingLabel: binding}
	if network != "none" {
		labels["io.xirang.source-key"] = recoverylaunch.ComposeSourceKey(s.service)
	}
	body := map[string]any{
		"Image": image, "Labels": labels,
		"Env":              []string{"POSTGRES_USER=" + s.bootstrap, "POSTGRES_DB=postgres", "POSTGRES_PASSWORD=" + rand.Text(), "POSTGRES_HOST_AUTH_METHOD=scram-sha-256", "POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256 --auth-local=trust"},
		"HostConfig":       map[string]any{"NetworkMode": network, "LogConfig": map[string]string{"Type": "none"}, "RestartPolicy": map[string]string{"Name": s.restartPolicy()}},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{network: map[string]any{"NetworkID": network, "Aliases": []string{s.service.Name, name}}}},
	}
	if s.alias != "" {
		// A fresh, non-secret cluster marker is visible to ordinary sessions.
		// It survives restart and requires neither a grant nor a schema change.
		s.marker = "xirang-" + rand.Text()
		body["Cmd"] = []string{"postgres", "-c", "cluster_name=" + s.marker}
		body["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{network: map[string]any{"NetworkID": network, "Aliases": []string{s.alias}}}}
	}
	if network == "none" {
		delete(body, "NetworkingConfig")
	}
	var result struct{ ID string }
	if pgAPI(ctx, "/containers/create?name="+url.QueryEscape(name), body, http.StatusCreated, &result) != nil || !lowerHex(result.ID, 64) {
		return errPG
	}
	s.id = result.ID
	return pgAPI(ctx, "/containers/"+s.id+"/start", struct{}{}, http.StatusNoContent, nil)
}

func (p *preparedPGImport) run(ctx context.Context, project string, stable func() bool) recoverydocker.Status {
	client, status := recoverydocker.Open(ctx)
	if status != recoverydocker.OK {
		return status
	}
	images := make(map[*pgServer]string, len(p.servers))
	for _, s := range p.servers {
		if s.service.Copy != nil {
			images[s] = s.service.Copy.ID
		} else {
			id, status := client.ResolveImage(ctx, s.service.Image)
			if status != recoverydocker.OK {
				return status
			}
			images[s] = string(id)
		}
		if !strings.HasPrefix(images[s], "sha256:") || !lowerHex(strings.TrimPrefix(images[s], "sha256:"), 64) {
			return recoverydocker.Rejected
		}
	}
	if !stable() {
		return recoverydocker.Rejected
	}
	var network struct{ ID string }
	if p.split != nil {
		if p.remote || !CheckPGNetwork(ctx, p.split.Database, nil) {
			return recoverydocker.Rejected
		}
		network.ID = p.split.Database.ID
	} else {
		body := map[string]any{"Name": project + "_default", "CheckDuplicate": true, "Driver": "bridge", "Internal": true, "Labels": map[string]string{pgProjectLabel: project, "com.docker.compose.network": "default"}}
		if pgAPI(ctx, "/networks/create", body, http.StatusCreated, &network) != nil || !lowerHex(network.ID, 64) {
			return recoverydocker.Unknown
		}
	}
	for _, s := range p.servers {
		if p.split != nil {
			s.alias = recoverylaunch.SplitAlias(project, s.service.Name)
		}
		if !stable() || s.create(ctx, project, network.ID, images[s], p.binding(project, s)) != nil || s.ready(ctx) != nil {
			return recoverydocker.Unknown
		}
	}
	if p.split != nil && !p.verifyYInstances(ctx, project) {
		return recoverydocker.Unknown
	}
	// Restore postgres last. Earlier imports use the pristine maintenance
	// database. Preserve receipt order even if a user selected postgres first.
	for _, defaultDB := range []bool{false, true} {
		for _, a := range p.archives {
			if (a.database == "postgres") != defaultDB {
				continue
			}
			if !stable() || a.restore(ctx) != nil || !a.stable() {
				return recoverydocker.Unknown
			}
		}
	}
	for _, s := range p.servers {
		if s.enableLogins(ctx) != nil {
			return recoverydocker.Unknown
		}
	}
	return p.verify(ctx, project)
}

// Both callers have already created a network and imported data. Losing the
// engine before the final probe never proves that the dispatch did not run.
func (p *preparedPGImport) verify(ctx context.Context, project string) recoverydocker.Status {
	if p.split != nil {
		if p.remote {
			return p.probeFromApplication(ctx, project)
		}
		return p.verifySplitDatabase(ctx, project)
	}
	client, status := recoverydocker.Open(ctx)
	if status != recoverydocker.OK {
		return recoverydocker.Unknown
	}
	var services, names []string
	for _, s := range p.servers {
		services = append(services, s.service.Name)
		names = append(names, recoverylaunch.ComposeContainerName(project, s.service))
	}
	evidence, status := client.ComposeEvidence(ctx, project, services, names)
	if status != recoverydocker.OK || len(evidence) != len(p.servers) {
		return recoverydocker.Unknown
	}
	var network struct {
		ID         string
		Internal   bool
		Containers map[string]any
	}
	if pgAPI(ctx, "/networks/"+project+"_default", nil, http.StatusOK, &network) != nil || !network.Internal || len(network.Containers) != len(p.servers) {
		return recoverydocker.Unknown
	}
	for _, a := range p.archives {
		if a.checkProperties(ctx) != nil {
			return recoverydocker.Unknown
		}
	}
	for i, s := range p.servers {
		e := evidence[i]
		if e.Service != s.service.Name || string(e.ContainerID) != s.id || string(e.NetworkID) != network.ID || e.Started == nil || !*e.Started || s.service.Copy != nil && string(e.ImageID) != s.service.Copy.ID {
			return recoverydocker.Unknown
		}
		if _, ok := network.Containers[s.id]; !ok {
			return recoverydocker.Unknown
		}
		var info struct {
			Config     struct{ Labels map[string]string }
			HostConfig struct {
				RestartPolicy struct {
					Name              string
					MaximumRetryCount int
				}
			}
			NetworkSettings struct{ Networks map[string]any }
		}
		if pgAPI(ctx, "/containers/"+s.id+"/json", nil, http.StatusOK, &info) != nil || len(info.NetworkSettings.Networks) != 1 || info.Config.Labels[pgBindingLabel] != p.binding(project, s) ||
			info.Config.Labels["io.xirang.source-key"] != recoverylaunch.ComposeSourceKey(s.service) || info.HostConfig.RestartPolicy.Name != s.restartPolicy() || info.HostConfig.RestartPolicy.MaximumRetryCount != 0 || s.checkLogins(ctx) != nil {
			return recoverydocker.Unknown
		}
	}
	return recoverydocker.OK
}
