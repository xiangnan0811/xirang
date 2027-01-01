package recoverylaunch

import (
	"net"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// SplitPlan is private to the authorized recovery. Only DatabaseServices is
// sent to Y, which has no application manifests or client environment files.
type SplitPlan struct {
	ApplicationBridgeServices []string               `json:"application_bridge_services,omitempty"`
	ApplicationPorts          []SplitPort            `json:"application_ports,omitempty"`
	ApplicationImages         []string               `json:"application_images"`
	ApplicationPlatforms      []string               `json:"application_platforms"`
	DatabaseImages            []string               `json:"database_images"`
	DatabaseVolumes           []string               `json:"database_volumes,omitempty"`
	DatabaseServices          []SplitDatabaseService `json:"database_services"`
}

type SplitDatabaseService struct {
	Name          string `json:"name"`
	SourceName    string `json:"source_name"`
	ProjectDir    string `json:"project_dir"`
	ContainerName string `json:"container_name,omitempty"`
	Image         string `json:"image"`
	ImageID       string `json:"image_id"`
	Platform      string `json:"platform"`
	Archive       string `json:"archive"`
	Restart       string `json:"restart,omitempty"`
	User          string `json:"user,omitempty"`
	Database      string `json:"database,omitempty"`
}

func (s SplitDatabaseService) valid() bool {
	if len(s.Name) > 255 || len(s.SourceName) > 255 || !serviceName.MatchString(s.Name) || !serviceName.MatchString(s.SourceName) || !validRelative(s.ProjectDir) || s.ContainerName != "" && !containerName.MatchString(s.ContainerName) || !validImage(s.Image) || !IsPostgres(s.Image) || !imageDigest.MatchString(s.ImageID) || !validPlatform(s.Platform) {
		return false
	}
	if s.Archive != path.Join(s.ProjectDir, ".xirang-images", s.ImageID[7:]+".tar") {
		return false
	}
	for _, v := range []string{s.User, s.Database} {
		if len(v) > 63 || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
			return false
		}
	}
	switch s.Restart {
	case "", "no", "on-failure", "unless-stopped", "always":
		return true
	}
	return false
}

func ValidSplitDatabases(services []SplitDatabaseService) bool {
	if len(services) == 0 || len(services) > 128 {
		return false
	}
	names := map[string]bool{}
	sources := map[string]bool{}
	containers := map[string]bool{}
	for _, s := range services {
		key := s.ProjectDir + "\x00" + s.SourceName
		if !s.valid() || names[s.Name] || sources[key] || s.ContainerName != "" && containers[s.ContainerName] {
			return false
		}
		names[s.Name] = true
		sources[key] = true
		containers[s.ContainerName] = true
	}
	return true
}

func (s SplitDatabaseService) Service() ComposeService {
	return ComposeService{Name: s.Name, SourceName: s.SourceName, ProjectDir: s.ProjectDir, ContainerName: s.ContainerName, Image: s.Image, Platform: s.Platform, Copy: &ImageCopy{ID: s.ImageID, Archive: s.Archive, Platform: s.Platform}, Restart: s.Restart, RequiresPGImport: true, Environment: FixedEnvironment{"POSTGRES_USER": s.User, "POSTGRES_DB": s.Database}}
}

// SplitPort is frozen in the same authorized plan as the two target identities.
// An empty HostIP is an explicit wildcard, not a missing preview field.
type SplitPort struct {
	Service       string `json:"service"`
	HostIP        string `json:"host_ip"`
	HostPort      uint16 `json:"host_port"`
	ContainerPort uint16 `json:"container_port"`
	Protocol      string `json:"protocol"`
}

func (p SplitPort) Valid() bool {
	return len(p.Service) <= 255 && serviceName.MatchString(p.Service) && (p.HostIP == "" || net.ParseIP(p.HostIP) != nil) && p.HostPort != 0 && p.ContainerPort != 0 && (p.Protocol == "tcp" || p.Protocol == "udp")
}

func PlanSplit(spec *ComposeSpec) (*SplitPlan, bool) {
	if spec == nil || len(spec.Services) < 2 {
		return nil, false
	}
	var p SplitPlan
	for _, s := range spec.Services {
		if s.Copy == nil || !imageDigest.MatchString(s.Copy.ID) || !validPlatform(s.Copy.Platform) || s.Copy.Archive != path.Join(s.ProjectDir, ".xirang-images", s.Copy.ID[7:]+".tar") {
			return nil, false
		}
		p.ApplicationImages = append(p.ApplicationImages, s.Copy.Archive)
		p.ApplicationPlatforms = append(p.ApplicationPlatforms, s.Copy.Platform)
		if !IsPostgres(s.Image) {
			if s.RequiresPGImport {
				return nil, false
			}
			if len(s.Ports) > 0 {
				if !canBridge(s) {
					return nil, false
				}
				p.ApplicationBridgeServices = append(p.ApplicationBridgeServices, s.Name)
			}
			for _, port := range s.Ports {
				binding := SplitPort{Service: s.Name, HostIP: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: port.Protocol}
				if !binding.Valid() || len(p.ApplicationPorts) >= 256 {
					return nil, false
				}
				p.ApplicationPorts = append(p.ApplicationPorts, binding)
			}
			continue
		}
		if !s.RequiresPGImport || len(s.DependsOn) != 0 || len(s.Mounts) != 0 {
			return nil, false
		}
		p.DatabaseServices = append(p.DatabaseServices, SplitDatabaseService{Name: s.Name, SourceName: s.SourceName, ProjectDir: s.ProjectDir, ContainerName: s.ContainerName, Image: s.Image, ImageID: s.Copy.ID, Archive: s.Copy.Archive, Platform: s.Platform, Restart: s.Restart, User: s.Environment["POSTGRES_USER"], Database: s.Environment["POSTGRES_DB"]})
		p.DatabaseImages = append(p.DatabaseImages, s.Copy.Archive)
		for _, key := range s.RetiredPGVolumes {
			p.DatabaseVolumes = append(p.DatabaseVolumes, path.Join(s.ProjectDir, ".xirang-volumes", key))
		}
	}
	if len(p.DatabaseServices) == len(spec.Services) || !ValidSplitDatabases(p.DatabaseServices) {
		return nil, false
	}
	slices.Sort(p.ApplicationBridgeServices)
	slices.Sort(p.ApplicationImages)
	p.ApplicationImages = slices.Compact(p.ApplicationImages)
	slices.Sort(p.DatabaseImages)
	p.DatabaseImages = slices.Compact(p.DatabaseImages)
	slices.Sort(p.DatabaseVolumes)
	p.DatabaseVolumes = slices.Compact(p.DatabaseVolumes)
	return &p, true
}
