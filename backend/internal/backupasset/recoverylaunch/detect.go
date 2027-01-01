// Package recoverylaunch classifies verified restore data for a separately
// authorized launch. It never reads files or starts processes.
package recoverylaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type Status string

const (
	Supported     Status = "supported"
	Unrecognized  Status = "unrecognized"
	Unsupported   Status = "unsupported"
	DockerCompose        = "docker_compose"
)

type EntryType string

const (
	RegularFile EntryType = "file"
	Directory   EntryType = "directory"
	Symlink     EntryType = "symlink"
)

// Entry is a project-root-relative, slash-separated path and its verified type.
// The caller must supply the complete inventory of the selected restored project,
// including the manifest and directories, and preserve it at launch time.
type Entry struct {
	Path string
	Type EntryType
}

type HostPort struct {
	Service  string
	HostIP   string // Empty means all host interfaces.
	Port     uint16
	Protocol string // tcp or udp
}

type DataMount struct {
	Service  string
	Source   string // Project-root-relative path.
	Target   string // Absolute container path.
	Type     EntryType
	ReadOnly bool
}

type Service struct {
	Name          string
	ContainerName string // If set, caller must check for a conflicting container.
}

type Result struct {
	Missing        string `json:"-"` // Closed diagnostic for source preflight only.
	Status         Status
	Reason         string // Fixed, non-secret guidance; never contains manifest data.
	Method         string
	ManifestSHA256 string // Lowercase hex SHA-256 of the exact input bytes.
	Services       []Service
	HostPorts      []HostPort
	DataMounts     []DataMount
}

const (
	maxManifestBytes = 1 << 20
	maxEntries       = 100000
	maxYAMLNodes     = 20000
	maxDepth         = 32
)

const (
	registryLabel = `[a-z0-9](?:[a-z0-9-]*[a-z0-9])?`
	registryHost  = registryLabel + `(?:\.` + registryLabel + `)*`
	imageSegment  = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
)

