package recoverytarget

import (
	"bytes"
	"context"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

func pgIdent(v string) string { return `"` + strings.ReplaceAll(v, `"`, `""`) + `"` }
func pgLiteral(v string) string {
	return `E'` + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(v) + `'`
}

var (
	pgOwner       = regexp.MustCompile(`^ALTER .+ OWNER TO ("(?:[^"]|"")*"|[a-z_][a-z0-9_$]*);$`)
	pgGrantee     = regexp.MustCompile(`^(?:ALTER DEFAULT PRIVILEGES .+ )?(?:GRANT|REVOKE) .+ (?:TO|FROM) ("(?:[^"]|"")*"|[a-z_][a-z0-9_$]*)(?: WITH GRANT OPTION)?;$`)
	pgDefaultRole = regexp.MustCompile(`^ALTER DEFAULT PRIVILEGES FOR (?:USER|ROLE) ("(?:[^"]|"")*"|[a-z_][a-z0-9_$]*) `)
	pgTemp        = regexp.MustCompile(`^/tmp/xirang-[a-zA-Z0-9]+$`)
)

// Discover object owners and ACL principals from the schema emitted by the
// native client. Never run these lines as commands. pg_restore itself remains
// authoritative and stops on any missing owner, extension or failed grant.
func pgRoles(schema []byte) ([]string, error) {
	roles := map[string]bool{}
	for line := range bytes.Lines(schema) {
		line = bytes.TrimSpace(line)
		for _, pattern := range []*regexp.Regexp{pgOwner, pgGrantee, pgDefaultRole} {
			m := pattern.FindSubmatch(line)
			if m == nil {
				continue
			}
			name := string(m[1])
			if name[0] == '"' {
				name = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
			}
			if !pgName(name) || name == pgAdmin {
				return nil, errPG
			}
			if !strings.HasPrefix(name, "pg_") {
				roles[name] = true
			}
		}
	}
	names := make([]string, 0, len(roles))
	for name := range roles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

type pgOutput struct {
	bytes.Buffer
	limit int
}

func (w *pgOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.Len() {
		return 0, errPG
	}
	return w.Buffer.Write(p)
}

func (s *pgServer) sql(ctx context.Context, r io.Reader) error {
	return s.exec(ctx, []string{"psql", "-X", "-w", "-q", "-v", "ON_ERROR_STOP=1", "-U", pgAdmin, "-d", "postgres", "-f", "-"}, nil, r, io.Discard)
}

func (s *pgServer) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		// initdb's temporary postmaster only listens on the Unix socket.
		if s.exec(ctx, []string{"pg_isready", "-h", "127.0.0.1", "-U", pgAdmin, "-d", "postgres", "-t", "2"}, nil, nil, io.Discard) == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errPG
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (a *pgArchive) restore(ctx context.Context) (result error) {
	if !a.stable() {
		return errPG
	}
	s := a.server
	input := io.NewSectionReader(a.file, 0, a.stat.Size)
	if a.database == "" {
		return s.sql(ctx, input)
	}
	// A native custom dump needs two passes. Keep the temporary file private
	// inside this new container, never in the published project or a bind mount.
	tmp := &pgOutput{limit: 128}
	if s.exec(ctx, []string{"mktemp", "/tmp/xirang-XXXXXXXXXX"}, nil, nil, tmp) != nil {
		return errPG
	}
	file := strings.TrimSpace(tmp.String())
	if !pgTemp.MatchString(file) {
		return errPG
	}
	defer func() {
		if s.exec(ctx, []string{"rm", "-f", file}, nil, nil, io.Discard) != nil {
			result = errPG
		}
	}()
	if s.exec(ctx, []string{"dd", "of=" + file, "bs=65536"}, nil, input, io.Discard) != nil || !a.stable() {
		return errPG
	}
	schema := &pgOutput{limit: 32 << 20}
	preview := []string{"pg_restore", "--schema-only", "--create", "--no-tablespaces", "--file=-"}
	if a.database == "postgres" {
		preview = append(preview, "--clean")
	}
	if s.exec(ctx, append(preview, file), nil, nil, schema) != nil {
		return errPG
	}
	if a.database == "postgres" && (a.roles == nil || !validPGDefaultDDL(schema.Bytes())) {
		return errPG
	}
	roles, err := pgRoles(schema.Bytes())
	if err != nil {
		return err
	}
	if a.roles != nil {
		roles = append(roles, a.roles.Roots...)
		for _, grant := range a.grants {
			roles = append(roles, grant.Parent, grant.Member)
		}
		sort.Strings(roles)
		roles = slices.Compact(roles)
	}
	var create strings.Builder
	for _, name := range roles {
		// A role can own objects in several selected databases. Only objects in
		// this freshly created cluster can satisfy a prior existence check.
		create.WriteString("SELECT " + pgLiteral("CREATE ROLE "+pgIdent(name)+" NOLOGIN") + " WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname=" + pgLiteral(name) + ") \\gexec\n")
	}
	if create.Len() > 0 && s.sql(ctx, strings.NewReader(create.String())) != nil {
		return errPG
	}
	args := []string{"pg_restore", "--exit-on-error", "--no-password", "--no-tablespaces", "--username=" + pgAdmin, "--create"}
	if a.database == "postgres" {
		// This is the pristine default database of our new volume. Recreate
		// it from template1 so pg_restore also applies the database TOC.
		args = append(args, "--clean", "--dbname=template1")
	} else {
		args = append(args, "--dbname=postgres")
	}
	if err := s.exec(ctx, append(args, file), nil, nil, io.Discard); err != nil {
		return err
	}
	if err := a.restoreMemberships(ctx); err != nil {
		return err
	}
	return a.checkProperties(ctx)
}

func validPGDefaultDDL(schema []byte) bool {
	var dropped, created, owned bool
	for raw := range bytes.Lines(schema) {
		line := string(bytes.TrimSpace(raw))
		switch {
		case strings.HasPrefix(line, "DROP DATABASE "):
			if dropped || line != `DROP DATABASE "postgres";` && line != "DROP DATABASE postgres;" {
				return false
			}
			dropped = true
		case strings.HasPrefix(line, "CREATE DATABASE "):
			if !dropped || created || !strings.HasPrefix(line, `CREATE DATABASE "postgres" WITH `) && !strings.HasPrefix(line, "CREATE DATABASE postgres WITH ") {
				return false
			}
			created = true
		case strings.HasPrefix(line, "ALTER DATABASE ") && strings.Contains(line, " OWNER TO "):
			if !created || owned || !strings.HasPrefix(line, `ALTER DATABASE "postgres" OWNER TO `) && !strings.HasPrefix(line, "ALTER DATABASE postgres OWNER TO ") {
				return false
			}
			owned = true
		case strings.HasPrefix(line, `\connect `):
			return owned && (line == `\connect postgres` || line == `\connect "postgres"`)
		}
	}
	return false
}

func (a *pgArchive) checkProperties(ctx context.Context) error {
	if a.database != "postgres" {
		return nil
	}
	out := &pgOutput{limit: 65}
	if a.roles == nil || a.server.exec(ctx, []string{"psql", "-X", "-w", "-At", "-U", pgAdmin, "-d", "template1", "-v", "ON_ERROR_STOP=1", "-c", "SELECT " + recoverylaunch.PGDatabaseProperties}, nil, nil, out) != nil || out.String() != a.roles.Properties+"\n" {
		return errPG
	}
	return nil
}

func (s *pgServer) enableLogins(ctx context.Context) error {
	var sql strings.Builder
	sql.WriteString("SET log_statement='none'; SET log_min_error_statement='panic'; SET password_encryption='scram-sha-256';\n")
	for user, pw := range s.logins {
		sql.WriteString("ALTER ROLE " + pgIdent(user) + " LOGIN PASSWORD " + pgLiteral(pw) + ";\n")
	}
	sql.WriteString("ALTER ROLE " + pgAdmin + " PASSWORD NULL;\n")
	return s.sql(ctx, strings.NewReader(sql.String()))
}

func (s *pgServer) checkLogins(ctx context.Context) error {
	for _, login := range s.probes {
		out := &pgOutput{limit: 16}
		env := []string{"PGUSER=" + login.user, "PGDATABASE=" + login.database, "PGPASSWORD=" + s.logins[login.user], "PGCONNECT_TIMEOUT=5"}
		if s.exec(ctx, []string{"psql", "-X", "-w", "-A", "-t", "-h", "127.0.0.1", "-v", "ON_ERROR_STOP=1", "-c", pgCheckAccess}, env, nil, out) != nil || out.String() != "1\n" {
			return errPG
		}
	}
	return nil
}
