package recoverytarget

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

func (p *preparedPGImport) identities() []string {
	if p.split == nil {
		return nil
	}
	ids := make([]string, len(p.archives))
	for i, a := range p.archives {
		ids[i] = a.server.identity
	}
	return ids
}

type pgIsolatedContainer struct {
	ID, Image, Name string
	State           struct{ Running bool }
	Config          struct{ Labels map[string]string }
	HostConfig      struct {
		NetworkMode                 string
		PublishAllPorts, Privileged bool
		PortBindings                map[string]any
		RestartPolicy               struct {
			Name              string
			MaximumRetryCount int
		}
	}
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID, EndpointID, IPAddress string
			Aliases                          []string
		}
	}
	Mounts []struct{ Type, Name string }
}

func (c pgIsolatedContainer) attached(id, image, network, alias string) bool {
	if c.ID != id || c.Image != image || !c.State.Running || c.HostConfig.PublishAllPorts || c.HostConfig.Privileged || len(c.HostConfig.PortBindings) != 0 || len(c.NetworkSettings.Networks) != 1 {
		return false
	}
	for _, n := range c.NetworkSettings.Networks {
		if n.NetworkID != network || n.EndpointID == "" || n.IPAddress == "" || alias != "" && !slices.Contains(n.Aliases, alias) {
			return false
		}
	}
	for _, m := range c.Mounts {
		if m.Type != "volume" || m.Name == "" {
			return false
		}
	}
	return true
}

func (p *preparedPGImport) verifyYInstances(ctx context.Context, project string) bool {
	if !CheckPGNetwork(ctx, p.split.Database, p.containerIDs()) {
		return false
	}
	for _, s := range p.servers {
		var info pgIsolatedContainer
		if pgAPI(ctx, "/containers/"+s.id+"/json", nil, http.StatusOK, &info) != nil || !info.attached(s.id, s.service.Copy.ID, p.split.Database.ID, s.alias) || len(info.Mounts) == 0 {
			return false
		}
		labels := info.Config.Labels
		if info.Name != "/"+recoverylaunch.ComposeContainerName(project, s.service) || labels[pgProjectLabel] != project || labels["com.docker.compose.service"] != s.service.Name || labels[pgBindingLabel] != p.binding(project, s) || labels["io.xirang.source-key"] != recoverylaunch.ComposeSourceKey(s.service) || info.HostConfig.RestartPolicy.Name != s.restartPolicy() || info.HostConfig.RestartPolicy.MaximumRetryCount != 0 {
			return false
		}
	}
	return true
}

// cluster_name is a fresh postmaster start parameter, readable by a normal
// login without pg_monitor. Bind it to the immutable Y receipt and the ordered
// archive assignment. A different database with the same passwords won't pass.
func (p *preparedPGImport) sessionIdentity(project string, s *pgServer, marker string) string {
	return pgDigest([]string{p.split.Database.Digest, p.split.Database.Node, s.id, s.service.Copy.ID, p.binding(project, s), marker})
}

func (p *preparedPGImport) verifySplitDatabase(ctx context.Context, project string) recoverydocker.Status {
	if !p.verifyYInstances(ctx, project) {
		return recoverydocker.Unknown
	}
	for _, a := range p.archives {
		if a.checkProperties(ctx) != nil {
			return recoverydocker.Unknown
		}
	}
	for _, s := range p.servers {
		if s.marker == "" {
			return recoverydocker.Unknown
		}
		s.identity = p.sessionIdentity(project, s, s.marker)
		if !p.checkSessions(ctx, s, s, project, "127.0.0.1") {
			return recoverydocker.Unknown
		}
	}
	return recoverydocker.OK
}

func (p *preparedPGImport) checkSessions(ctx context.Context, client, s *pgServer, project, host string) bool {
	if len(s.probes) == 0 {
		return false
	}
	for _, login := range s.probes {
		output := &pgOutput{limit: 256}
		env := []string{"PGUSER=" + login.user, "PGDATABASE=" + login.database, "PGPASSWORD=" + s.logins[login.user], "PGPORT=5432", "PGCONNECT_TIMEOUT=5", "PGSSLMODE=disable"}
		query := "SELECT pg_catalog.current_setting('cluster_name') WHERE current_database()=" + pgLiteral(login.database) + " AND current_user=" + pgLiteral(login.user) + " AND EXISTS (" + pgCheckAccess + ")"
		if client.exec(ctx, []string{"psql", "-X", "-w", "-At", "-h", host, "-v", "ON_ERROR_STOP=1", "-c", query}, env, nil, output) != nil {
			return false
		}
		marker, ok := strings.CutSuffix(output.String(), "\n")
		if !ok || !strings.HasPrefix(marker, "xirang-") || p.sessionIdentity(project, s, marker) != s.identity {
			return false
		}
	}
	return true
}

