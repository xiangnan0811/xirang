package recoverytarget

import (
	"encoding/json"
	"net"
	"strings"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

// LaunchCommand carries authenticated selections. Split database credentials
// travel only in the private helper frame, never in the application manifest.
type LaunchCommand struct {
	BridgeID         string                                `json:"bridge_id,omitempty"`
	ApplicationPorts []recoverylaunch.SplitPort            `json:"application_ports,omitempty"`
	PGSplit          *PGSplit                              `json:"pg_split,omitempty"`
	DatabaseServices []recoverylaunch.SplitDatabaseService `json:"database_services,omitempty"`
	Action           string                                `json:"action"`
	PGImports        []PGImportCommand                     `json:"pg_imports,omitempty"`
	PGContainers     []string                              `json:"pg_containers,omitempty"`
	ManifestSHA256   string                                `json:"manifest_sha256"`
	Service          string                                `json:"service,omitempty"`
	ImageID          string                                `json:"image_id,omitempty"`
	NetworkID        string                                `json:"network_id,omitempty"`
	ContainerID      string                                `json:"container_id,omitempty"`
	BindIdentities   *[]Identity                           `json:"bind_identities,omitempty"`
	ProbePort        *ProbePort                            `json:"probe_port,omitempty"`
	Ports            *[]LaunchPort                         `json:"ports,omitempty"`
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
	BridgeID         string                 `json:"bridge_id,omitempty"`
	Service          string                 `json:"service"`
	ContainerID      string                 `json:"container_id"`
	ImageID          string                 `json:"image_id"`
	RepositoryDigest string                 `json:"repository_digest,omitempty"`
	NetworkID        string                 `json:"network_id"`
	Started          *bool                  `json:"started,omitempty"`
	ProbePort        *ProbePort             `json:"probe_port,omitempty"`
	Metadata         *LaunchServiceMetadata `json:"metadata,omitempty"`
}

// ValidRepositoryDigest keeps historical and non-auxiliary receipts readable.
func (e LaunchServiceEvidence) ValidRepositoryDigest() bool {
	return e.RepositoryDigest == "" || e.Metadata != nil && recoverylaunch.AuxiliaryDigestMatches(e.Metadata.Image, e.RepositoryDigest)
}

// LaunchResult is non-secret evidence, including project-relative bind paths.
// Unknown never authorizes a replay.
type LaunchResult struct {
	PGIdentities     []string                `json:"pg_identities,omitempty"`
	Status           recoverydocker.Status   `json:"status"`
	PGRoleBlocked    bool                    `json:"pg_role_blocked,omitempty"`
	PGImported       []string                `json:"pg_imported,omitempty"`
	PGContainers     []string                `json:"pg_containers,omitempty"`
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
	if c.ApplicationPorts != nil {
		if c.PGSplit == nil || c.Action != "compose_up" || len(c.ApplicationPorts) == 0 || len(c.ApplicationPorts) > 256 {
			return false
		}
		for _, p := range c.ApplicationPorts {
			if !p.Valid() {
				return false
			}
		}
	}
	if c.PGSplit != nil {
		if !validPGSplit(c) || c.Action == "describe" && c.PGImports != nil {
			return false
		}
		if c.Action == "pg_import" {
			if !recoverylaunch.ValidSplitDatabases(c.DatabaseServices) {
				return false
			}
		} else if c.DatabaseServices != nil {
			return false
		}
	} else if c.DatabaseServices != nil || c.Action == "pg_verify" {
		return false
	}
	if c.Action == "pg_import" || c.PGImports != nil {
		if (c.Action != "pg_import" && c.Action != "compose_up" && c.Action != "pg_verify") || !validPGImports(c.PGImports) {
			return false
		}
		if c.Action == "compose_up" && len(c.PGContainers) != len(c.PGImports) {
			return false
		}
	}
	if c.PGContainers != nil {
		if (c.Action != "compose_up" && c.Action != "pg_verify") || len(c.PGImports) == 0 {
			return false
		}
		for _, id := range c.PGContainers {
			if !lowerHex(id, 64) {
				return false
			}
		}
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
	network := lowerHex(c.NetworkID, 64) || c.Action == "recheck" && swarmPGID.MatchString(c.NetworkID)
	container := lowerHex(c.ContainerID, 64)
	if c.BridgeID != "" && (c.Action != "recheck" || !swarmPGID.MatchString(c.NetworkID) || !lowerHex(c.BridgeID, 64) || c.Ports == nil || len(*c.Ports) == 0) {
		return false
	}
	if c.Action == "recheck" && swarmPGID.MatchString(c.NetworkID) && c.Ports != nil && len(*c.Ports) > 0 && c.BridgeID == "" {
		return false
	}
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
	case "describe", "create_network", "compose_up", "pg_import", "pg_verify":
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
	if json.Unmarshal(raw["launch"], &command) != nil || !members(command, []string{"action", "manifest_sha256", "service", "image_id", "network_id", "container_id"}, []string{"probe_port", "ports", "bridge_id"}) {
		return false
	}
	if _, present := command["bridge_id"]; present && (req.Launch == nil || req.Launch.BridgeID == "") {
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
	if req.Launch.PGSplit != nil {
		if !validPGSplitFrame(command["pg_split"], req.Launch) {
			return false
		}
		required = append(required, "pg_split")
		if req.Launch.ApplicationPorts != nil {
			required = append(required, "application_ports")
			var frames []map[string]json.RawMessage
			if json.Unmarshal(command["application_ports"], &frames) != nil || len(frames) != len(req.Launch.ApplicationPorts) {
				return false
			}
			for _, frame := range frames {
				if !members(frame, []string{"service", "host_ip", "host_port", "container_port", "protocol"}, nil) {
					return false
				}
			}
		}
		if req.Launch.Action == "pg_import" {
			required = append(required, "database_services")
			if !validDatabaseServicesFrame(command["database_services"], req.Launch.DatabaseServices) {
				return false
			}
		}
	}
	switch req.Launch.Action {
	case "describe", "create_network":
	case "compose_up", "pg_import", "pg_verify":
		if req.Launch.Action == "pg_import" || req.Launch.PGImports != nil {
			if !validPGImportsFrame(command["pg_imports"], req.Launch.PGImports) {
				return false
			}
			required = append(required, "pg_imports")
			if req.Launch.Action == "compose_up" || req.Launch.Action == "pg_verify" {
				required = append(required, "pg_containers")
			}
		}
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
	return validItemsFrame(raw["items"], req.Items)
}
