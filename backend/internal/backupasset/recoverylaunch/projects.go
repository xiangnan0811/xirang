package recoverylaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type ImageCopy struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	Digest   string `json:"digest,omitempty"`
	Archive  string `json:"-"`
}

func IsManifest(p string) bool {
	switch path.Base(p) {
	case "compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml":
		return true
	}
	return false
}

var (
	errMissingEnvironment  = errors.New("compose environment unavailable")
	errMissingMount        = errors.New("compose mount unavailable")
	errMissingArchitecture = errors.New("unsupported image architecture")
)

// CompileProjects consumes only files selected by the authenticated inventory.
// Read errors are distinct from unsupported input, so callers retain revocation
// and source drift failures. The single manifest identity remains compatible.
func CompileProjects(inventory []Entry, read func(string) ([]byte, error)) (Result, *ComposeSpec, error) {
	return compileProjects(inventory, read, nil, nil, nil)
}

// DeliveredProject maps the original project and service to a verified
// container label. Never renumber services from a single source subset.
type DeliveredProject struct {
	Output       string
	ServiceByKey map[string]string
}

// CompileDeliveredProjects never uses prior image archives as proof of a live
// image. Only an authenticated import receipt can retire the old PGDATA mount.
func CompileDeliveredProjects(inventory []Entry, read func(string) ([]byte, error), imported map[string][]string, containers map[string]string, delivery ...DeliveredProject) (Result, *ComposeSpec, error) {
	selected := make([]Entry, 0, len(inventory))
	for _, e := range inventory {
		if strings.Contains("/"+e.Path+"/", "/.xirang-images/") {
			continue
		}
		selected = append(selected, e)
	}
	var binding *DeliveredProject
	if len(delivery) > 0 {
		binding = &delivery[0]
	}
	return compileProjects(selected, read, imported, containers, binding)
}

