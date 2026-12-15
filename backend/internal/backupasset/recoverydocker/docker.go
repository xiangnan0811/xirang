// Package recoverydocker is the private Docker Engine port for the on-demand
// Linux helper. It does not authorize jobs or establish filesystem ownership.
// Mutations re-observe exact IDs, but Docker's API permits name fallback and
// cannot atomically prevent a Docker administrator replacing an object after
// inspection. Such administration is trusted by the caller's launch contract.
// The caller must durably record each receipt before initiating another effect.
package recoverydocker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	apiVersion      = "1.44"
	socketPath      = "/var/run/docker.sock"
	requestBudget   = 15 * time.Second
	pullBudget      = 2 * time.Minute
	probeBudget     = 5 * time.Second
	maxResponse     = 1 << 20
	maxPullResponse = 8 << 20
	maxRequest      = 4 << 20
)

// Status is deliberately closed; it contains no Engine response or input data.
// Unknown means an effect may have happened and must not be replayed blindly.
type Status string

const (
	OK          Status = "ok"
	Conflict    Status = "conflict"
	Rejected    Status = "rejected"
	Unavailable Status = "unavailable"
	Unknown     Status = "unknown"
	Running     Status = "running"
	NotRunning  Status = "not_running"
	NotReady    Status = "not_ready"
)

// IDs are full Engine IDs, never names or abbreviated IDs. Receipts may retain
// them for later exact-ID operations; callers must authorize their provenance.
type ImageID string
type NetworkID string
type ContainerID string

type Client struct {
	http  *http.Client
	probe *http.Client
}

// Open connects only to the conventional local Linux Docker socket. Docker
// environment variables, CLI contexts, proxies and remote endpoints are ignored.
func Open(ctx context.Context) (*Client, Status) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}
	return open(ctx, transport)
}

// OpenWithTransport supplies the HTTP boundary for tests; production uses Open.
func OpenWithTransport(ctx context.Context, transport http.RoundTripper) (*Client, Status) {
	if transport == nil {
		return nil, Unavailable
	}
	return open(ctx, transport)
}

// OpenWithTransports injects both boundaries for tests; production uses Open.
func OpenWithTransports(ctx context.Context, engine, probe http.RoundTripper) (*Client, Status) {
	if engine == nil || probe == nil {
		return nil, Unavailable
	}
	client, status := open(ctx, engine)
	if client != nil {
		client.probe.Transport = probe
	}
	return client, status
}

func open(ctx context.Context, transport http.RoundTripper) (*Client, Status) {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &Client{
		http:  &http.Client{Transport: transport, CheckRedirect: noRedirect},
		probe: &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true}, CheckRedirect: noRedirect},
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, "/_ping", nil)
	if err != nil {
		return nil, Unavailable
	}
	body, ok := boundedBody(resp, 32)
	if !ok || resp.StatusCode != http.StatusOK || string(body) != "OK" {
		return nil, Unavailable
	}
	resp, err = c.request(ctx, http.MethodGet, "/version", nil)
	if err != nil {
		return nil, Unavailable
	}
	body, ok = boundedBody(resp, maxResponse)
	var version struct {
		APIVersion    string `json:"ApiVersion"`
		MinAPIVersion string `json:"MinAPIVersion"`
		OS            string `json:"Os"`
	}
	if !ok || resp.StatusCode != http.StatusOK || !decodeJSON(body, &version) || version.OS != "linux" || !supportsAPI(version.MinAPIVersion, version.APIVersion) {
		return nil, Unavailable
	}
	return c, OK
}

func supportsAPI(minimum, maximum string) bool {
	parse := func(v string) (int, int, bool) {
		parts := strings.Split(v, ".")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return 0, 0, false
		}
		for _, p := range parts {
			for _, r := range p {
				if r < '0' || r > '9' {
					return 0, 0, false
				}
			}
		}
		major, e1 := strconv.Atoi(parts[0])
		minor, e2 := strconv.Atoi(parts[1])
		return major, minor, e1 == nil && e2 == nil
	}
	a, b, ok1 := parse(minimum)
	x, y, ok2 := parse(maximum)
	return ok1 && ok2 && (a < 1 || a == 1 && b <= 44) && (x > 1 || x == 1 && y >= 44)
}

