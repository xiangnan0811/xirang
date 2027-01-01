package backupsource

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ExecutorType      = "composed"
	KindFiles         = "files"
	KindSQLite        = "sqlite"
	KindPostgres      = "postgres"
	InventoryPath     = ".xirang-sources.json"
	MaxInventoryBytes = 64 << 20
)

type Config struct {
	Version int      `json:"version"`
	Sources []Source `json:"sources"`
}

type Source struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Path         string   `json:"path,omitempty"`
	Output       string   `json:"output"`
	Database     string   `json:"database,omitempty"`
	Excludes     []string `json:"excludes,omitempty"`
	CredentialID uint     `json:"credential_id,omitempty"`
	NodeID       uint     `json:"node_id,omitempty"`
	PauseWriters bool     `json:"pause_writers,omitempty"`
	PauseTargets []string `json:"pause_targets,omitempty"`
}

// Inventory describes the authenticated contents of a composed recovery point.
type Inventory struct {
	Version int             `json:"version"`
	Sources []InventoryItem `json:"sources"`
}

type InventoryItem struct {
	ID             string         `json:"id"`
	Kind           string         `json:"kind"`
	Output         string         `json:"output"`
	CapturedAt     time.Time      `json:"captured_at"`
	Verified       bool           `json:"verified"`
	StartedAt      *time.Time     `json:"started_at,omitempty"`
	Fidelity       []FileMetadata `json:"fidelity,omitempty"`
	Generated      []string       `json:"generated,omitempty"`
	SealedConfigs  []string       `json:"sealed_configs,omitempty"`
	PGRoleEvidence string         `json:"pg_role_evidence,omitempty"`
}

// FileMetadata records the source attributes before staging changes ownership.
type FileMetadata struct {
	Path          string `json:"path"`
	Mode          uint32 `json:"mode"`
	UID           uint32 `json:"uid"`
	GID           uint32 `json:"gid"`
	MtimeNS       int64  `json:"mtime_ns"`
	HardlinkGroup string `json:"hardlink_group,omitempty"`
}

var sourceID = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
var pauseTarget = regexp.MustCompile(`^[0-9a-f]{64}$`)

var jsonFields = map[string]bool{"version": true, "sources": true, "id": true, "kind": true, "path": true, "output": true, "database": true, "excludes": true, "credential_id": true, "node_id": true, "pause_writers": true, "pause_targets": true}

// Decode rejects ambiguous JSON, including duplicate or unknown keys and nulls.
func Decode(raw string) (Config, error) {
	if !validUnicode(raw) {
		return Config{}, fmt.Errorf("invalid UTF-8 or Unicode escape")
	}
	check := json.NewDecoder(strings.NewReader(raw))
	var hasV2Fields bool
	if err := checkJSON(check, &hasV2Fields); err != nil {
		return Config{}, err
	}
	if _, err := check.Token(); err != io.EOF {
		return Config{}, fmt.Errorf("trailing JSON")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var c Config
	if err := decoder.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("invalid backup sources: %w", err)
	}
	if c.Version == 1 && hasV2Fields {
		return Config{}, fmt.Errorf("version 2 source fields require version 2")
	}
	return Normalize(c)
}

func validUnicode(raw string) bool {
	if !utf8.ValidString(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		i++
		if raw[i] != 'u' || i+4 >= len(raw) {
			continue
		}
		code, err := strconv.ParseUint(raw[i+1:i+5], 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code >= 0xd800 && code <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(raw[i+3:i+7], 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func checkJSON(dec *json.Decoder, hasV2Fields *bool) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if t == nil {
		return fmt.Errorf("null is not allowed")
	}
	d, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] || !jsonFields[name] {
				return fmt.Errorf("duplicate or invalid JSON field")
			}
			seen[name] = true
			if name == "node_id" || name == "pause_writers" || name == "pause_targets" {
				*hasV2Fields = true
			}
			if err := checkJSON(dec, hasV2Fields); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return fmt.Errorf("invalid object")
		}
	case '[':
		for dec.More() {
			if err := checkJSON(dec, hasV2Fields); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return fmt.Errorf("invalid array")
		}
	default:
		return fmt.Errorf("invalid JSON")
	}
	return nil
}

