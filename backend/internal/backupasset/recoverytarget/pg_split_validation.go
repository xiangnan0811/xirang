package recoverytarget

import (
	"encoding/json"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

// ValidateSplitPGImports binds every client to its selected archive and
// original Compose service before either helper receives a publication.
func ValidateSplitPGImports(services []recoverylaunch.SplitDatabaseService, clients []PGClient, imports []PGImportCommand) error {
	if !recoverylaunch.ValidSplitDatabases(services) || len(clients) == 0 || !validPGImports(imports) {
		return errPG
	}
	type source struct{ project, service string }
	type selected struct{ service, db string }
	type login struct{ service, user string }
	bySource := map[source]string{}
	for _, s := range services {
		bySource[source{s.ProjectDir, s.SourceName}] = s.Name
	}
	roles := map[selected]*pgDependencies{}
	for _, c := range imports {
		service := bySource[source{c.ProjectPath, c.Service}]
		if service == "" || c.Scope != "database" {
			return errPG
		}
		d, err := splitRoles(c)
		if err != nil {
			return err
		}
		key := selected{service, d.Database}
		if roles[key] != nil {
			return errPG
		}
		roles[key] = d
	}
	used := map[selected]bool{}
	passwords := map[login]string{}
	bound := map[string]bool{}
	for _, client := range clients {
		key := selected{client.Service, client.Database}
		d := roles[key]
		if d == nil || !slices.Contains(d.Logins, client.User) || client.Password == "" || strings.ContainsAny(client.Password, "\x00\r\n") {
			return errPGMembership
		}
		user := login{client.Service, client.User}
		if old := passwords[user]; old != "" && old != client.Password {
			return errPGMembership
		}
		passwords[user] = client.Password
		used[key] = true
		bound[client.Service] = true
	}
	if len(used) != len(roles) || len(bound) != len(services) {
		return errPGMembership
	}
	return nil
}

func splitRoles(c PGImportCommand) (*pgDependencies, error) {
	var scope struct {
		Database string `json:"database"`
	}
	if json.Unmarshal(c.RoleEvidence, &scope) != nil || !pgName(scope.Database) || scope.Database == "template0" || scope.Database == "template1" || c.Database != "" && scope.Database != c.Database {
		return nil, errPG
	}
	return decodePGDependencies(c.RoleEvidence, scope.Database)
}
