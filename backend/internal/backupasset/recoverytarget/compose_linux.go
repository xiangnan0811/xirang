//go:build linux

package recoverytarget

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"time"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

type composeEngine interface {
	ComposeVacant(context.Context, string, []string) recoverydocker.Status
	ComposeEvidence(context.Context, string, []string, []string) ([]recoverydocker.ComposeServiceEvidence, recoverydocker.Status)
}

// Existing files, including symlinks, are never opened or modified.
func writeComposeEntrypoint(publishedFD int, project, name string) error {
	fd, err := unix.Openat(publishedFD, ".env", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err == unix.EEXIST {
		return nil
	}
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "compose-entrypoint")
	_, writeErr := file.WriteString("COMPOSE_PROJECT_NAME=" + project + "\nCOMPOSE_FILE=" + name + "\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(writeErr, syncErr, closeErr)
}

func composeUp(req Request, publishedFD int, projectPath string, spec *recoverylaunch.ComposeSpec, engine launchEngine, stable func() bool, inputs *composeInputs) Response {
	return composeUpWithChecks(req, publishedFD, projectPath, spec, engine, stable, inputs, composeChecks{composeBinary, CheckPGNetwork, (*preparedPGImport).verify})
}

type composeChecks struct {
	binary  func() (string, bool)
	network func(context.Context, PGNetwork, []string) bool
	verify  func(*preparedPGImport, context.Context, string) recoverydocker.Status
}

func composeUpWithChecks(req Request, publishedFD int, projectPath string, spec *recoverylaunch.ComposeSpec, engine launchEngine, stable func() bool, inputs *composeInputs, checks composeChecks) Response {
	compose, ok := engine.(composeEngine)
	if !ok {
		return launchResponse(LaunchResult{Status: recoverydocker.Unavailable})
	}
	split := req.Launch.PGSplit
	importing := req.Launch.Action == "pg_import"
	probing := req.Launch.Action == "pg_verify"
	var binary string
	var plugin bool
	if split == nil || (!importing && !probing) {
		binary, plugin = checks.binary()
		if binary == "" {
			return launchResponse(LaunchResult{Status: recoverydocker.Unavailable})
		}
	}
	project := "xirang-" + req.JobID
	names := make([]string, 0, len(spec.Services))
	services := make([]string, 0, len(spec.Services))
	for _, service := range spec.Services {
		if split != nil && !importing && service.RequiresPGImport {
			continue
		}
		names = append(names, recoverylaunch.ComposeContainerName(project, service))
		services = append(services, service.Name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	followup := split != nil && len(split.ApplicationContainers) > 0
	if split != nil {
		n := split.Application
		if importing {
			n = split.Database
		}
		if !checks.network(ctx, n, split.ApplicationContainers) {
			return launchResponse(LaunchResult{Status: recoverydocker.Rejected})
		}
	}
	if importing || len(req.Launch.PGImports) == 0 || split != nil && !followup {
		if status := compose.ComposeVacant(ctx, project, names); status != recoverydocker.OK {
			return launchResponse(LaunchResult{Status: status})
		}
	}
	var pg *preparedPGImport
	if len(req.Launch.PGImports) > 0 {
		var err error
		pg, err = preparePGImport(req, publishedFD, spec)
		if err != nil {
			return launchResponse(LaunchResult{Status: recoverydocker.Rejected, PGRoleBlocked: errors.Is(err, errPGMembership)})
		}
		defer pg.close()
		if !importing && split == nil {
			if status := pg.verify(ctx, project); status != recoverydocker.OK {
				return launchResponse(LaunchResult{Status: status})
			}
			spec.Imported = map[string]bool{}
			for _, server := range pg.servers {
				spec.Imported[server.service.Name] = true
			}
		}
	}
	if !followup {
		if failure := restoreLaunchImages(ctx, engine, spec, inputs, split != nil && !probing && !importing, stable); failure != nil {
			return *failure
		}
	}
	if importing {
		if status := pg.run(ctx, project, stable); status != recoverydocker.OK {
			return launchResponse(LaunchResult{Status: status})
		}
		if !stable() {
			return response(Unknown)
		}
		result := LaunchResult{Status: recoverydocker.OK, PGContainers: pg.containerIDs(), PGIdentities: pg.identities()}
		for _, cmd := range req.Launch.PGImports {
			result.PGImported = append(result.PGImported, cmd.SHA256)
		}
		return launchResponse(result)
	}
	if !stable() {
		return response(SourceDrift)
	}
	if split != nil {
		if pg == nil {
			return launchResponse(LaunchResult{Status: recoverydocker.Rejected})
		}
		// Core persists this login result and checks both overlay members
		// before compose_up. A second login here would outlive the Y check.
		if probing {
			if status := checks.verify(pg, ctx, project); status != recoverydocker.OK {
				return launchResponse(LaunchResult{Status: status})
			}
			if !stable() {
				return response(SourceDrift)
			}
			return launchResponse(LaunchResult{Status: recoverydocker.OK, Ready: true, PGIdentities: pg.identities()})
		}
		if !projectSplitApplication(pg, spec, project, split.Application.Name) || len(spec.Services) != len(services) {
			return launchResponse(LaunchResult{Status: recoverydocker.Rejected})
		}
	}
	if split == nil && len(spec.Imported) == len(spec.Services) {
		return composeReceipt(ctx, compose, spec, project, services, names, stable)
	}
	root := path.Join(req.Root, req.Parent, req.Name, projectPath)
	config, err := recoverylaunch.GeneratedCompose(spec, root, project)
	if err != nil || len(config) == 0 || len(config) > 4<<20 {
		return launchResponse(LaunchResult{Status: recoverydocker.Rejected})
	}
	name := ".xirang-compose-" + req.JobID + ".json"
	fd, err := unix.Openat(publishedFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		if err == unix.EEXIST {
			return launchResponse(LaunchResult{Status: recoverydocker.Conflict})
		}
		return launchResponse(LaunchResult{Status: recoverydocker.Unavailable})
	}
	file := os.NewFile(uintptr(fd), "generated-compose")
	defer func() { _ = file.Close() }()
	if _, err := file.Write(config); err != nil {
		return response(Unknown)
	}
	if err := file.Sync(); err != nil {
		return response(Unknown)
	}
	if err := writeComposeEntrypoint(publishedFD, project, name); err != nil {
		return response(Unknown)
	}
	if unix.Fsync(publishedFD) != nil {
		return response(Unknown)
	}
	var initial unix.Stat_t
	if unix.Fstat(fd, &initial) != nil || initial.Mode&unix.S_IFMT != unix.S_IFREG || initial.Nlink != 1 {
		return response(Unknown)
	}
	configStable := func() bool {
		var current, named unix.Stat_t
		return unix.Fstat(fd, &current) == nil && sameStat(initial, current) &&
			unix.Fstatat(publishedFD, name, &named, unix.AT_SYMLINK_NOFOLLOW) == nil && sameStat(initial, named)
	}
	if !stable() || !configStable() {
		return response(Unknown)
	}
	// Explicit -f and --env-file keep recovered .env, override files and
	// ambient Compose settings out of the launch. No shell is involved.
	configPath := path.Join(req.Root, req.Parent, req.Name, name)
	if split != nil && (!checks.network(ctx, split.Application, nil) || !stable() || !configStable()) {
		return response(Unknown)
	}
	if err := runComposeProject(ctx, binary, plugin, project, configPath, split != nil); err != nil {
		return response(Unknown)
	}
	if !stable() || !configStable() {
		return response(Unknown)
	}
	unchanged := func() bool { return stable() && configStable() }
	if split != nil {
		return startSplitApplication(ctx, engine, spec, project, services, names, split.Application, unchanged)
	}
	return composeReceipt(ctx, compose, spec, project, services, names, unchanged)
}

func runComposeProject(ctx context.Context, binary string, plugin bool, project, configPath string, createOnly bool) error {
	args := []string{"--project-name", project, "--project-directory", path.Dir(configPath), "--env-file", "/dev/null", "--file", configPath}
	if createOnly {
		args = append(args, "create", "--no-build", "--no-recreate", "--pull", "never")
	} else {
		args = append(args, "up", "--detach", "--no-build", "--no-recreate")
	}
	if !plugin {
		args = append([]string{"--config", "/dev/null", "compose"}, args...)
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = "/"
	cmd.Env = composeEnvironment()
	return cmd.Run()
}

func composeReceipt(ctx context.Context, compose composeEngine, spec *recoverylaunch.ComposeSpec, project string, services, names []string, stable func() bool) Response {
	evidence, status := compose.ComposeEvidence(ctx, project, services, names)
	if status != recoverydocker.OK || len(evidence) != len(spec.Services) {
		return response(Unknown)
	}
	return recordComposeServices(spec, project, evidence, stable)
}

func recordComposeServices(spec *recoverylaunch.ComposeSpec, project string, evidence []recoverydocker.ComposeServiceEvidence, stable func() bool) Response {
	result := LaunchResult{Status: recoverydocker.OK, ProjectName: project, ServicesEvidence: make([]LaunchServiceEvidence, len(evidence))}
	for i, item := range evidence {
		service := spec.Services[i]
		if spec.Imported[service.Name] {
			// The isolated import has its own fresh volume and no published ports.
			service.Mounts = nil
			service.Ports = nil
		}
		if item.Service != service.Name || service.Copy != nil && string(item.ImageID) != service.Copy.ID {
			return response(Unknown)
		}
		result.ServicesEvidence[i] = LaunchServiceEvidence{Service: item.Service, ContainerID: string(item.ContainerID), ImageID: string(item.ImageID), NetworkID: string(item.NetworkID), BridgeID: string(item.BridgeID), Started: item.Started, Metadata: serviceMetadata(&service)}
		// The copy came from the authenticated point, and the running image ID
		// was matched above. Saving by ID removes repository tags on transfer.
		if service.Copy != nil && service.Copy.Archive != "" && recoverylaunch.IndependentAuxiliary(service, service.Copy.Digest) {
			result.ServicesEvidence[i].RepositoryDigest = service.Copy.Digest
		}
		if recoverylaunch.IsKuma(service.Image) {
			for _, p := range service.Ports {
				if recoverylaunch.KumaProbePort(p) {
					result.ServicesEvidence[i].ProbePort = &ProbePort{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol}
					break
				}
			}
		}
	}
	if !stable() {
		return response(Unknown)
	}
	return launchResponse(result)
}