func compileProjects(inventory []Entry, read func(string) ([]byte, error), imported map[string][]string, containers map[string]string, delivery *DeliveredProject) (Result, *ComposeSpec, error) {
	spec := &ComposeSpec{}
	types := make(map[string]EntryType, len(inventory))
	roots := map[string]bool{}
	reject := func() (Result, *ComposeSpec, error) {
		r := unsupported("Compose configuration, data or dependencies could not be verified; restore files only.")
		r.Missing = "config"
		return r, nil, nil
	}
	if len(inventory) > maxEntries {
		return reject()
	}
	for _, item := range inventory {
		if !validRelative(item.Path) || types[item.Path] != "" {
			return reject()
		}
		types[item.Path] = item.Type
		if IsManifest(item.Path) {
			root := path.Dir(item.Path)
			if roots[root] || item.Type != RegularFile {
				return reject()
			}
			roots[root] = true
			spec.Manifests = append(spec.Manifests, item.Path)
		}
	}
	if len(spec.Manifests) == 0 {
		return Result{Status: Unrecognized, Reason: "No recognized Compose manifest was selected; restore files without starting them."}, nil, nil
	}
	if len(roots) > 128 {
		return reject()
	}
	if len(roots) > 1 {
		for root := range roots {
			if root != "." && types[root] != Directory {
				return reject()
			}
		}
	}
	sort.Strings(spec.Manifests)
	result := Result{Status: Supported, Method: DockerCompose}
	sum := sha256.New()
	managed := false
	budget := 8 << 20
	for _, manifest := range spec.Manifests {
		root := path.Dir(manifest)
		if root == "." {
			root = ""
		}
		prefix := ""
		if root != "" {
			prefix = root + "/"
		}
		if len(roots) == 1 {
			spec.Root = root
		}
		local := make([]Entry, 0)
		for _, item := range inventory {
			if strings.HasPrefix(item.Path, prefix) {
				local = append(local, Entry{Path: strings.TrimPrefix(item.Path, prefix), Type: item.Type})
			}
		}
		load := func(name string) ([]byte, error) {
			if !validRelative(name) || types[prefix+name] != RegularFile || budget <= 0 {
				return nil, errInvalidProject
			}
			data, err := read(prefix + name)
			if err != nil {
				return nil, err
			}
			if name == ".xirang-images/index.json" || name == ".xirang-images/pg-import.json" || name == ".xirang-images/bridge.json" {
				managed = true
				digest := sha256.Sum256(data)
				sum.Write([]byte(prefix + name + "\x00"))
				sum.Write(digest[:])
			}
			budget -= len(data)
			if len(data) > maxManifestBytes || budget < 0 {
				return nil, errInvalidProject
			}
			return data, nil
		}
		raw, err := load(path.Base(manifest))
		if errors.Is(err, errInvalidProject) {
			return reject()
		}
		if err != nil {
			return Result{}, nil, err
		}
		digest := sha256.Sum256(raw)
		result.ManifestSHA256 = hex.EncodeToString(digest[:])
		sum.Write([]byte(manifest + "\x00"))
		sum.Write(digest[:])
		var archived []string
		if kind := types[prefix+".xirang-images/pg-import.json"]; kind != "" {
			if kind != RegularFile {
				return reject()
			}
			data, err := load(".xirang-images/pg-import.json")
			if err != nil {
				return Result{}, nil, err
			}
			if json.Unmarshal(data, &archived) != nil || len(archived) == 0 || len(archived) > 128 {
				return reject()
			}
		}
		resolve := func(name string) (string, string) {
			if delivery == nil || len(delivery.ServiceByKey) == 0 {
				return name, ""
			}
			key := ComposeSourceKey(ComposeService{ProjectDir: path.Join(delivery.Output, root), SourceName: name})
			return delivery.ServiceByKey[key], key
		}
		project, err := compileProject(path.Base(manifest), raw, local, load, types[prefix+".env"] != "", types[prefix+".xirang-images"] != "", archived, func(name string) bool { service, _ := resolve(name); return len(imported[service]) > 0 })
		if err == errMissingEnvironment || err == errMissingMount || err == errMissingArchitecture {
			r, _, _ := reject()
			switch err {
			case errMissingEnvironment:
				r.Missing = "secret"
			case errMissingMount:
				r.Missing = "mount"
			case errMissingArchitecture:
				r.Missing = "architecture"
			}
			return r, nil, nil
		}
		if errors.Is(err, errInvalidProject) {
			return reject()
		}
		if err != nil {
			return Result{}, nil, err
		}
		if types[prefix+".xirang-images/bridge.json"] != "" {
			proof, err := load(".xirang-images/bridge.json")
			if errors.Is(err, errInvalidProject) {
				return reject()
			}
			if err != nil {
				return Result{}, nil, err
			}
			if !bindBridgeProof(project, proof) {
				return reject()
			}
		}
		for _, s := range project.Services {
			s.ProjectDir = root
			s.SourceName = s.Name
			s.Name, s.SourceKey = resolve(s.SourceName)
			if s.Name == "" {
				return reject()
			}
			if s.Copy != nil {
				s.Copy.Archive = prefix + s.Copy.Archive
			}
			if len(roots) > 1 {
				for i := range s.Mounts {
					s.Mounts[i].Source = prefix + s.Mounts[i].Source
				}
			}
			spec.Services = append(spec.Services, s)
		}
		if len(spec.Services) > 128 {
			return reject()
		}
	}
	if len(roots) > 1 || managed {
		result.ManifestSHA256 = hex.EncodeToString(sum.Sum(nil))
	}
	if !orderServices(spec, containers) {
		r, _, _ := reject()
		r.Missing = "dependency"
		return r, nil, nil
	}
	for _, s := range spec.Services {
		result.Services = append(result.Services, Service{Name: s.Name, ContainerName: s.ContainerName})
		result.DataMounts = append(result.DataMounts, s.Mounts...)
		for _, p := range s.Ports {
			result.HostPorts = append(result.HostPorts, HostPort{Service: s.Name, HostIP: p.HostIP, Port: p.HostPort, Protocol: p.Protocol})
		}
	}
	if len(result.DataMounts) > 256 || len(result.HostPorts) > 256 {
		return reject()
	}
	return result, spec, nil
}

