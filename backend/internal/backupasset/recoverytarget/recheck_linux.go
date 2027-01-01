//go:build linux

package recoverytarget

import (
	"context"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/recoverydocker"
)

// recheck observes only identities retained in the authorized launch receipt.
// Application data and the recovered manifest may have changed since startup.
func recheck(req Request, rootFD, parentFD int, ids IdentitySet, openEngine func() (launchEngine, recoverydocker.Status)) Response {
	publishedFD, err := openDir(parentFD, req.Name)
	if err != nil {
		return response(SourceDrift)
	}
	defer func() { _ = unix.Close(publishedFD) }()
	publishedID := *req.ExpectedPublishedIdentity
	stable := func() bool {
		return publishedID.Device == ids.Root.Device && publishedID.MountID == ids.Root.MountID &&
			pathsMatch(req, rootFD, parentFD, ids) && matchesFD(publishedFD, publishedID) &&
			childMatches(parentFD, req.Name, publishedID)
	}
	if !stable() {
		return response(SourceDrift)
	}
	if openEngine == nil {
		return response(Unavailable)
	}
	engine, status := openEngine()
	if status != recoverydocker.OK || engine == nil {
		return launchResponse(LaunchResult{Status: status})
	}
	if !stable() {
		return response(SourceDrift)
	}
	command := req.Launch
	container := recoverydocker.ContainerID(command.ContainerID)
	image := recoverydocker.ImageID(command.ImageID)
	network := recoverydocker.NetworkID(command.NetworkID)
	ctx := context.Background()
	inspect := func() recoverydocker.Status {
		if command.BridgeID == "" {
			return engine.InspectContainerExpected(ctx, container, image, network)
		}
		checker, ok := engine.(interface {
			InspectBridgedApplication(context.Context, recoverydocker.ContainerID, recoverydocker.ImageID, recoverydocker.NetworkID, recoverydocker.NetworkID) recoverydocker.Status
		})
		if !ok {
			return recoverydocker.Unknown
		}
		return checker.InspectBridgedApplication(ctx, container, image, network, recoverydocker.NetworkID(command.BridgeID))
	}
	status = inspect()
	ready := status == recoverydocker.Running
	if ready && command.Ports != nil {
		checker, ok := engine.(interface {
			InspectContainerPorts(context.Context, recoverydocker.ContainerID, []recoverydocker.Port) recoverydocker.Status
		})
		if !ok {
			return response(Unknown)
		}
		ports := make([]recoverydocker.Port, len(*command.Ports))
		for i, port := range *command.Ports {
			ports[i] = recoverydocker.Port{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol}
		}
		status = checker.InspectContainerPorts(ctx, container, ports)
		ready = status == recoverydocker.Running
	}
	if ready && command.ProbePort != nil {
		port := command.ProbePort
		status = engine.ProbeContainerHTTP(ctx, container, recoverydocker.Port{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol})
		ready = status == recoverydocker.Running
		if ready {
			status = inspect()
			ready = status == recoverydocker.Running
		}
	}
	if !stable() {
		return response(SourceDrift)
	}
	result := LaunchResult{Status: status, Ready: ready}
	if status == recoverydocker.Running || status == recoverydocker.NotRunning {
		result.ObjectID = command.ContainerID
	}
	return launchResponse(result)
}

// A clean environment and fixed working directory prevent ambient Compose
// settings, Docker contexts and recovered files from influencing the command.
func composeEnvironment() []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "DOCKER_CONFIG=/dev/null", "DOCKER_HOST=unix:///var/run/docker.sock", "COMPOSE_DISABLE_ENV_FILE=1"}
}

type composeCandidate struct {
	path   string
	plugin bool
}

func composeBinary() (string, bool) {
	var candidates []composeCandidate
	if account, err := user.Current(); err == nil && filepath.IsAbs(account.HomeDir) {
		candidates = append(candidates, composeCandidate{path: filepath.Join(account.HomeDir, ".docker", "cli-plugins", "docker-compose"), plugin: true})
	}
	for _, path := range []string{
		"/usr/local/lib/docker/cli-plugins/docker-compose",
		"/usr/local/libexec/docker/cli-plugins/docker-compose",
		"/usr/lib/docker/cli-plugins/docker-compose",
		"/usr/libexec/docker/cli-plugins/docker-compose",
	} {
		candidates = append(candidates, composeCandidate{path: path, plugin: true})
	}
	candidates = append(candidates, composeCandidate{path: "/usr/bin/docker"}, composeCandidate{path: "/usr/local/bin/docker"})
	return findComposeBinary(candidates)
}

func findComposeBinary(candidates []composeCandidate) (string, bool) {
	for _, candidate := range candidates {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		args := []string{"--config", "/dev/null", "compose", "version", "--short"}
		if candidate.plugin {
			args = []string{"version", "--short"}
		}
		cmd := exec.CommandContext(ctx, candidate.path, args...)
		cmd.Dir = "/"
		cmd.Env = composeEnvironment()
		var output boundedVersion
		cmd.Stdout = &output
		err := cmd.Run()
		cancel()
		if err == nil && output.valid() {
			return candidate.path, candidate.plugin
		}
	}
	return "", false
}

type boundedVersion struct {
	text     string
	overflow bool
}

func (b *boundedVersion) Write(p []byte) (int, error) {
	n := len(p)
	if len(b.text)+n > 256 {
		b.overflow = true
	} else {
		b.text += string(p)
	}
	return n, nil
}

func (b boundedVersion) valid() bool {
	major, ok := b.major()
	return ok && major >= 2
}

func (b boundedVersion) major() (int, bool) {
	if b.overflow {
		return 0, false
	}
	version := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(b.text), "v"))
	major, minorAndRest, ok := strings.Cut(version, ".")
	if !ok {
		return 0, false
	}
	minor, patch, ok := strings.Cut(minorAndRest, ".")
	if !ok || patch == "" {
		return 0, false
	}
	m, err := strconv.Atoi(major)
	if err != nil || m <= 0 {
		return 0, false
	}
	_, err = strconv.ParseUint(minor, 10, 32)
	return m, err == nil
}
