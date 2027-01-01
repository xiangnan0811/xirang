// Package recoverytarget implements the on-demand, single-request Linux restore
// publication helper. It never interprets request paths as shell commands.
package recoverytarget

import (
	"bytes"
	"encoding/json"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"xirang/backend/internal/backupsource"
)

const (
	SchemaVersion = 1
	// MaxFrameBytes bounds the complete request, including the inventory.
	MaxFrameBytes           = 64 << 20
	workspaceMarkerMaxBytes = 2048
)

type Request struct {
	Version                       int                 `json:"schema_version"`
	Operation                     string              `json:"operation"`
	JobID                         string              `json:"job_id"`
	Root                          string              `json:"root"`
	Parent                        string              `json:"parent"`
	Name                          string              `json:"name"`
	DirectParent                  *Identity           `json:"direct_parent,omitempty"`
	WorkspaceMarker               []byte              `json:"workspace_marker,omitempty"`
	Expected                      *IdentitySet        `json:"expected,omitempty"`
	ExpectedWorkspaceMarkerSHA256 string              `json:"expected_workspace_marker_sha256,omitempty"`
	ExpectedPayloadIdentity       *Identity           `json:"expected_payload_identity,omitempty"`
	ExpectedPublishedIdentity     *Identity           `json:"expected_published_identity,omitempty"`
	Items                         []Item              `json:"items,omitempty"`
	Configs                       []ConfigPublication `json:"configs,omitempty"`
	Launch                        *LaunchCommand      `json:"launch,omitempty"`
	PGContainers                  []string            `json:"pg_containers,omitempty"`
}

// Item describes the complete payload inventory. Path "" is the payload
// itself; all other paths are relative to it and include directory entries.
// Size and SHA256 are used only for regular files; LinkTarget only for links.
type Item struct {
	Path            string                     `json:"path"`
	Type            string                     `json:"type"` // "directory", "regular", or "symlink"
	Size            uint64                     `json:"size,omitempty"`
	SHA256          string                     `json:"sha256,omitempty"`
	LinkTarget      string                     `json:"link_target,omitempty"`
	Mode            *uint32                    `json:"mode,omitempty"`
	UID             *uint32                    `json:"uid,omitempty"`
	GID             *uint32                    `json:"gid,omitempty"`
	MtimeNS         *int64                     `json:"mtime_ns,omitempty"`
	HardlinkGroup   string                     `json:"hardlink_group,omitempty"`
	Generated       bool                       `json:"generated,omitempty"`
	CreateDirectory bool                       `json:"create_directory,omitempty"`
	SealedConfig    *backupsource.SealedConfig `json:"-"`
}

// MarshalJSON keeps size present for an empty regular file and omits fields
// that do not apply to the selected type.
func (item Item) MarshalJSON() ([]byte, error) {
	type wireItem Item
	var size *uint64
	if item.Type == "regular" {
		size = &item.Size
	}
	return json.Marshal(struct {
		wireItem
		Size *uint64 `json:"size,omitempty"`
	}{wireItem(item), size})
}

type Identity struct {
	Device  uint64 `json:"device"`
	Inode   uint64 `json:"inode"`
	MountID uint64 `json:"mount_id"`
}

type IdentitySet struct {
	Root   Identity `json:"root"`
	Parent Identity `json:"parent"`
}

type Outcome string

const (
	Ready          Outcome = "ready"
	Conflict       Outcome = "conflict"
	Prepared       Outcome = "prepared"
	Published      Outcome = "published"
	SourceDrift    Outcome = "source_drift"
	Unavailable    Outcome = "unavailable"
	InvalidRequest Outcome = "invalid_request"
	Unknown        Outcome = "unknown"
)

// Response contains non-secret evidence, including project-relative bind
// sources. Contents, link targets and system errors are never returned.
type Response struct {
	Version           int           `json:"schema_version"`
	Outcome           Outcome       `json:"outcome"`
	Identity          *IdentitySet  `json:"identity,omitempty"`
	AvailableBytes    *uint64       `json:"available_bytes,omitempty"`
	PayloadIdentity   *Identity     `json:"payload_identity,omitempty"`
	PublishedIdentity *Identity     `json:"published_identity,omitempty"`
	ItemCount         uint64        `json:"item_count,omitempty"`
	LogicalBytes      uint64        `json:"logical_bytes,omitempty"`
	FidelityLimited   bool          `json:"fidelity_limited,omitempty"`
	Launch            *LaunchResult `json:"launch,omitempty"`
	PGNetwork         *PGNetwork    `json:"pg_network,omitempty"`
}

func response(outcome Outcome) Response { return Response{Version: SchemaVersion, Outcome: outcome} }