func (p *preparedPGImport) applySplitClients(spec *recoverylaunch.ComposeSpec, project string) error {
	if !p.remote || p.split == nil || spec == nil {
		return errPG
	}
	for _, svc := range spec.Services {
		if recoverylaunch.IsPostgres(svc.Image) {
			continue
		}
		host, db, user, pw, err := pgClient(svc.Environment)
		if err != nil {
			return err
		}
		if host == "" {
			continue
		}
		if recoverylaunch.RewriteSplitPGClient(svc.Environment, project, host) != nil {
			return errPG
		}
		after, d, u, password, err := pgClient(svc.Environment)
		if err != nil || after != recoverylaunch.SplitAlias(project, host) || d != db || u != user || password != pw {
			return errPG
		}
	}
	return nil
}

func (p *preparedPGImport) probeFromApplication(ctx context.Context, project string) recoverydocker.Status {
	for _, s := range p.servers {
		if !CheckPGNetwork(ctx, p.split.Application, p.split.ApplicationContainers) {
			return recoverydocker.Rejected
		}
		if status := p.probeServer(ctx, project, s); status != recoverydocker.OK {
			return status
		}
	}
	if !CheckPGNetwork(ctx, p.split.Application, p.split.ApplicationContainers) {
		return recoverydocker.Unknown
	}
	return recoverydocker.OK
}

// Start only an inert, short-lived process on the approved network. No
// credentials or business files are present before inspecting the actual
// endpoint. No published ports, mounts from the host, or image pulls.
func newPGProbe(ctx context.Context, image, network string) (string, error) {
	body := map[string]any{"Image": image, "Entrypoint": []string{"sleep"}, "Cmd": []string{"180"}, "User": "postgres",
		"HostConfig":       map[string]any{"NetworkMode": network, "AutoRemove": true, "ReadonlyRootfs": true, "CapDrop": []string{"ALL"}, "LogConfig": map[string]string{"Type": "none"}},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{network: map[string]any{"NetworkID": network}}}}
	var created struct{ ID string }
	if pgAPI(ctx, "/containers/create", body, http.StatusCreated, &created) != nil || !lowerHex(created.ID, 64) {
		return "", errPG
	}
	return created.ID, nil
}

func startPGProbe(ctx context.Context, id, image, network string) bool {
	if pgAPI(ctx, "/containers/"+id+"/start", struct{}{}, http.StatusNoContent, nil) != nil {
		return false
	}
	var state pgIsolatedContainer
	return pgAPI(ctx, "/containers/"+id+"/json", nil, http.StatusOK, &state) == nil && state.attached(id, image, network, "")
}

func (p *preparedPGImport) probeServer(ctx context.Context, project string, s *pgServer) (result recoverydocker.Status) {
	image := s.service.Copy.ID
	network := p.split.Application.ID
	id, err := newPGProbe(ctx, image, network)
	if err != nil {
		return recoverydocker.Unknown
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		result = finishPGProbe(cleanup, id, result)
	}()
	if !startPGProbe(ctx, id, image, network) {
		return recoverydocker.Unknown
	}
	if !CheckPGNetwork(ctx, p.split.Application, append([]string{id}, p.split.ApplicationContainers...)) {
		return recoverydocker.Rejected
	}
	if !p.checkSessions(ctx, &pgServer{id: id}, s, project, recoverylaunch.SplitAlias(project, s.service.Name)) {
		if ctx.Err() != nil {
			return recoverydocker.Unknown
		}
		return recoverydocker.NotReady
	}
	return recoverydocker.OK
}

// An unconfirmed DELETE outranks even a definite login failure. Core keeps
// the probe dispatch pending until its outcome can be established.
func finishPGProbe(ctx context.Context, id string, result recoverydocker.Status) recoverydocker.Status {
	if !removePGProbe(ctx, id) {
		return recoverydocker.Unknown
	}
	return result
}

func removePGProbe(ctx context.Context, id string) bool {
	if !lowerHex(id, 64) {
		return false
	}
	_, _, resp, done, err := pgRequest(ctx, "/containers/"+id+"?v=true&force=true", pgDelete{}, false)
	if err != nil {
		return false
	}
	defer done()
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound
}
