package recoverylaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strconv"
	"strings"
)

// Compose selects the highest priority attachment for HostConfig.NetworkMode.
// A Swarm overlay can lose its last local endpoint after the login probe, even
// while its manager-side ID is still valid. Select the already approved local
// bridge as primary on dual-network services. Do not change gateway policy.
const bridgedAttachments = `{"default":{"priority":100},"database":{}}`

// MatchesGeneratedService also recognizes the previous two-network spelling
// on an already verified running delivery. Only attachment priority changed;
// credentials, aliases, published ports and the network set must match exactly.
func MatchesGeneratedService(expected, observed json.RawMessage) bool {
	if bytes.Equal(expected, observed) {
		return true
	}
	before, after, bridged := bytes.Cut(expected, []byte(`"networks":`+bridgedAttachments))
	if !bridged {
		return false
	}
	rest, ok := bytes.CutPrefix(observed, before)
	if !ok {
		return false
	}
	rest, ok = bytes.CutPrefix(rest, []byte(`"networks":["database","default"]`))
	return ok && bytes.Equal(rest, after)
}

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
		DependsOn     []string          `json:"depends_on,omitempty"`
		Platform      string            `json:"platform,omitempty"`
		PullPolicy    string            `json:"pull_policy,omitempty"`
		Labels        map[string]string `json:"labels,omitempty"`
		Networks      json.RawMessage   `json:"networks,omitempty"`
		CapDrop       []string          `json:"cap_drop,omitempty"`
		Sysctls       map[string]string `json:"sysctls,omitempty"`
	}
	// Compose interpolates every string, including absolute source paths.
	escape := func(s string) string { return strings.ReplaceAll(s, "$", "$$") }
	services := make(map[string]service, len(spec.Services))
	bridge := spec.ProjectBridge && spec.ExternalNetwork != ""
	if spec.ExternalNetwork != "" {
		for _, s := range spec.Services {
			if !spec.Imported[s.Name] && len(s.Ports) > 0 {
				bridge = true
				break
			}
		}
	}
	for _, input := range spec.Services {
		if spec.Imported[input.Name] {
			continue
		}
		item := service{Image: escape(input.Image), ContainerName: escape(ComposeContainerName(projectName, input)), Restart: input.Restart}
		if input.SourceName != "" {
			key := input.SourceKey
			if key == "" {
				key = ComposeSourceKey(input)
			}
			item.Labels = map[string]string{"io.xirang.source-key": key}
		}
		if bridge {
			if len(input.Ports) == 0 {
				item.Networks = json.RawMessage(`["database"]`)
			} else {
				if !canBridge(input) {
					return nil, errors.New("unverified application bridge")
				}
				item.Networks = json.RawMessage(bridgedAttachments)
				item.CapDrop = []string{"NET_ADMIN", "NET_RAW"}
				item.Sysctls = map[string]string{"net.ipv4.ip_forward": "0", "net.ipv6.conf.all.forwarding": "0"}
			}
		}
		item.Platform = input.Platform
		for _, dep := range input.DependsOn {
			if !spec.Imported[dep] {
				item.DependsOn = append(item.DependsOn, dep)
			}
		}
		if input.Copy != nil {
			item.Image, item.PullPolicy = input.Copy.ID, "never"
		}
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
	type network struct {
		Name     string `json:"name"`
		External bool   `json:"external"`
	}
	var networks map[string]network
	if len(spec.Imported) > 0 {
		name := projectName + "_default"
		if spec.ExternalNetwork != "" {
			name = spec.ExternalNetwork
		}
		networks = map[string]network{"default": {Name: name, External: true}}
		if bridge {
			networks = map[string]network{"database": {Name: name, External: true}, "default": {Name: projectName + "_default"}}
		}
	}
	return json.Marshal(struct {
		Services map[string]service `json:"services"`
		Networks map[string]network `json:"networks,omitempty"`
	}{services, networks})
}

func ComposeContainerName(project string, service ComposeService) string {
	if service.ContainerName != "" {
		return service.ContainerName
	}
	digest := sha256.Sum256([]byte(service.Name))
	return project + "-" + hex.EncodeToString(digest[:])
}