// Serve consumes exactly one bounded JSON value and returns exactly one JSON
// response. The writer's error is returned without disclosing input or errors.
func Serve(input io.Reader, output io.Writer) error {
	frame, err := io.ReadAll(io.LimitReader(input, MaxFrameBytes+1))
	result := response(InvalidRequest)
	if err == nil && len(frame) <= MaxFrameBytes {
		if req, ok := decodeRequest(frame); ok {
			result = Execute(req)
		}
	}
	return json.NewEncoder(output).Encode(result)
}

func decodeRequest(frame []byte) (Request, bool) {
	var req Request
	// Reject invalid UTF-8, duplicate object members, and case-folded field
	// names; encoding/json otherwise silently accepts those representations.
	if !utf8.Valid(frame) {
		return req, false
	}
	dec := json.NewDecoder(bytes.NewReader(frame))
	dec.UseNumber()
	if !scanValue(dec, 0) {
		return req, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return req, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(frame, &raw) != nil || !members(raw, []string{"schema_version", "operation", "job_id", "root", "parent", "name"}, []string{"direct_parent", "workspace_marker", "expected", "expected_workspace_marker_sha256", "expected_payload_identity", "expected_published_identity", "items", "launch", "configs", "pg_containers"}) {
		return req, false
	}
	strict := json.NewDecoder(bytes.NewReader(frame))
	strict.DisallowUnknownFields()
	if strict.Decode(&req) != nil || !validConfigsFrame(raw["configs"], req) {
		return req, false
	}
	if value, ok := raw["direct_parent"]; ok && !identityMembers(value) {
		return req, false
	}
	switch req.Operation {
	case "create_workspace":
		if len(raw) != 8 || !hasNonNull(raw, "direct_parent") || !hasNonNull(raw, "workspace_marker") {
			return req, false
		}
	case "inspect":
		if len(raw) != 6 && (len(raw) != 7 || req.DirectParent == nil) {
			return req, false
		}
	case "pg_network":
		if len(raw) != 6 && (len(raw) != 7 || !hasNonNull(raw, "pg_containers")) {
			return req, false
		}
	case "cleanup_workspace":
		if len(raw) < 8 || len(raw) > 9 || !hasNonNull(raw, "direct_parent") || !hasNonNull(raw, "expected_workspace_marker_sha256") {
			return req, false
		}
		if value, ok := raw["expected_payload_identity"]; ok && !identityMembers(value) {
			return req, false
		}
	case "prepare", "publish":
		if req.ExpectedPublishedIdentity != nil || req.Launch != nil {
			return req, false
		}
		if !hasNonNull(raw, "expected") || !hasNonNull(raw, "expected_workspace_marker_sha256") {
			return req, false
		}
		if req.Operation == "prepare" {
			if _, ok := raw["items"]; ok {
				return req, false
			}
		} else if !hasNonNull(raw, "expected_payload_identity") || !hasNonNull(raw, "items") {
			return req, false
		}
		var expected map[string]json.RawMessage
		if json.Unmarshal(raw["expected"], &expected) != nil || !members(expected, []string{"root", "parent"}, nil) {
			return req, false
		}
		for _, key := range []string{"root", "parent"} {
			if !identityMembers(expected[key]) {
				return req, false
			}
		}
		if value, ok := raw["expected_payload_identity"]; ok && !identityMembers(value) {
			return req, false
		}
		if req.Operation == "prepare" {
			break
		}
		if !validItemsFrame(raw["items"], req.Items) {
			return req, false
		}
	case "launch":
		if !launchFrame(raw, req) {
			return req, false
		}
	case "recheck":
		if !recheckFrame(raw, req) {
			return req, false
		}
	}
	return req, ValidateRequest(req)
}

func validItemsFrame(raw json.RawMessage, items []Item) bool {
	var fields []map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != len(items) {
		return false
	}
	for i, object := range fields {
		required := []string{"path", "type"}
		optional := []string{"mode", "uid", "gid", "mtime_ns", "generated"}
		switch items[i].Type {
		case "directory":
			optional = append(optional, "create_directory")
		case "regular":
			required = append(required, "size", "sha256")
			optional = append(optional, "hardlink_group")
		case "symlink":
			required = append(required, "link_target")
		default:
			return false
		}
		if !members(object, required, optional) {
			return false
		}
	}
	return true
}

func identityMembers(raw json.RawMessage) bool {
	var identity map[string]json.RawMessage
	return json.Unmarshal(raw, &identity) == nil && members(identity, []string{"device", "inode", "mount_id"}, nil)
}

func hasNonNull(raw map[string]json.RawMessage, key string) bool {
	v, ok := raw[key]
	return ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

func members(raw map[string]json.RawMessage, required, optional []string) bool {
	if raw == nil || len(raw) < len(required) || len(raw) > len(required)+len(optional) {
		return false
	}
	for _, key := range required {
		if !hasNonNull(raw, key) {
			return false
		}
	}
	for key := range raw {
		found := false
		for _, allowed := range required {
			found = found || key == allowed
		}
		for _, allowed := range optional {
			found = found || key == allowed
		}
		if !found || !hasNonNull(raw, key) {
			return false
		}
	}
	return true
}

func scanValue(dec *json.Decoder, depth int) bool {
	if depth > 256 {
		return false
	}
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return true
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return false
			}
			name, ok := key.(string)
			if !ok {
				return false
			}
			if _, exists := seen[name]; exists {
				return false
			}
			seen[name] = struct{}{}
			if !scanValue(dec, depth+1) {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim('}')
	case '[':
		for dec.More() {
			if !scanValue(dec, depth+1) {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim(']')
	default:
		return false
	}
}

// ValidateRequest checks typed protocol values without accessing the filesystem.
// A transport must also enforce MaxFrameBytes on the serialized request.
func ValidateRequest(req Request) bool {
	if req.Version != SchemaVersion || !lowerHex(req.JobID, 32) || !validRoot(req.Root) || !validRelative(req.Parent, true) || !validLeaf(req.Name) {
		return false
	}
	if req.DirectParent != nil && (req.Parent != "" || req.DirectParent.Inode == 0 || req.DirectParent.MountID == 0) {
		return false
	}
	if !validConfigs(req) || req.Operation != "create_workspace" && req.WorkspaceMarker != nil || req.Operation != "pg_network" && req.PGContainers != nil {
		return false
	}
	destination := req.Name
	if req.Parent != "" {
		destination = req.Parent + "/" + req.Name
	}
	source := workspaceDirectory(req) + "/" + req.JobID + "/payload"
	if destination == source || strings.HasPrefix(destination, source+"/") {
		return false
	}
	if req.DirectParent != nil && (containsGuidedWorkspace(req.Root) || containsGuidedWorkspace(destination)) {
		return false
	}
	switch req.Operation {
	case "create_workspace":
		return req.DirectParent != nil && len(req.WorkspaceMarker) > 0 && len(req.WorkspaceMarker) <= workspaceMarkerMaxBytes &&
			req.Expected == nil && req.Items == nil && req.ExpectedWorkspaceMarkerSHA256 == "" && req.ExpectedPayloadIdentity == nil && req.ExpectedPublishedIdentity == nil && req.Launch == nil
	case "inspect":
		return req.Expected == nil && req.Items == nil && req.ExpectedWorkspaceMarkerSHA256 == "" && req.ExpectedPayloadIdentity == nil && req.ExpectedPublishedIdentity == nil && req.Launch == nil
	case "pg_network":
		if req.DirectParent != nil || req.Configs != nil || req.Expected != nil || req.Items != nil || req.ExpectedWorkspaceMarkerSHA256 != "" || req.ExpectedPayloadIdentity != nil || req.ExpectedPublishedIdentity != nil || req.Launch != nil || len(req.PGContainers) > 128 {
			return false
		}
		seen := make(map[string]struct{}, len(req.PGContainers))
		for _, id := range req.PGContainers {
			if !lowerHex(id, 64) {
				return false
			}
			if _, exists := seen[id]; exists {
				return false
			}
			seen[id] = struct{}{}
		}
		return true
	case "cleanup_workspace":
		return req.DirectParent != nil && req.Configs == nil && req.Expected == nil && req.Items == nil &&
			req.ExpectedPublishedIdentity == nil && req.Launch == nil && lowerHex(req.ExpectedWorkspaceMarkerSHA256, 64) &&
			(req.ExpectedPayloadIdentity == nil || req.ExpectedPayloadIdentity.Inode != 0 && req.ExpectedPayloadIdentity.MountID != 0)
	case "prepare", "publish":
		if req.ExpectedPublishedIdentity != nil || req.Launch != nil {
			return false
		}
		if req.Expected == nil || req.Expected.Root.Inode == 0 || req.Expected.Root.MountID == 0 || req.Expected.Parent.Inode == 0 || req.Expected.Parent.MountID == 0 || !lowerHex(req.ExpectedWorkspaceMarkerSHA256, 64) {
			return false
		}
		if req.ExpectedPayloadIdentity != nil && (req.ExpectedPayloadIdentity.Inode == 0 || req.ExpectedPayloadIdentity.MountID == 0) {
			return false
		}
		if req.Operation == "prepare" {
			return req.Items == nil
		}
		return req.ExpectedPayloadIdentity != nil && len(req.Items) != 0 && validItems(req.Items)
	case "recheck":
		return req.Expected != nil && req.Expected.Root.Inode != 0 && req.Expected.Root.MountID != 0 &&
			req.Expected.Parent.Inode != 0 && req.Expected.Parent.MountID != 0 &&
			req.ExpectedPublishedIdentity != nil && req.ExpectedPublishedIdentity.Inode != 0 && req.ExpectedPublishedIdentity.MountID != 0 &&
			req.ExpectedPayloadIdentity == nil && req.ExpectedWorkspaceMarkerSHA256 == "" && req.Items == nil &&
			req.Launch != nil && req.Launch.Action == "recheck" && validLaunchCommand(req.Launch)
	case "launch":
		return req.Expected != nil && req.Expected.Root.Inode != 0 && req.Expected.Root.MountID != 0 &&
			req.Expected.Parent.Inode != 0 && req.Expected.Parent.MountID != 0 &&
			req.ExpectedPublishedIdentity != nil && req.ExpectedPublishedIdentity.Inode != 0 && req.ExpectedPublishedIdentity.MountID != 0 &&
			req.ExpectedPayloadIdentity == nil && req.ExpectedWorkspaceMarkerSHA256 == "" &&
			len(req.Items) > 0 && len(req.Items) <= 100001 && validItems(req.Items) && validLaunchCommand(req.Launch)
	default:
		return false
	}
}

func workspaceDirectory(req Request) string {
	if req.DirectParent != nil {
		return ".xirang-guided-jobs"
	}
	return "jobs"
}

func containsGuidedWorkspace(value string) bool {
	for _, component := range strings.Split(value, "/") {
		if component == ".xirang-guided-jobs" {
			return true
		}
	}
	return false
}

func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validText(s string) bool {
	return len(s) <= 4096 && utf8.ValidString(s) && !strings.ContainsRune(s, '\x00')
}
func validRoot(s string) bool {
	return validText(s) && s != "/" && strings.HasPrefix(s, "/") && path.Clean(s) == s
}
func validLeaf(s string) bool {
	return s != "" && len(s) <= 255 && s != "." && s != ".." && validText(s) && !strings.Contains(s, "/")
}
func validRelative(s string, empty bool) bool {
	if s == "" {
		return empty
	}
	if !validText(s) || strings.HasPrefix(s, "/") || path.Clean(s) != s {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if !validLeaf(part) {
			return false
		}
	}
	return true
}

func validItems(items []Item) bool {
	entries := make(map[string]Item, len(items))
	for _, item := range items {
		if item.CreateDirectory && (item.Type != "directory" || item.Path == "" || item.Generated || item.Mode == nil || item.UID == nil || item.GID == nil || item.MtimeNS == nil) {
			return false
		}
		if !validRelative(item.Path, true) {
			return false
		}
		if _, exists := entries[item.Path]; exists {
			return false
		}
		switch item.Type {
		case "directory":
			if item.Size != 0 || item.SHA256 != "" || item.LinkTarget != "" {
				return false
			}
		case "regular":
			if !lowerHex(item.SHA256, 64) || item.LinkTarget != "" {
				return false
			}
		case "symlink":
			if item.Path == "" || item.Size != 0 || item.SHA256 != "" || !validText(item.LinkTarget) || item.LinkTarget == "" || strings.HasPrefix(item.LinkTarget, "/") {
				return false
			}
		default:
			return false
		}
		entries[item.Path] = item
	}
	root, ok := entries[""]
	if !ok || root.Type != "directory" {
		return false
	}
	for p, item := range entries {
		if p == "" {
			continue
		}
		parent := path.Dir(p)
		if parent == "." {
			parent = ""
		}
		if e, ok := entries[parent]; !ok || e.Type != "directory" || e.CreateDirectory && !item.CreateDirectory {
			return false
		}
		if item.Type == "symlink" && !safeLink(p, item.LinkTarget, entries) {
			return false
		}
	}
	return ValidFidelity(items)
}

// Resolve link expansions as well as literal dot segments. Merely cleaning
// each target lexically is insufficient when another in-tree link occurs before
// a ".." component. Dangling in-tree links remain valid.
func safeLink(linkPath, target string, entries map[string]Item) bool {
	lexical := path.Clean(path.Join(path.Dir(linkPath), target))
	if lexical == ".." || strings.HasPrefix(lexical, "../") {
		return false
	}
	var stack []string
	if dir := path.Dir(linkPath); dir != "." {
		stack = strings.Split(dir, "/")
	}
	parts := strings.Split(target, "/")
	expansions := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(stack) == 0 {
				return false
			}
			stack = stack[:len(stack)-1]
		default:
			if !validLeaf(part) {
				return false
			}
			stack = append(stack, part)
			if entry, ok := entries[strings.Join(stack, "/")]; ok && entry.Type == "symlink" {
				expansions++
				// Linux returns ELOOP after 40 expansions; no later path
				// component can escape, and contained cycles are valid.
				if expansions > 40 {
					return true
				}
				stack = stack[:len(stack)-1]
				parts = append(strings.Split(entry.LinkTarget, "/"), parts...)
			}
		}
	}
	return true
}
