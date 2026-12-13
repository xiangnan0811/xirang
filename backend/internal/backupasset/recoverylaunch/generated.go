package recoverylaunch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"strconv"
	"strings"
)

// GeneratedCompose serializes only options admitted by CompileCompose. JSON is
// also valid Compose YAML; no recovered configuration is passed to the CLI.
// The project root must be the already validated absolute published directory.
func GeneratedCompose(spec *ComposeSpec, projectRoot, projectName string) ([]byte, error) {
	type bindOptions struct {
		CreateHostPath bool `json:"create_host_path"`
	}
	type mount struct {
		Type     string      `json:"type"`
		Source   string      `json:"source"`
		Target   string      `json:"target"`
		ReadOnly bool        `json:"read_only,omitempty"`
		Bind     bindOptions `json:"bind"`
	}
	type port struct {
		HostIP    string `json:"host_ip,omitempty"`
		Target    uint16 `json:"target"`
		Published string `json:"published"`
		Protocol  string `json:"protocol"`
	}
	type service struct {
		Image         string            `json:"image"`
		ContainerName string            `json:"container_name,omitempty"`
		Environment   map[string]string `json:"environment,omitempty"`
		Restart       string            `json:"restart,omitempty"`
		Ports         []port            `json:"ports,omitempty"`
		Volumes       []mount           `json:"volumes,omitempty"`
	}
	// Compose interpolates every string, including absolute source paths.
	escape := func(s string) string { return strings.ReplaceAll(s, "$", "$$") }
	services := make(map[string]service, len(spec.Services))
	for _, input := range spec.Services {
		item := service{Image: escape(input.Image), ContainerName: escape(ComposeContainerName(projectName, input)), Restart: input.Restart}
		if len(input.Environment) != 0 {
			item.Environment = make(map[string]string, len(input.Environment))
			for key, value := range input.Environment {
				item.Environment[key] = escape(value)
			}
		}
		for _, p := range input.Ports {
			item.Ports = append(item.Ports, port{HostIP: p.HostIP, Target: p.ContainerPort, Published: strconv.Itoa(int(p.HostPort)), Protocol: p.Protocol})
		}
		for _, m := range input.Mounts {
			item.Volumes = append(item.Volumes, mount{Type: "bind", Source: escape(path.Join(projectRoot, m.Source)), Target: escape(m.Target), ReadOnly: m.ReadOnly})
		}
		services[input.Name] = item
	}
	return json.Marshal(struct {
		Services map[string]service `json:"services"`
	}{services})
}

func ComposeContainerName(project string, service ComposeService) string {
	if service.ContainerName != "" {
		return service.ContainerName
	}
	digest := sha256.Sum256([]byte(service.Name))
	return project + "-" + hex.EncodeToString(digest[:])
}
