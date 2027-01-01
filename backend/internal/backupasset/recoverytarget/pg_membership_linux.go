package recoverytarget

import (
	"context"
	"slices"
	"strings"
)

type pgParents map[string][]string

func (parents pgParents) ancestors(user string) map[string]bool {
	seen := map[string]bool{user: true}
	queue := []string{user}
	for len(queue) > 0 {
		child := queue[0]
		queue = queue[1:]
		for _, parent := range parents[child] {
			if !seen[parent] {
				seen[parent] = true
				queue = append(queue, parent)
			}
		}
	}
	return seen
}

// Memberships are cluster-wide. Take only paths from a selected application's
// login to principals with dependencies in its own database. Combining dumps
// must not give another login new rights on a shared principal.
func (p *preparedPGImport) planMemberships() error {
	for _, s := range p.servers {
		merged := pgParents{}
		seen := map[pgMembership]bool{}
		sources := map[*pgArchive]pgParents{}
		for _, a := range p.archives {
			if a.server != s || a.roles == nil {
				continue
			}
			parents := pgParents{}
			sources[a] = parents
			for _, e := range a.roles.Edges {
				parents[e[1]] = append(parents[e[1]], e[0])
			}
			for _, login := range s.probes {
				if login.database != a.database {
					continue
				}
				if !slices.Contains(a.roles.Logins, login.user) {
					return errPGMembership
				}
				reachable := parents.ancestors(login.user)
				if !slices.ContainsFunc(a.roles.Roots, func(name string) bool { return reachable[name] }) {
					return errPGMembership
				}
				for _, edge := range a.roles.Edges {
					g := pgMembership{edge[0], edge[1]}
					if seen[g] || !reachable[g.Member] {
						continue
					}
					seen[g] = true
					merged[g.Member] = append(merged[g.Member], g.Parent)
					a.grants = append(a.grants, g)
				}
			}
		}
		if len(merged) == 0 {
			continue
		}
		for _, a := range p.archives {
			if a.server != s {
				continue
			}
			if a.roles == nil {
				return errPGMembership
			}
			for user := range s.logins {
				before, after := sources[a].ancestors(user), merged.ancestors(user)
				for _, root := range a.roles.Roots {
					if after[root] && !before[root] {
						return errPGMembership
					}
				}
			}
		}
	}
	return nil
}

func (a *pgArchive) restoreMemberships(ctx context.Context) error {
	if len(a.grants) == 0 {
		return nil
	}
	var sql strings.Builder
	for _, g := range a.grants {
		grant := "GRANT " + pgIdent(g.Parent) + " TO " + pgIdent(g.Member)
		// Do not copy ADMIN OPTION or grant SET ROLE where inheritance can be
		// controlled separately. Prior releases coupled SET and inheritance.
		sql.WriteString("SELECT " + pgLiteral(grant) + " || CASE WHEN current_setting('server_version_num')::int >= 160000 THEN ' WITH INHERIT TRUE, SET FALSE' ELSE '' END \\gexec\n")
	}
	return a.server.sql(ctx, strings.NewReader(sql.String()))
}

// Do not modify user data to probe privileges. Empty databases are valid;
// on populated schemas require real data access, not just a valid password.
const pgCheckAccess = `SELECT 1 WHERE COALESCE((SELECT bool_or(
 pg_catalog.has_schema_privilege(n.oid,'USAGE') AND
 pg_catalog.has_any_column_privilege(c.oid,'SELECT,INSERT,UPDATE'))
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind IN ('r','p') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'),true)`
