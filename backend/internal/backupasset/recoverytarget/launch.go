package recoverytarget

import (
	"encoding/json"
	"net"
	"strings"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

// LaunchCommand contains only authenticated launch selections and IDs retained
// by Core. Manifest contents and environment are never sent to the helper.
type LaunchCommand struct {
	Action         string        `json:"action"`
	ManifestSHA256 string        `json:"manifest_sha256"`
	Service        string        `json:"service,omitempty"`
	ImageID        string        `json:"image_id,omitempty"`
	NetworkID      string        `json:"network_id,omitempty"`
	ContainerID    string        `json:"container_id,omitempty"`
	BindIdentities *[]Identity   `json:"bind_identities,omitempty"`
	ProbePort      *ProbePort    `json:"probe_port,omitempty"`
	Ports          *[]LaunchPort `json:"ports,omitempty"`
}

// ProbePort is a fixed binding proven by the authenticated launch manifest.
// Only locally probeable Kuma HTTP bindings are accepted.
type ProbePort struct {
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      uint16 `json:"host_port"`
	ContainerPort uint16 `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// LaunchServiceMetadata is the non-secret projection of the authenticated spec.
type LaunchServiceMetadata struct {
	Image   string        `json:"image"`
	Restart string        `json:"restart,omitempty"`
	Ports   []LaunchPort  `json:"ports"`
	Mounts  []LaunchMount `json:"mounts"`
}

type LaunchPort struct {
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      uint16 `json:"host_port"`
	ContainerPort uint16 `json:"container_port"`
	Protocol      string `json:"protocol"`
}

type LaunchMount struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// LaunchServiceEvidence contains exact IDs observed after a Compose launch.
type LaunchServiceEvidence struct {
	Service     string                 `json:"service"`
	ContainerID string                 `json:"container_id"`
	ImageID     string                 `json:"image_id"`
	NetworkID   string                 `json:"network_id"`
	Started     *bool                  `json:"started,omitempty"`
	ProbePort   *ProbePort             `json:"probe_port,omitempty"`
	Metadata    *LaunchServiceMetadata `json:"metadata,omitempty"`
}

// LaunchResult is non-secret evidence, including project-relative bind paths.
// Unknown never authorizes a replay.
type LaunchResult struct {
	Status           recoverydocker.Status   `json:"status"`
	ObjectID         string                  `json:"object_id,omitempty"`
	Ready            bool                    `json:"ready"`
	BindIdentities   *[]Identity             `json:"bind_identities,omitempty"`
	Services         []string                `json:"services,omitempty"`
	ProbePort        *ProbePort              `json:"probe_port,omitempty"`
	ProjectName      string                  `json:"project_name,omitempty"`
	ServicesEvidence []LaunchServiceEvidence `json:"services_evidence,omitempty"`
	ServiceMetadata  *LaunchServiceMetadata  `json:"service_metadata,omitempty"`
}

func validLaunchCommand(c *LaunchCommand) bool {
	if c == nil || !lowerHex(c.ManifestSHA256, 64) {
		return false
	}
	validService := func(s string) bool {
		if len(s) == 0 || len(s) > 255 {
			return false
		}
		for i, ch := range s {
			alnum := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
			if !alnum && (i == 0 || ch != '_' && ch != '-' && ch != '.') {
				return false
			}
		}
		return true
	}
	image := strings.HasPrefix(c.ImageID, "sha256:") && lowerHex(strings.TrimPrefix(c.ImageID, "sha256:"), 64)
	network := lowerHex(c.NetworkID, 64)
	container := lowerHex(c.ContainerID, 64)
	if c.Action != "start" && c.BindIdentities != nil {
		return false
	}
	if c.Ports != nil {
		if c.Action != "recheck" || *c.Ports == nil || len(*c.Ports) > 256 {
			return false
		}
		for _, port := range *c.Ports {
			if port.HostPort == 0 || port.ContainerPort == 0 || (port.Protocol != "tcp" && port.Protocol != "udp") || (port.HostIP != "" && net.ParseIP(port.HostIP) == nil) {
				return false
			}
		}
	}
	if c.ProbePort != nil {
		p := c.ProbePort
		if c.Action != "recheck" || p.HostPort == 0 || !recoverylaunch.KumaProbePort(recoverylaunch.PortBinding{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol}) {
			return false
		}
	}
	if c.Action == "start" {
		if c.BindIdentities == nil || *c.BindIdentities == nil || len(*c.BindIdentities) > 256 {
			return false
		}
		for _, id := range *c.BindIdentities {
			if id.Inode == 0 || id.MountID == 0 {
				return false
			}
		}
	}
	switch c.Action {
	case "describe", "create_network", "compose_up":
		return c.Service == "" && c.ImageID == "" && c.NetworkID == "" && c.ContainerID == ""
	case "resolve_image":
		return validService(c.Service) && c.ImageID == "" && c.NetworkID == "" && c.ContainerID == ""
	case "create_container":
		return validService(c.Service) && image && network && c.ContainerID == ""
	case "start":
		return validService(c.Service) && c.ImageID == "" && c.NetworkID == "" && container
	case "check", "recheck":
		return validService(c.Service) && image && network && container
	default:
		return false
	}
}

func recheckFrame(raw map[string]json.RawMessage, req Request) bool {
	if !members(raw, []string{"schema_version", "operation", "job_id", "root", "parent", "name", "expected", "expected_published_identity", "launch"}, []string{"direct_parent"}) {
		return false
	}
	var expected map[string]json.RawMessage
	if json.Unmarshal(raw["expected"], &expected) != nil || !members(expected, []string{"root", "parent"}, nil) ||
		!identityMembers(expected["root"]) || !identityMembers(expected["parent"]) || !identityMembers(raw["expected_published_identity"]) {
		return false
	}
	var command map[string]json.RawMessage
	if json.Unmarshal(raw["launch"], &command) != nil || !members(command, []string{"action", "manifest_sha256", "service", "image_id", "network_id", "container_id"}, []string{"probe_port", "ports"}) {
		return false
	}
	if value, ok := command["probe_port"]; ok {
		var port map[string]json.RawMessage
		if json.Unmarshal(value, &port) != nil || !members(port, []string{"host_port", "container_port", "protocol"}, []string{"host_ip"}) {
			return false
		}
	}
	if value, ok := command["ports"]; ok {
		var ports []map[string]json.RawMessage
		if json.Unmarshal(value, &ports) != nil || ports == nil {
			return false
		}
		for _, port := range ports {
			if !members(port, []string{"host_port", "container_port", "protocol"}, []string{"host_ip"}) {
				return false
			}
		}
	}
	return true
}

// launchFrame checks exact field names and presence, including nested objects;
// typed validation alone cannot distinguish a missing field from a zero value.
func launchFrame(raw map[string]json.RawMessage, req Request) bool {
	if !members(raw, []string{"schema_version", "operation", "job_id", "root", "parent", "name", "expected", "expected_published_identity", "items", "launch"}, []string{"direct_parent"}) {
		return false
	}
	var expected map[string]json.RawMessage
	if json.Unmarshal(raw["expected"], &expected) != nil || !members(expected, []string{"root", "parent"}, nil) ||
		!identityMembers(expected["root"]) || !identityMembers(expected["parent"]) || !identityMembers(raw["expected_published_identity"]) {
		return false
	}
	var command map[string]json.RawMessage
	if json.Unmarshal(raw["launch"], &command) != nil || req.Launch == nil {
		return false
	}
	required := []string{"action", "manifest_sha256"}
	switch req.Launch.Action {
	case "describe", "create_network", "compose_up":
	case "resolve_image":
		required = append(required, "service")
	case "create_container":
		required = append(required, "service", "image_id", "network_id")
	case "start":
		required = append(required, "service", "container_id", "bind_identities")
	case "check":
		required = append(required, "service", "image_id", "network_id", "container_id")
	default:
		return false
	}
	if !members(command, required, nil) {
		return false
	}
	if req.Launch.Action == "start" {
		var binds []json.RawMessage
		if json.Unmarshal(command["bind_identities"], &binds) != nil || binds == nil || req.Launch.BindIdentities == nil || len(binds) != len(*req.Launch.BindIdentities) {
			return false
		}
		for _, bind := range binds {
			if !identityMembers(bind) {
				return false
			}
		}
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw["items"], &items) != nil || len(items) != len(req.Items) {
		return false
	}
	for i, item := range items {
		var required []string
		switch req.Items[i].Type {
		case "directory":
			required = []string{"path", "type"}
		case "regular":
			required = []string{"path", "type", "size", "sha256"}
		case "symlink":
			required = []string{"path", "type", "link_target"}
		default:
			return false
		}
		if !members(item, required, nil) {
			return false
		}
	}
	return true
}
