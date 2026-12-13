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

func composeUp(req Request, publishedFD int, projectPath string, spec *recoverylaunch.ComposeSpec, engine launchEngine, stable func() bool) Response {
	compose, ok := engine.(composeEngine)
	if !ok {
		return launchResponse(LaunchResult{Status: recoverydocker.Unavailable})
	}
	binary, plugin := composeBinary()
	if binary == "" {
		return launchResponse(LaunchResult{Status: recoverydocker.Unavailable})
	}
	project := "xirang-" + req.JobID
	names := make([]string, 0, len(spec.Services))
	services := make([]string, 0, len(spec.Services))
	for _, service := range spec.Services {
		names = append(names, recoverylaunch.ComposeContainerName(project, service))
		services = append(services, service.Name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if status := compose.ComposeVacant(ctx, project, names); status != recoverydocker.OK {
		return launchResponse(LaunchResult{Status: status})
	}
	if !stable() {
		return response(SourceDrift)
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
	args := []string{"--project-name", project, "--project-directory", root, "--env-file", "/dev/null", "--file", configPath,
		"up", "--detach", "--no-build", "--no-recreate", "--pull", "missing"}
	if !plugin {
		args = append([]string{"--config", "/dev/null", "compose"}, args...)
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = "/"
	cmd.Env = composeEnvironment()
	if err := cmd.Run(); err != nil {
		return response(Unknown)
	}
	if !stable() || !configStable() {
		return response(Unknown)
	}
	evidence, status := compose.ComposeEvidence(ctx, project, services, names)
	if status != recoverydocker.OK || len(evidence) != len(spec.Services) {
		return response(Unknown)
	}
	result := LaunchResult{Status: recoverydocker.OK, ProjectName: project, ServicesEvidence: make([]LaunchServiceEvidence, len(evidence))}
	for i, item := range evidence {
		service := spec.Services[i]
		if item.Service != service.Name {
			return response(Unknown)
		}
		result.ServicesEvidence[i] = LaunchServiceEvidence{Service: item.Service, ContainerID: string(item.ContainerID), ImageID: string(item.ImageID), NetworkID: string(item.NetworkID), Started: item.Started, Metadata: serviceMetadata(&service)}
		if recoverylaunch.IsKuma(service.Image) {
			for _, p := range service.Ports {
				if recoverylaunch.KumaProbePort(p) {
					result.ServicesEvidence[i].ProbePort = &ProbePort{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol}
					break
				}
			}
		}
	}
	if !stable() || !configStable() {
		return response(Unknown)
	}
	return launchResponse(result)
}
