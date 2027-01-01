package recoverylaunch

import (
	"fmt"
	"io"
	"net"
	"strings"
)

// ComposeSpec is a backend-only launch specification. It may contain secrets
// from the recovered manifest and must not be sent to an API or written to a
// log. The caller must bind Result.ManifestSHA256 and the complete inventory
// to the published restore before using it.
type ComposeSpec struct {
	ExternalNetwork string           `json:"-"`
	ProjectBridge   bool             `json:"-"`
	Services        []ComposeService `json:"-"`
	Root            string           `json:"-"`
	Manifests       []string         `json:"-"`
	Imported        map[string]bool  `json:"-"` // Already running, independently verified database services.
}

// ComposeService describes one image-based service. An empty ContainerName
// means the caller chooses a name; an empty Restart means the Engine default
// (no automatic restart). Environment contains fixed overrides only: an absent
// key does not clear an environment value supplied by the image. Each Mount
// has a project-root-relative Source without the leading "./", an absolute
// container Target, a verified file/directory Type, and a ReadOnly flag.
type ComposeService struct {
	DefaultBridge       bool             `json:"-"`
	Name                string           `json:"-"`
	ContainerName       string           `json:"-"`
	Image               string           `json:"-"`
	Environment         FixedEnvironment `json:"-"`
	OriginalEnvironment FixedEnvironment `json:"-"`
	SourceKey           string           `json:"-"`
	Restart             string           `json:"-"`
	Ports               []PortBinding    `json:"-"`
	Mounts              []DataMount      `json:"-"`
	DependsOn           []string         `json:"-"`
	Platform            string           `json:"-"`
	Copy                *ImageCopy       `json:"-"`
	ProjectDir          string           `json:"-"`
	SourceName          string           `json:"-"`
	RequiresPGImport    bool             `json:"-"`
	RetiredPGVolumes    []string         `json:"-"`
}

// FixedEnvironment maps names to fixed values, including explicitly empty
// values. Repeated names in the list form use the last value.
type FixedEnvironment map[string]string

// PortBinding contains both sides of an explicit fixed port mapping. An empty
// HostIP means all host interfaces; Protocol is tcp or udp.
type PortBinding struct {
	HostIP        string
	HostPort      uint16
	ContainerPort uint16
	Protocol      string
}

// IsKuma identifies the image profile that requires an HTTP readiness check.
func IsKuma(image string) bool {
	name, _, _ := strings.Cut(image, "@")
	name, _, _ = strings.Cut(name, ":")
	return name == "louislam/uptime-kuma" || name == "docker.io/louislam/uptime-kuma" || name == "index.docker.io/louislam/uptime-kuma"
}

// KumaProbePort reports whether the published binding can be probed locally.
func KumaProbePort(p PortBinding) bool {
	if p.ContainerPort != 3001 || p.Protocol != "tcp" {
		return false
	}
	if p.HostIP == "" {
		return true
	}
	ip := net.ParseIP(p.HostIP)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// These values may contain secrets. Formatting and accidental JSON logging
// redact them; an Engine adapter must explicitly select the fields it needs.
func (ComposeSpec) String() string {
	return "[redacted compose spec]"
}

func (ComposeService) String() string {
	return "[redacted compose service]"
}

func (FixedEnvironment) String() string {
	return "[redacted environment]"
}

func (s ComposeSpec) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, s.String())
}

func (s ComposeService) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, s.String())
}

func (e FixedEnvironment) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, e.String())
}

func (FixedEnvironment) MarshalJSON() ([]byte, error) {
	return []byte(`"[redacted environment]"`), nil
}
