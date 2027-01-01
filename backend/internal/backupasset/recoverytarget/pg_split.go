package recoverytarget

import (
	"encoding/json"
	"regexp"
	"strings"
)

// PGNetwork is private helper evidence, never an address or network supplied
// by the HTTP caller. Membership is read independently at both Docker engines.
type PGNetwork struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Cluster  string `json:"cluster"`
	Node     string `json:"node"`
	Peer     string `json:"peer"`
	Engine   string `json:"engine"`
	Platform string `json:"platform"`
	Digest   string `json:"digest"`
}

type PGSplit struct {
	Application           PGNetwork  `json:"application"`
	Database              PGNetwork  `json:"database"`
	Identities            []string   `json:"identities,omitempty"`
	Clients               []PGClient `json:"clients,omitempty"`
	ApplicationContainers []string   `json:"application_containers,omitempty"`
}

// PGClient is transported only over the authenticated private helper stream
// to initialize the selected database logins. It is never receipt metadata.
type PGClient struct {
	Service  string `json:"service"`
	Database string `json:"database"`
	User     string `json:"user"`
	Password string `json:"password"`
}

// Private helper JSON still carries the credential. Formatting a containing
// error or diagnostic must not render any part of that credential.
func (PGClient) String() string     { return "[private PostgreSQL client]" }
func (c PGClient) GoString() string { return c.String() }

var swarmPGID = regexp.MustCompile(`^[0-9a-z]{25}$`)
var swarmPGName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func (n PGNetwork) valid() bool {
	return strings.HasPrefix(n.Platform, "linux/") && len(n.Platform) > 6 && swarmPGID.MatchString(n.ID) && swarmPGName.MatchString(n.Name) && swarmPGID.MatchString(n.Cluster) && swarmPGID.MatchString(n.Node) && swarmPGID.MatchString(n.Peer) && n.Node != n.Peer && lowerHex(n.Engine, 64) && lowerHex(n.Digest, 64)
}

func MatchPGNetworks(x, y PGNetwork) bool {
	return x.valid() && y.valid() && x.ID == y.ID && x.Name == y.Name && x.Cluster == y.Cluster && x.Node == y.Peer && x.Peer == y.Node && x.Engine != y.Engine && x.Digest == y.Digest
}

func validPGSplit(c *LaunchCommand) bool {
	if c == nil || c.PGSplit == nil {
		return false
	}
	split := c.PGSplit
	if !MatchPGNetworks(split.Application, split.Database) {
		return false
	}
	if ids := split.ApplicationContainers; ids != nil {
		if c.Action != "pg_verify" || len(ids) == 0 || len(ids) > 128 {
			return false
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if !lowerHex(id, 64) || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	if c.Action == "describe" {
		return split.Clients == nil && split.Identities == nil && c.PGContainers == nil
	}
	if !validPGImports(c.PGImports) {
		return false
	}
	for _, cmd := range c.PGImports {
		if cmd.Scope != "database" || len(cmd.RoleEvidence) == 0 {
			return false
		}
	}
	switch c.Action {
	case "pg_import":
		if len(split.Clients) == 0 || split.Identities != nil || c.PGContainers != nil || ValidateSplitPGImports(c.DatabaseServices, split.Clients, c.PGImports) != nil {
			return false
		}
		for _, client := range split.Clients {
			if !swarmPGName.MatchString(client.Service) || !pgName(client.Database) || !pgName(client.User) || client.Password == "" || strings.ContainsAny(client.Password, "\x00\r\n") {
				return false
			}
		}
	case "pg_verify", "compose_up":
		if split.Clients != nil || len(split.Identities) != len(c.PGImports) || len(c.PGContainers) != len(c.PGImports) {
			return false
		}
		for i, id := range split.Identities {
			if !lowerHex(id, 64) || !lowerHex(c.PGContainers[i], 64) {
				return false
			}
		}
	default:
		return false
	}
	return true
}

func validPGSplitFrame(raw json.RawMessage, c *LaunchCommand) bool {
	if !validPGSplit(c) {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	required := []string{"application", "database"}
	if c.PGSplit.Clients != nil {
		required = append(required, "clients")
	}
	if c.PGSplit.Identities != nil {
		required = append(required, "identities")
	}
	if c.PGSplit.ApplicationContainers != nil {
		required = append(required, "application_containers")
	}
	if !members(obj, required, nil) {
		return false
	}
	for _, side := range []string{"application", "database"} {
		var n map[string]json.RawMessage
		if json.Unmarshal(obj[side], &n) != nil || !members(n, []string{"id", "name", "cluster", "node", "peer", "engine", "platform", "digest"}, nil) {
			return false
		}
	}
	if c.PGSplit.Clients != nil {
		var clients []map[string]json.RawMessage
		if json.Unmarshal(obj["clients"], &clients) != nil || len(clients) != len(c.PGSplit.Clients) {
			return false
		}
		for _, v := range clients {
			if !members(v, []string{"service", "database", "user", "password"}, nil) {
				return false
			}
		}
	}
	return true
}