// Normalize validates source identities and unambiguous output mappings.
func Normalize(c Config) (Config, error) {
	if (c.Version != 1 && c.Version != 2) || len(c.Sources) == 0 || len(c.Sources) > 128 {
		return Config{}, fmt.Errorf("invalid backup sources version or count")
	}
	c.Sources = append([]Source(nil), c.Sources...)
	ids := map[string]bool{}
	for i := range c.Sources {
		s := &c.Sources[i]
		if (c.Version == 2) != (s.NodeID != 0) || s.PauseWriters && (c.Version != 2 || s.Kind != KindFiles) {
			return Config{}, fmt.Errorf("invalid source node or writer policy")
		}
		// Older configurations may request a pause without confirmed targets.
		// The executor must match the confirmed set before signaling a writer.
		if s.PauseTargets != nil {
			if !s.PauseWriters || len(s.PauseTargets) > 128 {
				return Config{}, fmt.Errorf("invalid pause target scope or count")
			}
			for _, target := range s.PauseTargets {
				if !pauseTarget.MatchString(target) {
					return Config{}, fmt.Errorf("invalid pause target")
				}
			}
			s.PauseTargets = slices.Clone(s.PauseTargets)
			slices.Sort(s.PauseTargets)
			for j := 1; j < len(s.PauseTargets); j++ {
				if s.PauseTargets[j] == s.PauseTargets[j-1] {
					return Config{}, fmt.Errorf("duplicate pause target")
				}
			}
		}
		if !sourceID.MatchString(s.ID) || ids[s.ID] {
			return Config{}, fmt.Errorf("invalid or duplicate source id")
		}
		ids[s.ID] = true
		if !safeRelative(s.Output) || s.Output == InventoryPath || strings.HasPrefix(s.Output, InventoryPath+"/") {
			return Config{}, fmt.Errorf("invalid source output")
		}
		switch s.Kind {
		case KindFiles, KindSQLite:
			if !safeAbsolute(s.Path) || (s.Kind == KindSQLite && s.Path == "/") || s.CredentialID != 0 || s.Database != "" {
				return Config{}, fmt.Errorf("invalid file source")
			}
			if s.Kind == KindSQLite && len(s.Excludes) != 0 {
				return Config{}, fmt.Errorf("sqlite excludes are not allowed")
			}
		case KindPostgres:
			if s.Path != "" || len(s.Excludes) != 0 || s.CredentialID == 0 || !safeDatabase(s.Database) {
				return Config{}, fmt.Errorf("invalid postgres source")
			}
		default:
			return Config{}, fmt.Errorf("unknown source kind")
		}
		if len(s.Excludes) > 256 {
			return Config{}, fmt.Errorf("too many excludes")
		}
		for _, e := range s.Excludes {
			if e == "" || len(e) > 4096 || !utf8.ValidString(e) || strings.ContainsAny(e, "\x00\r\n") {
				return Config{}, fmt.Errorf("invalid exclude")
			}
		}
		s.Excludes = append([]string(nil), s.Excludes...)
	}
	for i := range c.Sources {
		for j := range i {
			a, b := c.Sources[i], c.Sources[j]
			if overlaps(a.Output, b.Output) && !replacement(a, b) && !replacement(b, a) {
				return Config{}, fmt.Errorf("source outputs overlap")
			}
		}
	}
	return c, nil
}

func safeAbsolute(s string) bool {
	return utf8.ValidString(s) && strings.HasPrefix(s, "/") && path.Clean(s) == s && !strings.ContainsAny(s, "\x00\r\n")
}
func safeRelative(s string) bool {
	return utf8.ValidString(s) && s != "" && s != "." && !strings.HasPrefix(s, "/") && path.Clean(s) == s && s != ".." && !strings.HasPrefix(s, "../") && !strings.ContainsAny(s, "\\\x00\r\n")
}
func safeDatabase(s string) bool {
	return s != "" && len(s) <= 63 && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
func replacement(files, sqlite Source) bool {
	if files.NodeID != sqlite.NodeID || files.Kind != KindFiles || sqlite.Kind != KindSQLite || !strings.HasPrefix(sqlite.Path, strings.TrimSuffix(files.Path, "/")+"/") {
		return false
	}
	rel := strings.TrimPrefix(sqlite.Path, strings.TrimSuffix(files.Path, "/")+"/")
	return sqlite.Output == path.Join(files.Output, rel)
}

func Encode(c Config) (string, error) {
	n, err := Normalize(c)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(n)
	return string(b), err
}

// FileExcludes anchors SQLite live files and sidecars to the source root.
// Escaping rsync wildcards keeps user-chosen path bytes literal.
func FileExcludes(source Source, sources []Source) []string {
	if source.Kind != KindFiles {
		return append([]string(nil), source.Excludes...)
	}
	result := make([]string, 0, len(source.Excludes))
	for _, rule := range source.Excludes {
		if strings.HasPrefix(rule, "/") && source.Path != "/" {
			rule = "/" + escapeRsyncLiteral(path.Base(source.Path)) + rule
		}
		result = append(result, rule)
	}
	prefix := strings.TrimSuffix(source.Path, "/") + "/"
	for _, db := range sources {
		if db.NodeID != source.NodeID || db.Kind != KindSQLite || !strings.HasPrefix(db.Path, prefix) {
			continue
		}
		rel := strings.TrimPrefix(db.Path, prefix)
		if source.Path != "/" {
			rel = path.Base(source.Path) + "/" + rel
		}
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			result = append(result, "/"+escapeRsyncLiteral(rel+suffix))
		}
	}
	return result
}

func escapeRsyncLiteral(value string) string {
	var b bytes.Buffer
	for _, r := range value {
		switch r {
		case '*':
			b.WriteString("[*]")
		case '?':
			b.WriteString("[?]")
		case '[':
			b.WriteString("[[]")
		case '\\':
			b.WriteString(`[\\]`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