var (
	serviceName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	imageName     = regexp.MustCompile(`^(?:` + registryHost + `(?::[0-9]+)?/)?` + imageSegment + `(?:/` + imageSegment + `)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?$`)
	imageDigest   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	envName       = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

func unsupported(reason string) Result { return Result{Status: Unsupported, Reason: reason} }

// DetectCompose recognizes only a deliberately restricted Compose subset. The
// manifest name is an exact project-root filename. The input inventory must be
// complete: absence or an unproven type never authorizes a mount. A supported
// result is evidence only; launch requires separate authorization, digest and
// inventory binding, and host conflict checks by the calling engine.
func DetectCompose(filename string, manifest []byte, inventory []Entry) Result {
	return detectCompose(filename, manifest, inventory, nil)
}

// CompileCompose returns the same non-secret classification as DetectCompose
// and, only when supported, a separate backend-only spec for the Engine. It
// does not verify that the input bytes or inventory still match the published
// restore; the caller must enforce those bindings before launching.
func CompileCompose(filename string, manifest []byte, inventory []Entry) (Result, *ComposeSpec) {
	spec := &ComposeSpec{}
	result := detectCompose(filename, manifest, inventory, spec)
	if result.Status != Supported {
		return result, nil
	}
	return result, spec
}

func detectCompose(filename string, manifest []byte, inventory []Entry, spec *ComposeSpec) Result {
	switch filename {
	case "compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml":
	default:
		return Result{Status: Unrecognized, Reason: "No recognized Compose manifest was selected; restore files without starting them."}
	}
	if len(manifest) == 0 || len(manifest) > maxManifestBytes || len(inventory) == 0 || len(inventory) > maxEntries {
		return unsupported("Provide a bounded Compose manifest and complete project inventory; otherwise restore files only.")
	}
	entries := make(map[string]EntryType, len(inventory))
	for _, e := range inventory {
		if !validRelative(e.Path) || (e.Type != RegularFile && e.Type != Directory && e.Type != Symlink) {
			return unsupported("The project inventory contains an unsafe path or unsupported file type; restore files only.")
		}
		if _, exists := entries[e.Path]; exists {
			return unsupported("The project inventory contains duplicate paths; restore files only.")
		}
		entries[e.Path] = e.Type
	}
	for p := range entries {
		for parent := path.Dir(p); parent != "."; parent = path.Dir(parent) {
			if entries[parent] != Directory {
				return unsupported("The project inventory does not prove each parent is a directory; restore files only.")
			}
		}
	}
	if entries[filename] != RegularFile {
		return unsupported("The selected Compose manifest is not proven to be a regular project file; restore files only.")
	}
	var doc yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 {
		return unsupported("The Compose manifest is invalid; restore files only.")
	}
	var extra yaml.Node
	if decoder.Decode(&extra) != io.EOF {
		return unsupported("Use a single Compose document; restore files only for this manifest.")
	}
	count := 0
	if !safeNode(doc.Content[0], 0, &count) {
		return unsupported("Remove interpolation, aliases, duplicate keys, or complex YAML; restore files only for this manifest.")
	}
	root, ok := mapping(doc.Content[0], "services", "version")
	if !ok || root["services"] == nil || (root["version"] != nil && !scalar(root["version"])) {
		return unsupported("Use only a services section in the Compose manifest; restore files only for unsupported options.")
	}
	services, ok := mapping(root["services"])
	if !ok || len(services) == 0 || len(services) > 128 {
		return unsupported("The Compose manifest must contain a bounded set of image-based services; restore files only.")
	}
	result := Result{Status: Supported, Method: DockerCompose}
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !serviceName.MatchString(name) {
			return unsupported("Use ordinary Compose service names; restore files only for this manifest.")
		}
		svc, ok := mapping(services[name], "image", "container_name", "environment", "ports", "restart", "volumes")
		if !ok || !scalar(svc["image"]) || !validImage(svc["image"].Value) {
			return unsupported("Use image-based services with supported options only; restore files only for this manifest.")
		}
		service := Service{Name: name}
		var compiled ComposeService
		if spec != nil {
			compiled.Name = name
			compiled.Image = svc["image"].Value
		}
		if n := svc["container_name"]; n != nil {
			if !scalar(n) || !containerName.MatchString(n.Value) {
				return unsupported("Use a fixed container name; restore files only for this manifest.")
			}
			service.ContainerName = n.Value
			if spec != nil {
				compiled.ContainerName = n.Value
			}
		}
		if n := svc["restart"]; n != nil {
			if !scalar(n) || (n.Value != "no" && n.Value != "always" && n.Value != "unless-stopped" && n.Value != "on-failure") {
				return unsupported("Use a fixed supported restart policy; restore files only for this manifest.")
			}
			if spec != nil {
				compiled.Restart = n.Value
			}
		}
		if n := svc["environment"]; n != nil {
			environment, ok := parseEnvironment(n, spec != nil)
			if !ok {
				return unsupported("Use fixed environment values; restore files only for this manifest.")
			}
			if spec != nil {
				compiled.Environment = environment
			}
		}
		probeableKuma := false
		if n := svc["ports"]; n != nil {
			if n.Kind != yaml.SequenceNode || len(n.Content) > 256 || len(result.HostPorts)+len(n.Content) > 256 {
				return unsupported("Use a bounded set of explicit fixed host ports; restore files only for this manifest.")
			}
			for _, p := range n.Content {
				port, containerPort, ok := parsePort(name, p)
				if !ok {
					return unsupported("Use explicit fixed host ports and protocols; restore files only for this manifest.")
				}
				if KumaProbePort(PortBinding{HostIP: port.HostIP, HostPort: port.Port, ContainerPort: containerPort, Protocol: port.Protocol}) {
					probeableKuma = true
				}
				result.HostPorts = append(result.HostPorts, port)
				if spec != nil {
					compiled.Ports = append(compiled.Ports, PortBinding{HostIP: port.HostIP, HostPort: port.Port, ContainerPort: containerPort, Protocol: port.Protocol})
				}
			}
		}
		if IsKuma(svc["image"].Value) && !probeableKuma {
			return unsupported("Publish the Kuma HTTP port 3001 on a loopback or wildcard TCP address to verify readiness; otherwise restore files only.")
		}
		if n := svc["volumes"]; n != nil {
			if n.Kind != yaml.SequenceNode || len(n.Content) > 256 || len(result.DataMounts)+len(n.Content) > 256 {
				return unsupported("Use a bounded set of project-local bind mounts with proven data; restore files only for this manifest.")
			}
			for _, v := range n.Content {
				mount, ok := parseMount(name, v, entries)
				if !ok {
					r := unsupported("Use project-local regular bind mounts with complete safe inventory; restore files only for this manifest.")
					r.Missing = "mount"
					return r
				}
				result.DataMounts = append(result.DataMounts, mount)
				if spec != nil {
					compiled.Mounts = append(compiled.Mounts, mount)
				}
			}
		}
		result.Services = append(result.Services, service)
		if spec != nil {
			spec.Services = append(spec.Services, compiled)
		}
	}
	sum := sha256.Sum256(manifest)
	result.ManifestSHA256 = hex.EncodeToString(sum[:])
	return result
}

