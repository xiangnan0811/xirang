package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
)

// Only query users of the selected mount and the container's own networks.
// Failure to prove exclusivity removes the option to pause, not file backup.
const composePauseInspection = `
def exclusive_mounts(cid,mounts):
 try:
  writable=[m for m in mounts if m.get('RW') is True]
  if not writable or len(writable)>256:return False
  for m in writable:
   if m['Type']=='bind':
    source=m['Source']
    if not os.path.isabs(source) or os.path.realpath(source)!=source:return False
   elif m['Type']=='volume':source=m['Name']
   else:return False
   if not source or docker('ps','-aq','--no-trunc','--filter','volume='+source).splitlines()!=[cid]:return False
  return True
 except (KeyError,ValueError,OSError,subprocess.CalledProcessError):return False

def isolated_networks(networks,project,ids,cid):
 if networks and set(networks)=={'none'}:return True
 if not networks or len(networks)!=1:return False
 try:
  endpoint=networks[project+'_default']
  net=json.loads(docker('network','inspect',endpoint['NetworkID']))[0]
  return net['Id']==endpoint['NetworkID'] and net['Name']==project+'_default' and net['Labels'][label('project')]==project and net['Labels'][label('network')]=='default' and cid in net['Containers'] and set(net['Containers']).issubset(ids)
 except (KeyError,ValueError,IndexError,TypeError,OSError,subprocess.CalledProcessError):return False
`

func managedDependencies(services map[string]json.RawMessage) map[string]bool {
	dependencies := map[string]bool{}
	for _, raw := range services {
		var s struct {
			DependsOn []string `json:"depends_on"`
		}
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		for _, dep := range s.DependsOn {
			dependencies[dep] = true
		}
	}
	return dependencies
}

// A candidate is an identity the operator may review. Discovery alone never
// supplies a container to the pause supervisor.
type ComposePauseCandidate struct {
	Service string `json:"service"`
	Token   string `json:"token"`
}

// SelectPauseTargets binds the entire selection, or none of it. Rebuilding a
// container invalidates its approval even if the service name is unchanged.
func (app *ComposeDiscovery) SelectPauseTargets(tokens []string) bool {
	if app == nil {
		return false
	}
	app.WriterIDs = nil
	if !app.Ready || len(tokens) == 0 || len(tokens) > len(app.PauseCandidates) {
		return false
	}
	ids := make([]string, 0, len(tokens))
	seen := make(map[string]bool, len(tokens))
	for _, token := range tokens {
		id := app.pauseIDs[token]
		if !composeFullID.MatchString(id) || seen[id] {
			return false
		}
		ids = append(ids, id)
		seen[id] = true
	}
	slices.Sort(ids)
	app.WriterIDs = ids
	return true
}

func (app *ComposeDiscovery) offerPauseTargets(nodeID uint, root string, spec *recoverylaunch.ComposeSpec) {
	if !app.Ready || nodeID == 0 {
		return
	}
	dependencies := map[string]bool{}
	for _, service := range spec.Services {
		for _, dep := range service.DependsOn {
			dependencies[dep] = true
		}
	}
	for _, s := range spec.Services {
		if len(s.Name) > 255 || s.Name != s.SourceName || dependencies[s.Name] || excludedPauseRole(s) || len(s.Mounts) == 0 {
			continue
		}
		project := app.projects[s.ProjectDir]
		c := project.Containers[s.SourceName]
		image := project.Images[s.Image]
		if !c.Running || !c.Exclusive || project.Project == "" || !composeFullID.MatchString(c.ID) || app.serviceIDs[s.Name] != c.ID || !strings.HasPrefix(image.ID, "sha256:") || !composeFullID.MatchString(image.ID[7:]) {
			continue
		}
		writable := false
		for _, m := range s.Mounts {
			if !m.ReadOnly && c.Writable[m.Target] {
				writable = true
			}
		}
		if !writable {
			continue
		}
		// No environment values or config contents go into the public identifier.
		proof, err := json.Marshal([]any{"compose-pause-v1", nodeID, root, s.ProjectDir, project.Project, s.Name, s.SourceName, c.ID, image.ID, s.Mounts})
		if err != nil {
			continue
		}
		digest := sha256.Sum256(proof)
		token := hex.EncodeToString(digest[:])
		if app.pauseIDs == nil {
			app.pauseIDs = map[string]string{}
		}
		app.pauseIDs[token] = c.ID
		app.PauseCandidates = append(app.PauseCandidates, ComposePauseCandidate{Service: s.Name, Token: token})
	}
}

// Names can exclude known infrastructure. They cannot establish whether an
// image is an application or whether the operator can safely interrupt it.
func excludedPauseRole(s recoverylaunch.ComposeService) bool {
	if s.RequiresPGImport {
		return true
	}
	image, _, _ := strings.Cut(s.Image, "@")
	name, _, _ := strings.Cut(path.Base(image), ":")
	for _, part := range []string{"postgres", "pgvector", "mysql", "mariadb", "mongo", "redis", "valkey", "cockroach", "timescale", "clickhouse", "memcached", "cassandra", "elasticsearch", "influxdb"} {
		if strings.Contains(name, part) {
			return true
		}
	}
	switch strings.ToLower(s.SourceName) {
	case "db", "database", "cache", "shared":
		return true
	}
	for _, m := range s.Mounts {
		for _, prefix := range []string{"/var/lib/postgresql", "/var/lib/mysql", "/data/db", "/var/lib/redis"} {
			if m.Target == prefix || strings.HasPrefix(m.Target, prefix+"/") {
				return true
			}
		}
	}
	return false
}
