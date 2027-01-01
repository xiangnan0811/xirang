//go:build linux

package recoverytarget

import (
	"context"
	"slices"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

// Finish all cold loads during pg_verify. Core revalidates both hosts after
// this phase, so compose_up may only check the original immutable IDs locally.
func restoreLaunchImages(ctx context.Context, engine launchEngine, spec *recoverylaunch.ComposeSpec, inputs *composeInputs, cachedOnly bool, stable func() bool) *Response {
	loaded := map[string]bool{}
	for _, s := range spec.Services {
		if s.Copy != nil && loaded[s.Copy.ID] {
			continue
		}
		if !stable() {
			return new(response(SourceDrift))
		}
		if cachedOnly {
			cache, ok := engine.(interface {
				HasImage(context.Context, recoverydocker.ImageID) bool
			})
			if !ok || s.Copy == nil || !cache.HasImage(ctx, recoverydocker.ImageID(s.Copy.ID)) {
				return new(launchResponse(LaunchResult{Status: recoverydocker.Unavailable}))
			}
		} else if status := inputs.restore(ctx, engine, s); status != recoverydocker.OK {
			return new(launchResponse(LaunchResult{Status: status}))
		}
		if s.Copy != nil {
			loaded[s.Copy.ID] = true
		}
	}
	return nil
}

// Keep the database dependency names to filter depends_on, but remove every
// database definition before generating or recording the X project.
func projectSplitApplication(pg *preparedPGImport, spec *recoverylaunch.ComposeSpec, project, network string) bool {
	if network == "" || pg.applySplitClients(spec, project) != nil {
		return false
	}
	spec.Imported = map[string]bool{}
	for _, server := range pg.servers {
		spec.Imported[server.service.Name] = true
	}
	for _, s := range spec.Services {
		if s.RequiresPGImport != spec.Imported[s.Name] || s.RequiresPGImport != recoverylaunch.IsPostgres(s.Image) || !s.RequiresPGImport && len(s.Ports) > 0 && !s.DefaultBridge {
			return false
		}
	}
	spec.Services = slices.DeleteFunc(spec.Services, func(s recoverylaunch.ComposeService) bool { return s.RequiresPGImport })
	spec.ExternalNetwork = network
	return len(spec.Services) > 0 && len(spec.Imported) > 0
}

type overlayEngine interface {
	OverlayEvidence(context.Context, string, []string, []string, string, string, bool) ([]recoverydocker.ComposeServiceEvidence, recoverydocker.Status)
	Start(context.Context, recoverydocker.ContainerID) recoverydocker.Status
}

// Docker returns a map keyed by container port. Compare as a multiset, never
// treating an unspecified host as equivalent to a named address.
func sameSplitPorts(expected []recoverylaunch.PortBinding, observed []recoverydocker.Port) bool {
	if len(expected) != len(observed) {
		return false
	}
	if len(expected) == 0 {
		return true
	}
	counts := make(map[recoverydocker.Port]int, len(expected))
	for _, p := range expected {
		counts[recoverydocker.Port(p)]++
	}
	for _, p := range observed {
		if counts[p] == 0 {
			return false
		}
		counts[p]--
	}
	return true
}

func splitApplicationIDs(spec *recoverylaunch.ComposeSpec, observed []recoverydocker.ComposeServiceEvidence, network PGNetwork, started bool) []string {
	if len(observed) == 0 || len(observed) != len(spec.Services) {
		return nil
	}
	ids := make([]string, len(observed))
	seen := make(map[string]bool, len(observed))
	for i, item := range observed {
		s := spec.Services[i]
		id := string(item.ContainerID)
		if len(s.Ports) > 0 && (!s.DefaultBridge || !lowerHex(string(item.BridgeID), 64)) || len(s.Ports) == 0 && item.BridgeID != "" {
			return nil
		}
		if !sameSplitPorts(s.Ports, item.Ports) || s.RequiresPGImport || recoverylaunch.IsPostgres(s.Image) || s.Copy == nil || s.Copy.ID != string(item.ImageID) || s.Name != item.Service || string(item.NetworkID) != network.ID || item.Started == nil || *item.Started != started || !lowerHex(id, 64) || seen[id] {
			return nil
		}
		seen[id] = true
		ids[i] = id
	}
	return ids
}

func startSplitApplication(ctx context.Context, engine launchEngine, spec *recoverylaunch.ComposeSpec, project string, services, names []string, network PGNetwork, stable func() bool) Response {
	docker, ok := engine.(overlayEngine)
	if !ok {
		return response(Unknown)
	}
	return startVerifiedApplication(ctx, docker, spec, project, services, names, network, stable, CheckPGNetwork)
}

// Compose creates the project stopped. Check every service before the first
// app may execute and start only the inspected IDs in compiler dependency order.
func startVerifiedApplication(ctx context.Context, docker overlayEngine, spec *recoverylaunch.ComposeSpec, project string, services, names []string, network PGNetwork, stable func() bool, check func(context.Context, PGNetwork, []string) bool) Response {
	created, status := docker.OverlayEvidence(ctx, project, services, names, network.Name, network.ID, true)
	if status != recoverydocker.OK {
		return response(Unknown)
	}
	ids := splitApplicationIDs(spec, created, network, false)
	if ids == nil || !check(ctx, network, ids) {
		return response(Unknown)
	}
	for _, item := range created {
		if !stable() || docker.Start(ctx, item.ContainerID) != recoverydocker.Running {
			return response(Unknown)
		}
	}
	running, status := docker.OverlayEvidence(ctx, project, services, names, network.Name, network.ID, false)
	if status != recoverydocker.OK || splitApplicationIDs(spec, running, network, true) == nil {
		return response(Unknown)
	}
	for i, item := range running {
		if string(item.ContainerID) != ids[i] || item.BridgeID != created[i].BridgeID {
			return response(Unknown)
		}
	}
	if !check(ctx, network, ids) {
		return response(Unknown)
	}
	return recordComposeServices(spec, project, running, stable)
}