func validRelative(p string) bool {
	return p != "" && len(p) <= 4096 && strings.Count(p, "/") <= 128 && p != "." && utf8.ValidString(p) && !strings.ContainsAny(p, "\\\x00\r\n") && !strings.HasPrefix(p, "/") && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../")
}

func safeNode(n *yaml.Node, depth int, count *int) bool {
	*count++
	if depth > maxDepth || *count > maxYAMLNodes || n.Anchor != "" || n.Kind == yaml.AliasNode || strings.Contains(n.Value, "$") {
		return false
	}
	switch n.Kind {
	case yaml.MappingNode:
		if n.Tag != "!!map" {
			return false
		}
	case yaml.SequenceNode:
		if n.Tag != "!!seq" {
			return false
		}
	case yaml.ScalarNode:
		if n.Tag != "!!str" && n.Tag != "!!int" && n.Tag != "!!bool" {
			return false
		}
	default:
		return false
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || seen[key.Value] {
				return false
			}
			seen[key.Value] = true
		}
	}
	for _, child := range n.Content {
		if !safeNode(child, depth+1, count) {
			return false
		}
	}
	return true
}

// With no allowed list, mapping accepts arbitrary keys (service names only).
func mapping(n *yaml.Node, allowed ...string) (map[string]*yaml.Node, bool) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, false
	}
	m := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if len(allowed) > 0 {
			found := false
			for _, a := range allowed {
				if key == a {
					found = true
					break
				}
			}
			if !found {
				return nil, false
			}
		}
		m[key] = n.Content[i+1]
	}
	return m, true
}

func validImage(s string) bool {
	name, digest, hasDigest := strings.Cut(s, "@")
	return len(name) <= 255 && imageName.MatchString(name) && (!hasDigest || imageDigest.MatchString(digest))
}

func scalar(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str" && n.Value != ""
}

func parseEnvironment(n *yaml.Node, compile bool) (FixedEnvironment, bool) {
	check := func(key, value string) bool {
		return envName.MatchString(key) && !strings.ContainsAny(value, "\x00\r\n")
	}
	var environment FixedEnvironment
	if compile {
		switch n.Kind {
		case yaml.MappingNode:
			environment = make(FixedEnvironment, len(n.Content)/2)
		case yaml.SequenceNode:
			environment = make(FixedEnvironment, len(n.Content))
		}
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			v := n.Content[i+1]
			key := n.Content[i].Value
			if v.Kind != yaml.ScalarNode || (v.Tag != "!!str" && v.Tag != "!!int" && v.Tag != "!!bool") || !check(key, v.Value) {
				return nil, false
			}
			if compile {
				value := v.Value
				if v.Tag != "!!str" {
					// Compose stringifies the decoded YAML scalar, not its source
					// spelling (for example 0x10 becomes 16). Explicit malformed
					// tags were already admitted by detection, so retain their text.
					var decoded any
					if v.Decode(&decoded) == nil {
						value = fmt.Sprint(decoded)
					}
				}
				environment[key] = value
			}
		}
		return environment, true
	}
	if n.Kind == yaml.SequenceNode {
		for _, v := range n.Content {
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
				return nil, false
			}
			key, value, ok := strings.Cut(v.Value, "=")
			if !ok || !check(key, value) {
				return nil, false
			}
			if compile {
				environment[key] = value
			}
		}
		return environment, true
	}
	return nil, false
}