func (c *Client) request(ctx context.Context, method, endpoint string, payload []byte) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker.local"+endpoint, body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.http.Do(req)
}

func boundedBody(resp *http.Response, limit int64) ([]byte, bool) {
	b, ok, _ := boundedBodyWithError(resp, limit)
	return b, ok
}

func boundedBodyWithError(resp *http.Response, limit int64) ([]byte, bool, error) {
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	return b, err == nil && int64(len(b)) <= limit, err
}

// Only a proven elapsed request deadline is transient. Other read errors and
// malformed or conflicting identities remain indeterminate.
func readOnlyInspectionError(ctx context.Context, err error) Status {
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Unavailable
	}
	return Unknown
}

func decodeJSON(data []byte, out any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if dec.Decode(out) != nil {
		return false
	}
	var extra any
	return dec.Decode(&extra) == io.EOF
}

func mutationFailure(code int) Status {
	switch code {
	case http.StatusConflict:
		return Conflict
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound:
		return Rejected
	default:
		return Unknown
	}
}

var (
	namePattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	envPattern   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	imagePattern = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*(?::[0-9]+)?/)?[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?$`)
)

func validID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
func validImageID(id ImageID) bool {
	return strings.HasPrefix(string(id), "sha256:") && validID(strings.TrimPrefix(string(id), "sha256:"))
}
func validName(s string) bool { return len(s) <= 255 && namePattern.MatchString(s) }
func validText(s string) bool {
	return len(s) <= 4096 && utf8.ValidString(s) && !strings.ContainsAny(s, "\\\x00\r\n")
}
func validRelative(s string) bool {
	return s != "" && s != "." && validText(s) && !strings.HasPrefix(s, "/") && path.Clean(s) == s && s != ".." && !strings.HasPrefix(s, "../")
}
func validAbsolute(s string) bool {
	return s != "/" && validText(s) && strings.HasPrefix(s, "/") && path.Clean(s) == s
}

func validImageRef(ref string) bool {
	name, digest, hasDigest := strings.Cut(ref, "@")
	return len(name) <= 255 && imagePattern.MatchString(name) && (!hasDigest || strings.HasPrefix(digest, "sha256:") && validID(strings.TrimPrefix(digest, "sha256:")))
}

// ValidImageReference applies the same reference boundary as launch.
func ValidImageReference(ref string) bool { return validImageRef(ref) }

// ResolveImage returns an immutable ID for the exact profile reference. A
// missing local image is pulled without credentials, within a bounded budget;
// streamed errors, oversized/truncated responses and timeouts are unavailable.
func (c *Client) ResolveImage(ctx context.Context, ref string) (ImageID, Status) {
	if !validImageRef(ref) {
		return "", Rejected
	}
	id, code := c.inspectImage(ctx, ref)
	if code == http.StatusOK {
		if validImageID(id) {
			return id, OK
		}
		return "", Unavailable
	}
	if code != http.StatusNotFound {
		return "", Unavailable
	}
	// An untagged Docker pull can mean all tags. Compose's untagged reference
	// means latest, so make that tag explicit when pulling.
	pullRef := ref
	last := ref[strings.LastIndex(ref, "/")+1:]
	if !strings.ContainsAny(last, ":@") {
		pullRef += ":latest"
	}
	pullCtx, cancel := context.WithTimeout(ctx, pullBudget)
	defer cancel()
	query := url.Values{"fromImage": {pullRef}}
	resp, err := c.request(pullCtx, http.MethodPost, "/v"+apiVersion+"/images/create?"+query.Encode(), nil)
	if err != nil {
		return "", Unavailable
	}
	ok := resp.StatusCode == http.StatusOK && validPull(resp.Body)
	_ = resp.Body.Close()
	if !ok {
		return "", Unavailable
	}
	id, code = c.inspectImage(ctx, ref)
	if code != http.StatusOK || !validImageID(id) {
		return "", Unavailable
	}
	return id, OK
}

func validPull(body io.Reader) bool {
	limited := &io.LimitedReader{R: body, N: maxPullResponse + 1}
	dec := json.NewDecoder(limited)
	count := 0
	for {
		var event struct {
			Status      string          `json:"status"`
			Error       string          `json:"error"`
			ErrorDetail json.RawMessage `json:"errorDetail"`
		}
		err := dec.Decode(&event)
		if err == io.EOF {
			return count > 0 && limited.N > 0
		}
		if err != nil || event.Status == "" || event.Error != "" || len(event.ErrorDetail) != 0 && string(event.ErrorDetail) != "null" {
			return false
		}
		count++
	}
}

func (c *Client) inspectImage(ctx context.Context, ref string) (ImageID, int) {
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/images/"+url.PathEscape(ref)+"/json", nil)
	if err != nil {
		return "", 0
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok {
		return "", 0
	}
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode
	}
	var result struct {
		ID ImageID `json:"Id"`
	}
	if !decodeJSON(body, &result) {
		return "", 0
	}
	return result.ID, resp.StatusCode
}

// CreateNetwork creates a fresh job-named bridge and returns only its exact ID.
// It never finds, adopts or removes a network by name.
func (c *Client) CreateNetwork(ctx context.Context, name string) (NetworkID, Status) {
	if !validName(name) {
		return "", Rejected
	}
	payload, _ := json.Marshal(struct {
		Name           string `json:"Name"`
		Driver         string `json:"Driver"`
		CheckDuplicate bool   `json:"CheckDuplicate"`
	}{name, "bridge", true})
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodPost, "/v"+apiVersion+"/networks/create", payload)
	if err != nil {
		return "", Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok {
		return "", Unknown
	}
	if resp.StatusCode != http.StatusCreated {
		return "", mutationFailure(resp.StatusCode)
	}
	var result struct {
		ID NetworkID `json:"Id"`
	}
	if !decodeJSON(body, &result) || !validID(string(result.ID)) {
		return "", Unknown
	}
	return result.ID, OK
}

// BindKind is the expected source type established by the caller's inventory
// and filesystem validation, not a request for Docker to create a source.
type BindKind string

const (
	BindFile      BindKind = "file"
	BindDirectory BindKind = "directory"
)

// Bind describes a project-relative, already validated source. The caller must
// validate the root, source type and identity immediately before Docker opens it;
// Docker accepts pathnames, not helper-pinned file descriptors.
type Bind struct {
	Source   string
	Kind     BindKind
	Target   string
	ReadOnly bool
}

// Port is an explicit host/container port pair. HostIP is passed unchanged;
// choosing IPv4-only or dual-stack semantics belongs to the caller.
type Port struct {
	HostIP        string
	HostPort      uint16
	ContainerPort uint16
	Protocol      string
}
type Environment struct {
	Name  string
	Value string
}
type RestartPolicy string

const (
	RestartNo            RestartPolicy = "no"
	RestartAlways        RestartPolicy = "always"
	RestartUnlessStopped RestartPolicy = "unless-stopped"
	RestartOnFailure     RestartPolicy = "on-failure"
)

// ContainerSpec is private helper input, never a public response. Name must be
// a unique client-supplied reservation; Network must be a retained network ID.
// The caller must authorize the spec and validate/pin the restored project paths.
type ContainerSpec struct {
	Name        string
	Image       ImageID
	Network     NetworkID
	Alias       string
	ProjectRoot string
	Environment []Environment
	Mounts      []Bind
	Ports       []Port
	Restart     RestartPolicy
}

type engineMount struct {
	Type        string `json:"Type"`
	Source      string `json:"Source"`
	Target      string `json:"Target"`
	ReadOnly    bool   `json:"ReadOnly"`
	BindOptions struct {
		CreateMountpoint bool `json:"CreateMountpoint"`
		NonRecursive     bool `json:"NonRecursive"`
	} `json:"BindOptions"`
}
type enginePortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}
type endpointConfig struct {
	Aliases []string `json:"Aliases"`
}
type containerCreate struct {
	Image        ImageID             `json:"Image"`
	Env          []string            `json:"Env,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	HostConfig   struct {
		NetworkMode   string                         `json:"NetworkMode"`
		Mounts        []engineMount                  `json:"Mounts,omitempty"`
		PortBindings  map[string][]enginePortBinding `json:"PortBindings,omitempty"`
		RestartPolicy struct {
			Name RestartPolicy `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	NetworkingConfig struct {
		EndpointsConfig map[string]endpointConfig `json:"EndpointsConfig"`
	} `json:"NetworkingConfig"`
}

func compileContainer(spec ContainerSpec) (containerCreate, bool) {
	var result containerCreate
	if !validName(spec.Name) || !validImageID(spec.Image) || !validID(string(spec.Network)) || !validName(spec.Alias) || !validAbsolute(spec.ProjectRoot) || len(spec.Mounts) > 256 || len(spec.Ports) > 256 || len(spec.Environment) > 10000 {
		return result, false
	}
	switch spec.Restart {
	case "", RestartNo, RestartAlways, RestartUnlessStopped, RestartOnFailure:
	default:
		return result, false
	}
	result.Image = spec.Image
	result.HostConfig.NetworkMode = string(spec.Network)
	result.HostConfig.RestartPolicy.Name = spec.Restart
	result.NetworkingConfig.EndpointsConfig = map[string]endpointConfig{string(spec.Network): {Aliases: []string{spec.Alias}}}
	seenEnv := make(map[string]bool, len(spec.Environment))
	envBytes := 0
	for _, e := range spec.Environment {
		envBytes += len(e.Name) + len(e.Value) + 2
		if envBytes > 1<<20 || !envPattern.MatchString(e.Name) || !utf8.ValidString(e.Value) || strings.ContainsAny(e.Value, "\x00\r\n") || seenEnv[e.Name] {
			return result, false
		}
		seenEnv[e.Name] = true
		result.Env = append(result.Env, e.Name+"="+e.Value)
	}
	for _, mount := range spec.Mounts {
		if !validRelative(mount.Source) || !validAbsolute(mount.Target) || mount.Kind != BindFile && mount.Kind != BindDirectory {
			return result, false
		}
		m := engineMount{Type: "bind", Source: path.Join(spec.ProjectRoot, mount.Source), Target: mount.Target, ReadOnly: mount.ReadOnly}
		m.BindOptions.NonRecursive = true
		result.HostConfig.Mounts = append(result.HostConfig.Mounts, m)
	}
	if len(spec.Ports) > 0 {
		result.ExposedPorts = make(map[string]struct{})
		result.HostConfig.PortBindings = make(map[string][]enginePortBinding)
	}
	for _, p := range spec.Ports {
		if p.HostPort == 0 || p.ContainerPort == 0 || p.Protocol != "tcp" && p.Protocol != "udp" || p.HostIP != "" && net.ParseIP(p.HostIP) == nil {
			return result, false
		}
		key := strconv.Itoa(int(p.ContainerPort)) + "/" + p.Protocol
		result.ExposedPorts[key] = struct{}{}
		result.HostConfig.PortBindings[key] = append(result.HostConfig.PortBindings[key], enginePortBinding{HostIP: p.HostIP, HostPort: strconv.Itoa(int(p.HostPort))})
	}
	return result, true
}

// CreateContainer atomically reserves the explicit name at the Engine. The
// network and alias are set in the same create, avoiding default-bridge access.
// Persist its returned ID before any subsequent mutating operation.
func (c *Client) CreateContainer(ctx context.Context, spec ContainerSpec) (ContainerID, Status) {
	input, ok := compileContainer(spec)
	if !ok {
		return "", Rejected
	}
	if status := c.inspectNetwork(ctx, spec.Network); status != OK {
		return "", status
	}
	image, imageStatus := c.inspectImage(ctx, string(spec.Image))
	if imageStatus == http.StatusNotFound {
		return "", Rejected
	}
	if imageStatus != http.StatusOK || image != spec.Image {
		return "", Unknown
	}
	payload, err := json.Marshal(input)
	if err != nil || len(payload) > maxRequest {
		return "", Rejected
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodPost, "/v"+apiVersion+"/containers/create?"+(url.Values{"name": {spec.Name}}).Encode(), payload)
	if err != nil {
		return "", Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok {
		return "", Unknown
	}
	if resp.StatusCode != http.StatusCreated {
		return "", mutationFailure(resp.StatusCode)
	}
	var result struct {
		ID ContainerID `json:"Id"`
	}
	if !decodeJSON(body, &result) || !validID(string(result.ID)) {
		return "", Unknown
	}
	return result.ID, OK
}

// Connect mutates only the supplied full network and container IDs. It never
// searches by alias or name; the caller owns the authorization and receipts.
func (c *Client) Connect(ctx context.Context, network NetworkID, container ContainerID, alias string) Status {
	if !validID(string(network)) || !validID(string(container)) || !validName(alias) {
		return Rejected
	}
	if status := c.inspectNetwork(ctx, network); status != OK {
		return status
	}
	if status := c.InspectContainer(ctx, container); status != Running && status != NotRunning {
		return status
	}
	payload, _ := json.Marshal(struct {
		Container ContainerID    `json:"Container"`
		Endpoint  endpointConfig `json:"EndpointConfig"`
	}{container, endpointConfig{Aliases: []string{alias}}})
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodPost, "/v"+apiVersion+"/networks/"+string(network)+"/connect", payload)
	if err != nil {
		return Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok {
		return Unknown
	}
	if resp.StatusCode != http.StatusOK {
		return mutationFailure(resp.StatusCode)
	}
	if len(body) != 0 {
		return Unknown
	}
	return OK
}

// inspectNetwork fails closed if Engine name fallback resolves to another ID.
func (c *Client) inspectNetwork(ctx context.Context, network NetworkID) Status {
	if !validID(string(network)) {
		return Rejected
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/networks/"+string(network), nil)
	if err != nil {
		return Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok {
		return Unknown
	}
	if resp.StatusCode != http.StatusOK {
		return mutationFailure(resp.StatusCode)
	}
	var result struct {
		ID NetworkID `json:"Id"`
	}
	if !decodeJSON(body, &result) || result.ID != network {
		return Unknown
	}
	return OK
}

// InspectContainer verifies the returned ID matches the full requested ID and
// reports running only when the Engine supplies an explicit running state.
func (c *Client) InspectContainer(ctx context.Context, container ContainerID) Status {
	if !validID(string(container)) {
		return Rejected
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/"+string(container)+"/json", nil)
	if err != nil {
		return Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok {
		return Unknown
	}
	if resp.StatusCode != http.StatusOK {
		return mutationFailure(resp.StatusCode)
	}
	var result struct {
		ID    ContainerID `json:"Id"`
		State *struct {
			Running *bool `json:"Running"`
		} `json:"State"`
	}
	if !decodeJSON(body, &result) || result.ID != container || result.State == nil || result.State.Running == nil {
		return Unknown
	}
	if *result.State.Running {
		return Running
	}
	return NotRunning
}

// Start returns Running only after inspecting the same exact ID. A successful
// start followed by an unavailable or malformed inspection remains Unknown.
func (c *Client) Start(ctx context.Context, container ContainerID) Status {
	if !validID(string(container)) {
		return Rejected
	}
	if status := c.InspectContainer(ctx, container); status != Running && status != NotRunning {
		return status
	}
	startCtx, cancel := context.WithTimeout(ctx, requestBudget)
	resp, err := c.request(startCtx, http.MethodPost, "/v"+apiVersion+"/containers/"+string(container)+"/start", nil)
	if err != nil {
		cancel()
		return Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	cancel()
	if !ok {
		return Unknown
	}
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotModified {
		return mutationFailure(resp.StatusCode)
	}
	if len(body) != 0 {
		return Unknown
	}
	state := c.InspectContainer(ctx, container)
	if state == Running || state == NotRunning {
		return state
	}
	return Unknown
}
