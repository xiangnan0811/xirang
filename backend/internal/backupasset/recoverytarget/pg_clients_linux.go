package recoverytarget

import (
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

// Only use credentials from the authenticated project. Never substitute the
// capture account or the isolated instance's bootstrap administrator.
func (s *pgServer) addLogin(db, user, password string) error {
	if !pgName(db) || !pgName(user) || user == pgAdmin || strings.HasPrefix(user, "pg_") || password == "" || strings.ContainsAny(password, "\x00\r\n") {
		return errPG
	}
	if old, ok := s.logins[user]; ok && old != password {
		return errPG
	}
	s.logins[user] = password
	login := pgLogin{db, user}
	for _, v := range s.probes {
		if v == login {
			return nil
		}
	}
	s.probes = append(s.probes, login)
	return nil
}

func (p *preparedPGImport) bindClients(spec *recoverylaunch.ComposeSpec, selected map[string]map[string]bool) error {
	servers := make(map[string]*pgServer, len(p.servers))
	for _, s := range p.servers {
		servers[s.service.Name] = s
	}
	var clients []PGClient
	if p.split != nil && !p.remote {
		clients = p.split.Clients
	} else if len(spec.Services) != len(p.servers) {
		var err error
		clients, err = pgClients(spec, p.split != nil)
		if err != nil {
			return err
		}
	}
	for _, client := range clients {
		s := servers[client.Service]
		dbs := selected[client.Service]
		if s == nil || !dbs[client.Database] && !dbs[""] || s.addLogin(client.Database, client.User, client.Password) != nil {
			return errPG
		}
	}
	for _, s := range p.servers {
		dbs := selected[s.service.Name]
		if len(dbs) == 0 {
			return errPG
		}
		// A database-only project has no application to validate. Its own
		// account is never evidence for an application in a mixed project.
		if p.split == nil && len(spec.Services) == len(p.servers) {
			user, db := pgDefault(s.service)
			if !dbs[db] && !dbs[""] || s.addLogin(db, user, s.service.Environment["POSTGRES_PASSWORD"]) != nil {
				return errPG
			}
		}
		for db := range dbs {
			found := false
			for _, probe := range s.probes {
				if probe.database == db || db == "" {
					found = true
					break
				}
			}
			if !found {
				return errPG
			}
		}
	}
	return nil
}