func parsePort(service string, n *yaml.Node) (HostPort, uint16, bool) {
	result := HostPort{Service: service, Protocol: "tcp"}
	if !scalar(n) {
		return result, 0, false
	}
	s := n.Value
	if strings.Contains(s, "/") {
		var proto string
		s, proto, _ = strings.Cut(s, "/")
		if proto != "tcp" && proto != "udp" {
			return result, 0, false
		}
		result.Protocol = proto
	}
	parts := strings.Split(s, ":")
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]:")
		if end < 0 || net.ParseIP(s[1:end]) == nil {
			return result, 0, false
		}
		result.HostIP = s[1:end]
		parts = strings.Split(s[end+2:], ":")
	} else if len(parts) == 3 {
		if net.ParseIP(parts[0]) == nil {
			return result, 0, false
		}
		result.HostIP = parts[0]
		parts = parts[1:]
	}
	if len(parts) != 2 {
		return result, 0, false
	}
	host, err := strconv.ParseUint(parts[0], 10, 16)
	if err != nil || host == 0 {
		return result, 0, false
	}
	container, err := strconv.ParseUint(parts[1], 10, 16)
	if err != nil || container == 0 {
		return result, 0, false
	}
	result.Port = uint16(host)
	return result, uint16(container), true
}

func parseMount(service string, n *yaml.Node, entries map[string]EntryType) (DataMount, bool) {
	result := DataMount{Service: service}
	var source, target string
	if scalar(n) {
		parts := strings.Split(n.Value, ":")
		if len(parts) < 2 || len(parts) > 3 {
			return result, false
		}
		source, target = parts[0], parts[1]
		if len(parts) == 3 {
			if parts[2] != "ro" && parts[2] != "rw" {
				return result, false
			}
			result.ReadOnly = parts[2] == "ro"
		}
	} else {
		m, ok := mapping(n, "type", "source", "target", "read_only")
		if !ok || !scalar(m["type"]) || m["type"].Value != "bind" || !scalar(m["source"]) || !scalar(m["target"]) {
			return result, false
		}
		source, target = m["source"].Value, m["target"].Value
		if ro := m["read_only"]; ro != nil {
			if ro.Kind != yaml.ScalarNode || ro.Tag != "!!bool" || (ro.Value != "true" && ro.Value != "false") {
				return result, false
			}
			result.ReadOnly = ro.Value == "true"
		}
	}
	if !strings.HasPrefix(source, "./") || !validRelative(strings.TrimPrefix(source, "./")) || !strings.HasPrefix(target, "/") || path.Clean(target) != target || target == "/" || strings.ContainsAny(target, "\\\x00\r\n") {
		return result, false
	}
	source = strings.TrimPrefix(source, "./")
	if target == "/dev" || strings.HasPrefix(target, "/dev/") || path.Base(target) == "docker.sock" || path.Base(source) == "docker.sock" {
		return result, false
	}
	kind := entries[source]
	if kind != Directory && kind != RegularFile {
		return result, false
	}
	if kind == Directory {
		for p, t := range entries {
			if strings.HasPrefix(p, source+"/") && (t == Symlink || path.Base(p) == "docker.sock") {
				return result, false
			}
		}
	}
	result.Source, result.Target, result.Type = source, target, kind
	return result, true
}
