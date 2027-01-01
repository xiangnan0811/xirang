//go:build linux

package recoverytarget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"sort"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

// An engine performs one requested effect, with read-only observations as
// needed. The caller retains each returned ID before issuing another request.
type launchEngine interface {
	ResolveImage(context.Context, string) (recoverydocker.ImageID, recoverydocker.Status)
	CreateNetwork(context.Context, string) (recoverydocker.NetworkID, recoverydocker.Status)
	CreateContainer(context.Context, recoverydocker.ContainerSpec) (recoverydocker.ContainerID, recoverydocker.Status)
	Start(context.Context, recoverydocker.ContainerID) recoverydocker.Status
	InspectContainerExpected(context.Context, recoverydocker.ContainerID, recoverydocker.ImageID, recoverydocker.NetworkID) recoverydocker.Status
	ProbeContainerHTTP(context.Context, recoverydocker.ContainerID, recoverydocker.Port) recoverydocker.Status
}

func openLaunchEngine() (launchEngine, recoverydocker.Status) {
	return recoverydocker.Open(context.Background())
}

type pinnedBind struct {
	fd   int
	path string
	kind recoverylaunch.EntryType
	id   Identity
}

func launch(req Request, rootFD, parentFD int, ids IdentitySet, openEngine func() (launchEngine, recoverydocker.Status)) Response {
	publishedFD, err := openDir(parentFD, req.Name)
	if err != nil {
		return response(SourceDrift)
	}
	defer func() { _ = unix.Close(publishedFD) }()
	publishedID := *req.ExpectedPublishedIdentity
	if publishedID.Device != ids.Root.Device || publishedID.MountID != ids.Root.MountID ||
		!matchesFD(publishedFD, publishedID) || !childMatches(parentFD, req.Name, publishedID) {
		return response(SourceDrift)
	}

	inputs := &composeInputs{fd: publishedFD, items: make(map[string]Item, len(req.Items)), pinned: map[string]unix.Stat_t{}}
	inventory := make([]recoverylaunch.Entry, 0, len(req.Items))
	for _, item := range req.Items {
		if item.Path == "" {
			continue
		}
		inputs.items[item.Path] = item
		kind := recoverylaunch.EntryType(item.Type)
		if item.Type == "regular" {
			kind = recoverylaunch.RegularFile
		}
		inventory = append(inventory, recoverylaunch.Entry{Path: item.Path, Type: kind})
	}
	classification, spec, err := recoverylaunch.CompileProjects(inventory, inputs.read)
	if req.Launch.PGSplit != nil {
		if req.Launch.Action == "pg_import" {
			if err != nil || classification.Status != recoverylaunch.Unrecognized {
				return response(SourceDrift)
			}
			spec = splitDatabaseSpec(req.Launch, inputs.items)
			if spec == nil {
				return response(SourceDrift)
			}
		} else if !authorizedSplitProjection(req.Launch, spec) {
			return response(SourceDrift)
		}
	}
	if err == nil && classification.Status == recoverylaunch.Unrecognized && req.Launch.PGSplit == nil && standalonePGImport(req.Launch) {
		return importLegacyCluster(req, publishedFD, func() bool {
			return pathsMatch(req, rootFD, parentFD, ids) && matchesFD(publishedFD, publishedID) && childMatches(parentFD, req.Name, publishedID)
		})
	}
	if err != nil || spec == nil || (req.Launch.PGSplit == nil || req.Launch.Action != "pg_import") && (classification.Status != recoverylaunch.Supported || classification.ManifestSHA256 != req.Launch.ManifestSHA256) {
		return response(SourceDrift)
	}
	projectPath := spec.Root
	projectFD, err := openDir(publishedFD, relativeOrDot(projectPath))
	if err != nil {
		return response(SourceDrift)
	}
	defer func() { _ = unix.Close(projectFD) }()
	projectID, err := identity(projectFD)
	if err != nil || projectID.Device != publishedID.Device || projectID.MountID != publishedID.MountID {
		return response(SourceDrift)
	}
	for _, compiled := range spec.Services {
		if !compatibleComposePlatform(compiled.Platform) {
			return launchResponse(LaunchResult{Status: recoverydocker.Rejected})
		}
		if compiled.RequiresPGImport && req.Launch.Action != "describe" && req.Launch.Action != "check" && len(req.Launch.PGImports) == 0 {
			return launchResponse(LaunchResult{Status: recoverydocker.Rejected})
		}
		if !validLaunchCommand(&LaunchCommand{Action: "resolve_image", ManifestSHA256: req.Launch.ManifestSHA256, Service: compiled.Name}) {
			return response(SourceDrift)
		}
	}

	var service *recoverylaunch.ComposeService
	if req.Launch.Action != "create_network" && req.Launch.Action != "describe" && req.Launch.Action != "compose_up" && req.Launch.Action != "pg_import" && req.Launch.Action != "pg_verify" {
		for i := range spec.Services {
			if spec.Services[i].Name == req.Launch.Service {
				service = &spec.Services[i]
				break
			}
		}
		if service == nil {
			return response(SourceDrift)
		}
	}
	var binds []pinnedBind
	defer func() {
		for _, bind := range binds {
			_ = unix.Close(bind.fd)
		}
	}()
	if req.Launch.Action == "create_container" || req.Launch.Action == "start" || req.Launch.Action == "compose_up" {
		mounts := []recoverylaunch.DataMount{}
		if req.Launch.Action == "compose_up" {
			for _, compiled := range spec.Services {
				mounts = append(mounts, compiled.Mounts...)
			}
		} else {
			mounts = service.Mounts
		}
		if req.Launch.Action == "start" && len(*req.Launch.BindIdentities) != len(service.Mounts) {
			return response(SourceDrift)
		}
		for _, mount := range mounts {
			if mount.ReadOnly && mount.Type == recoverylaunch.RegularFile && !inputs.verifyFile(path.Join(projectPath, mount.Source)) {
				return response(SourceDrift)
			}
			fd, err := openBind(projectFD, mount.Source, mount.Type)
			if err != nil {
				return response(SourceDrift)
			}
			id, err := identity(fd)
			if err != nil || id.Device != projectID.Device || id.MountID != projectID.MountID ||
				(req.Launch.Action == "start" && id != (*req.Launch.BindIdentities)[len(binds)]) {
				_ = unix.Close(fd)
				return response(SourceDrift)
			}
			binds = append(binds, pinnedBind{fd: fd, path: mount.Source, kind: mount.Type, id: id})
		}
	}
	stable := func() bool {
		if !pathsMatch(req, rootFD, parentFD, ids) || !matchesFD(publishedFD, publishedID) || !childMatches(parentFD, req.Name, publishedID) ||
			!matchesFD(projectFD, projectID) || !childMatches(publishedFD, relativeOrDot(projectPath), projectID) ||
			!inputs.stable() {
			return false
		}
		for _, bind := range binds {
			if !matchesFD(bind.fd, bind.id) {
				return false
			}
			fd, err := openBind(projectFD, bind.path, bind.kind)
			if err != nil {
				return false
			}
			ok := matchesFD(fd, bind.id)
			_ = unix.Close(fd)
			if !ok {
				return false
			}
		}
		return true
	}
	if !stable() {
		return response(SourceDrift)
	}
	if req.Launch.Action == "describe" {
		services := make([]string, 0, len(spec.Services))
		for _, s := range spec.Services {
			if req.Launch.PGSplit == nil || !s.RequiresPGImport {
				services = append(services, s.Name)
			}
		}
		return launchResponse(LaunchResult{Status: recoverydocker.OK, Services: services})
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

	ctx := context.Background()
	command := req.Launch
	result := LaunchResult{}
	switch command.Action {
	case "compose_up", "pg_import", "pg_verify":
		return composeUp(req, publishedFD, projectPath, spec, engine, stable, inputs)
	case "resolve_image":
		if status := inputs.restore(ctx, engine, *service); status != recoverydocker.OK {
			return launchResponse(LaunchResult{Status: status})
		}
		if service.Copy != nil {
			return launchResponse(LaunchResult{Status: recoverydocker.OK, ObjectID: service.Copy.ID})
		}
		id, status := engine.ResolveImage(ctx, service.Image)
		result.Status = status
		if status == recoverydocker.OK {
			result.ObjectID = string(id)
		}
	case "create_network":
		id, status := engine.CreateNetwork(ctx, "xirang-"+req.JobID)
		result.Status = status
		if status == recoverydocker.OK {
			result.ObjectID = string(id)
		}
	case "create_container":
		if service.Copy != nil && command.ImageID != service.Copy.ID {
			return response(SourceDrift)
		}
		containerSpec := containerSpec(req, service, projectPath)
		id, status := engine.CreateContainer(ctx, containerSpec)
		result.Status = status
		if status == recoverydocker.OK {
			result.ObjectID = string(id)
			identities := make([]Identity, len(binds))
			for i, bind := range binds {
				identities[i] = bind.id
			}
			result.BindIdentities = &identities
			result.ServiceMetadata = serviceMetadata(service)
			if recoverylaunch.IsKuma(service.Image) {
				for _, port := range service.Ports {
					if recoverylaunch.KumaProbePort(port) {
						result.ProbePort = &ProbePort{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol}
						break
					}
				}
			}
		}
	case "start":
		result.Status = engine.Start(ctx, recoverydocker.ContainerID(command.ContainerID))
		if result.Status == recoverydocker.Running || result.Status == recoverydocker.NotRunning {
			result.ObjectID = command.ContainerID
		}
	case "check":
		container := recoverydocker.ContainerID(command.ContainerID)
		image := recoverydocker.ImageID(command.ImageID)
		network := recoverydocker.NetworkID(command.NetworkID)
		result.Status = engine.InspectContainerExpected(ctx, container, image, network)
		if result.Status == recoverydocker.Running {
			result.Ready = true
			if recoverylaunch.IsKuma(service.Image) {
				result.Ready = false
				for _, p := range service.Ports {
					if !recoverylaunch.KumaProbePort(p) {
						continue
					}
					port := recoverydocker.Port{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol}
					result.Status = engine.ProbeContainerHTTP(ctx, container, port)
					if result.Status == recoverydocker.Running {
						result.Status = engine.InspectContainerExpected(ctx, container, image, network)
						result.Ready = result.Status == recoverydocker.Running
					}
					break
				}
			}
		}
		if result.Status == recoverydocker.Running || result.Status == recoverydocker.NotRunning {
			result.ObjectID = command.ContainerID
		}
	}
	return launchResponse(result)
}

func serviceMetadata(service *recoverylaunch.ComposeService) *LaunchServiceMetadata {
	metadata := &LaunchServiceMetadata{Image: service.Image, Restart: service.Restart, Ports: make([]LaunchPort, 0, len(service.Ports)), Mounts: make([]LaunchMount, 0, len(service.Mounts))}
	for _, port := range service.Ports {
		metadata.Ports = append(metadata.Ports, LaunchPort{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol})
	}
	for _, mount := range service.Mounts {
		metadata.Mounts = append(metadata.Mounts, LaunchMount{Source: mount.Source, Target: mount.Target})
	}
	return metadata
}

func launchResponse(result LaunchResult) Response {
	outcome := Ready
	if result.Status == recoverydocker.Unknown {
		outcome = Unknown
	}
	res := response(outcome)
	res.Launch = &result
	return res
}

func openBind(projectFD int, source string, kind recoverylaunch.EntryType) (int, error) {
	fd, err := unix.Openat2(projectFD, source, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath,
	})
	if err != nil {
		return -1, err
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	if err == nil && (kind == recoverylaunch.Directory && st.Mode&unix.S_IFMT == unix.S_IFDIR || kind == recoverylaunch.RegularFile && st.Mode&unix.S_IFMT == unix.S_IFREG) {
		return fd, nil
	}
	_ = unix.Close(fd)
	return -1, unix.EINVAL
}

func containerSpec(req Request, service *recoverylaunch.ComposeService, projectPath string) recoverydocker.ContainerSpec {
	name := service.ContainerName
	if name == "" {
		sum := sha256.Sum256([]byte(service.Name))
		name = "xirang-" + req.JobID + "-" + hex.EncodeToString(sum[:])
	}
	spec := recoverydocker.ContainerSpec{
		Name: name, Image: recoverydocker.ImageID(req.Launch.ImageID), Network: recoverydocker.NetworkID(req.Launch.NetworkID),
		Alias: service.Name, ProjectRoot: path.Join(req.Root, req.Parent, req.Name, projectPath), Restart: recoverydocker.RestartPolicy(service.Restart),
	}
	keys := make([]string, 0, len(service.Environment))
	for key := range service.Environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		spec.Environment = append(spec.Environment, recoverydocker.Environment{Name: key, Value: service.Environment[key]})
	}
	for _, mount := range service.Mounts {
		kind := recoverydocker.BindFile
		if mount.Type == recoverylaunch.Directory {
			kind = recoverydocker.BindDirectory
		}
		spec.Mounts = append(spec.Mounts, recoverydocker.Bind{Source: mount.Source, Target: mount.Target, Kind: kind, ReadOnly: mount.ReadOnly})
	}
	for _, port := range service.Ports {
		spec.Ports = append(spec.Ports, recoverydocker.Port{HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol})
	}
	return spec
}
