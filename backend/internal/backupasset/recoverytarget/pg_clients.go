package recoverytarget

import (
	"errors"
	"net/url"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

var errPG = errors.New("PostgreSQL import unavailable")

// CompileProjects already resolves project-local names and container aliases
// before the target sees the spec. A database name alone never identifies a
// remote service. Bind exactly the environment GeneratedCompose will emit.
func pgClient(env recoverylaunch.FixedEnvironment) (host, db, user, password string, err error) {
	invalid := func() (string, string, string, string, error) { return "", "", "", "", errPG }
	for key, value := range env {
		switch key {
		case "DATABASE_URL", "POSTGRES_URL", "DB_URL":
			if host != "" {
				return invalid()
			}
			u, e := url.Parse(value)
			if e != nil || u.User == nil || u.Fragment != "" || u.Hostname() == "" || u.Scheme != "postgres" && u.Scheme != "postgresql" || u.Port() != "" && u.Port() != "5432" {
				return invalid()
			}
			q, e := url.ParseQuery(u.RawQuery)
			if e != nil {
				return invalid()
			}
			for k, values := range q {
				if len(values) != 1 {
					return invalid()
				}
				switch k {
				case "sslmode":
					if values[0] != "disable" && values[0] != "prefer" {
						return invalid()
					}
				case "schema", "application_name", "connect_timeout":
				default:
					return invalid()
				}
			}
			host, db, user = u.Hostname(), strings.TrimPrefix(u.Path, "/"), u.User.Username()
			password, _ = u.User.Password()
		case "PGHOST", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPORT", "POSTGRES_HOST", "POSTGRES_DB", "POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_PORT", "DB_HOST", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_PORT", "DB_DATABASE", "DB_USERNAME":
		case "PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE", "PGOPTIONS", "PGPASSFILE", "PGSSLMODE", "DBHOST", "JDBC_URL", "SPRING_APPLICATION_JSON":
			return invalid()
		default:
			if strings.HasPrefix(key, "SPRING_DATASOURCE_") || strings.HasPrefix(key, "SPRING_R2DBC_") || strings.Contains(value, "jdbc:postgresql:") || strings.HasPrefix(value, "postgresql://") || strings.HasPrefix(value, "postgres://") {
				return invalid()
			}
		}
	}
	fields := [][5]string{{"PGHOST", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPORT"}, {"POSTGRES_HOST", "POSTGRES_DB", "POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_PORT"}, {"DB_HOST", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_PORT"}}
	if env["DB_DATABASE"] != "" || env["DB_USERNAME"] != "" {
		if env["DB_NAME"] != "" || env["DB_USER"] != "" {
			return invalid()
		}
		fields[2] = [5]string{"DB_HOST", "DB_DATABASE", "DB_USERNAME", "DB_PASSWORD", "DB_PORT"}
	}
	for _, keys := range fields {
		if env[keys[0]] == "" && env[keys[1]] == "" && env[keys[2]] == "" && env[keys[3]] == "" && env[keys[4]] == "" {
			continue
		}
		if host != "" || env[keys[0]] == "" || env[keys[4]] != "" && env[keys[4]] != "5432" {
			return invalid()
		}
		host, db, user, password = env[keys[0]], env[keys[1]], env[keys[2]], env[keys[3]]
	}
	return
}

// SplitPGClients projects only the database logins from the authenticated
// point. Do not serialize the rest of the application environment to Y.
func SplitPGClients(spec *recoverylaunch.ComposeSpec) ([]PGClient, error) {
	return pgClients(spec, true)
}

func pgClients(spec *recoverylaunch.ComposeSpec, split bool) ([]PGClient, error) {
	if spec == nil {
		return nil, errPG
	}
	hosts := make(map[string]bool)
	for _, svc := range spec.Services {
		if recoverylaunch.IsPostgres(svc.Image) {
			hosts[svc.Name] = false
		}
	}
	var result []PGClient
	for _, app := range spec.Services {
		if _, dbService := hosts[app.Name]; dbService {
			continue
		}
		host, db, user, pw, err := pgClient(app.Environment)
		if err != nil {
			return nil, err
		}
		// Dependency edges collapse multiple references. Every original
		// field must be covered by the split rewrite before any dispatch.
		if split && recoverylaunch.ValidateSplitPGReferences(app, hosts, host) != nil {
			return nil, errPG
		}
		for _, dep := range app.DependsOn {
			if _, ok := hosts[dep]; ok && dep != host {
				return nil, errPG
			}
		}
		if host == "" {
			if len(app.Mounts) > 0 && (app.Copy == nil || app.Copy.Archive == "" || !recoverylaunch.IndependentAuxiliary(app, app.Copy.Digest)) {
				return nil, errPG
			}
			continue
		}
		if _, ok := hosts[host]; !ok || !pgName(db) || !pgName(user) || pw == "" || strings.ContainsAny(pw, "\x00\r\n") {
			return nil, errPG
		}
		hosts[host] = true
		for _, old := range result {
			if old.Service == host && old.User == user && old.Password != pw {
				return nil, errPG
			}
		}
		result = append(result, PGClient{Service: host, Database: db, User: user, Password: pw})
	}
	if len(result) == 0 {
		return nil, errPG
	}
	for _, bound := range hosts {
		if !bound {
			return nil, errPG
		}
	}
	return result, nil
}