func stripKeys(node *yaml.Node, keys ...string) {
	out := node.Content[:0]
pairs:
	for i := 0; i < len(node.Content); i += 2 {
		for _, k := range keys {
			if node.Content[i].Value == k {
				continue pairs
			}
		}
		out = append(out, node.Content[i], node.Content[i+1])
	}
	node.Content = out
}

func compileProject(name string, raw []byte, inventory []Entry, load func(string) ([]byte, error), dotenv, images bool, archived []string, imported func(string) bool) (*ComposeSpec, error) {
	var doc, extra yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(&extra) != io.EOF {
		return nil, errInvalidProject
	}
	root := doc.Content[0]
	vars := FixedEnvironment{}
	if dotenv {
		data, err := load(".env")
		if err != nil {
			return nil, err
		}
		if err = parseDotEnv(data, vars, vars); err != nil {
			return nil, errMissingEnvironment
		}
	}
	count, size := 0, 0
	resolveFailure := errInvalidProject
	var resolve func(*yaml.Node, int) bool
	resolve = func(n *yaml.Node, depth int) bool {
		count++
		if depth > maxDepth || count > maxYAMLNodes || n.Anchor != "" || n.Kind == yaml.AliasNode {
			return false
		}
		if n.Kind == yaml.ScalarNode {
			v, err := expandValue(n.Value, vars)
			if err != nil {
				resolveFailure = errMissingEnvironment
				return false
			}
			size += len(v)
			if size > maxManifestBytes {
				return false
			}
			n.Value = v
		}
		seen := map[string]bool{}
		for i, c := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 0 {
				if c.Tag != "!!str" || c.Kind != yaml.ScalarNode || strings.Contains(c.Value, "$") || seen[c.Value] {
					return false
				}
				seen[c.Value] = true
				continue
			}
			if !resolve(c, depth+1) {
				return false
			}
		}
		return true
	}
	if !resolve(root, 0) {
		return nil, resolveFailure
	}
	top, ok := mapping(root, "services", "version", "volumes", "name")
	if !ok {
		return nil, errInvalidProject
	}
	services, ok := mapping(top["services"])
	if !ok || len(services) > 128 {
		return nil, errInvalidProject
	}
	volumes := map[string]*yaml.Node{}
	if n := top["volumes"]; n != nil {
		volumes, ok = mapping(n)
		if !ok {
			return nil, errInvalidProject
		}
		for key, v := range volumes {
			emptyVolume := v.Tag == "!!null" || v.Tag == "!!map" && len(v.Content) == 0
			if !serviceName.MatchString(key) || !emptyVolume {
				return nil, errInvalidProject
			}
		}
	}
	stripKeys(root, "volumes", "name")
	var copies map[string]ImageCopy
	if images {
		data, err := load(".xirang-images/index.json")
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(data, &copies) != nil {
			return nil, errInvalidProject
		}
	}
	logical := map[string]bool{}
	for _, svc := range archived {
		if logical[svc] || services[svc] == nil {
			return nil, errInvalidProject
		}
		logical[svc] = true
	}
	options := map[string]ComposeService{}
	for key, n := range services {
		fields, ok := mapping(n)
		if !ok {
			return nil, errInvalidProject
		}
		var opt ComposeService
		var err error
		opt.Environment, err = serviceEnvironment(fields, vars, load)
		if errors.Is(err, errInvalidProject) {
			return nil, errMissingEnvironment
		}
		if err != nil {
			return nil, err
		}
		if p := fields["platform"]; p != nil {
			if !scalar(p) || !validPlatform(p.Value) {
				return nil, errMissingArchitecture
			}
			opt.Platform = strings.TrimSuffix(p.Value, "/v8")
		}
		if d := fields["depends_on"]; d != nil {
			switch d.Kind {
			case yaml.SequenceNode:
				for _, v := range d.Content {
					if !scalar(v) {
						return nil, errInvalidProject
					}
					opt.DependsOn = append(opt.DependsOn, v.Value)
				}
			case yaml.MappingNode:
				deps, _ := mapping(d)
				for dep, v := range deps {
					opts, ok := mapping(v, "condition")
					if !ok || !scalar(opts["condition"]) || opts["condition"].Value != "service_started" {
						return nil, errInvalidProject
					}
					opt.DependsOn = append(opt.DependsOn, dep)
				}
			default:
				return nil, errInvalidProject
			}
		}
		if logical[key] || imported(key) {
			if !scalar(fields["image"]) || !IsPostgres(fields["image"].Value) {
				return nil, errInvalidProject
			}
			opt.RequiresPGImport = true
			if mounts := fields["volumes"]; mounts != nil {
				if mounts.Kind != yaml.SequenceNode || len(mounts.Content) > 1 {
					return nil, errMissingMount
				}
				for _, m := range mounts.Content {
					volume, ok := pgDataVolume(m)
					if !ok {
						return nil, errMissingMount
					}
					if bind, relative := strings.CutPrefix(volume, "./"); relative {
						if !retiredPGBind(inventory, bind) {
							return nil, errMissingMount
						}
					} else {
						if volumes[volume] == nil {
							return nil, errMissingMount
						}
						opt.RetiredPGVolumes = append(opt.RetiredPGVolumes, volume)
					}
				}
			}
			stripKeys(n, "volumes")
			delete(fields, "volumes")
		}
		if mounts := fields["volumes"]; mounts != nil {
			for _, m := range mounts.Content {
				if scalar(m) {
					source, rest, found := strings.Cut(m.Value, ":")
					if found && volumes[source] != nil {
						m.Value = "./.xirang-volumes/" + source + ":" + rest
					}
				}
				if attrs, ok := mapping(m); ok && scalar(attrs["type"]) && attrs["type"].Value == "volume" && scalar(attrs["source"]) && volumes[attrs["source"].Value] != nil {
					attrs["type"].Value = "bind"
					attrs["source"].Value = "./.xirang-volumes/" + attrs["source"].Value
				}
			}
		}
		if images {
			if !scalar(fields["image"]) {
				return nil, errInvalidProject
			}
			ref := fields["image"].Value
			copy := copies[ref]
			if !imageDigest.MatchString(copy.ID) || !validPlatform(copy.Platform) || opt.Platform != "" && opt.Platform != copy.Platform || copy.Digest != "" && (!validImage(copy.Digest) || !strings.Contains(copy.Digest, "@")) {
				return nil, errInvalidProject
			}
			if _, digest, pinned := strings.Cut(ref, "@"); pinned && !strings.HasSuffix(copy.Digest, "@"+digest) {
				return nil, errInvalidProject
			}
			copy.Archive = ".xirang-images/" + copy.ID[7:] + ".tar"
			found := false
			for _, e := range inventory {
				if e.Path == copy.Archive && e.Type == RegularFile {
					found = true
					break
				}
			}
			if !found {
				return nil, errInvalidProject
			}
			opt.Copy = &copy
			opt.Platform = copy.Platform
		}
		options[key] = opt
		stripKeys(n, "env_file", "environment", "depends_on", "platform")
	}
	normalized, err := yaml.Marshal(root)
	if err != nil {
		return nil, errInvalidProject
	}
	classification, spec := CompileCompose(name, normalized, inventory)
	if classification.Missing == "mount" {
		return nil, errMissingMount
	}
	if spec == nil {
		return nil, errInvalidProject
	}
	for i := range spec.Services {
		s := &spec.Services[i]
		opt := options[s.Name]
		s.Environment, s.DependsOn, s.Platform, s.Copy = opt.Environment, opt.DependsOn, opt.Platform, opt.Copy
		s.RequiresPGImport, s.RetiredPGVolumes = opt.RequiresPGImport, opt.RetiredPGVolumes
	}
	return spec, nil
}
func validPlatform(s string) bool {
	return s == "linux/amd64" || s == "linux/arm64" || s == "linux/arm64/v8"
}
