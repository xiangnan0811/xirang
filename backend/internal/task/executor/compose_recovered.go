package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

// The remote helper only projects runtime identities, image metadata and mount
// bindings. Never export Docker's Config.Env, commands or arbitrary labels.
const managedComposeScript = `import json,sys,os,stat,subprocess
root,project,config,overlay,network_id,bridge_id=sys.argv[1:7]
def docker(*args):
 return subprocess.check_output(['docker','--host=unix:///var/run/docker.sock',*args],env={'PATH':'/usr/local/bin:/usr/bin:/bin','HOME':'/'},stderr=subprocess.DEVNULL,text=True).strip()
def label(key):return 'com.docker.compose.'+key
if os.path.realpath(root)!=root:raise ValueError()
ids=docker('ps','-aq','--no-trunc','--filter','label='+label('project')+'='+project).splitlines()
if not ids or len(ids)>128:raise ValueError()
network=json.loads(docker('network','inspect',network_id or project+'_default'))[0]
if network_id:
 if network['Id']!=network_id or network['Name']!=overlay or not network['Internal'] or network['Driver']!='overlay' or network['Scope']!='swarm' or not network['Attachable'] or 'encrypted' not in network['Options'] or network['Options']['encrypted'] not in ('','true'):raise ValueError()
 endpoints={cid for cid,meta in network['Containers'].items() if not (cid=='lb-'+overlay and meta.get('Name')==overlay+'-endpoint')}
 if endpoints!=set(ids):raise ValueError()
else:
 if network['Name']!=project+'_default' or network['Labels'][label('project')]!=project or network['Labels'][label('network')]!='default' or set(network['Containers'])!=set(ids): raise ValueError()
services={};images={}
` + composeBridgeInspection + `
` + composePauseInspection + `
for cid in ids:
 fmt='[{{json .Id}},{{json .Name}},{{json .Image}},{{json .Config.Labels}},{{json .Mounts}},{{json .State.Running}},{{json .NetworkSettings.Networks}}]'
 actual,name,iid,labels,mounts,running,networks=json.loads(docker('container','inspect','--format',fmt,cid))
 svc=labels[label('service')]
 if actual!=cid or not running or labels[label('project')]!=project or svc in services or labels.get(label('oneoff'),'false').lower()!='false':raise ValueError()
 if networks[network['Name']]['NetworkID']!=network['Id']:raise ValueError()
 bridge='';ports=[]
 if len(networks)!=1:
  if len(networks)!=2 or not bridge_id:raise ValueError()
  bridge,ports=bridge_proof(cid,project,ids,networks)
  if bridge!=bridge_id or not ports:raise ValueError()
 if iid not in images:
  arch,system,size,imageID=json.loads(docker('image','inspect','--format','[{{json .Architecture}},{{json .Os}},{{json .Size}},{{json .Id}}]',iid))
  if imageID!=iid or system!='linux' or arch not in ('amd64','arm64') or size<0:raise ValueError()
  images[iid]=dict(Platform=system+'/'+arch,Size=size)
 binds={}
 for m in mounts:
  if m['Destination'] in binds:raise ValueError()
  if m['Type']=='bind':
   if not os.path.isabs(m['Source']) or os.path.realpath(m['Source'])!=m['Source']:raise ValueError()
   st=os.stat(m['Source'],follow_symlinks=False)
   if not (stat.S_ISREG(st.st_mode) or stat.S_ISDIR(st.st_mode)):raise ValueError()
   binds[m['Destination']]=dict(Source=m['Source'],ReadOnly=not m['RW'],Directory=stat.S_ISDIR(st.st_mode))
  elif m['Type']=='volume' and m['Driver']=='local':
   users=docker('ps','-aq','--no-trunc','--filter','volume='+m['Name']).splitlines()
   if users!=[cid]:raise ValueError()
   binds[m['Destination']]=dict(Volume=m['Name'],ReadOnly=not m['RW'])
  else:raise ValueError()
 services[svc]=dict(ID=actual,Name=name.lstrip('/'),ImageID=iid,WorkDir=labels.get(label('project.working_dir'),''),Config=labels.get(label('project.config_files'),''),Hash=labels.get(label('config-hash'),''),PG=labels.get('io.xirang.pg-import',''),Mounts=binds)
 services[svc]['Exclusive']=exclusive_mounts(cid,mounts)
 services[svc]['SourceKey']=labels.get('io.xirang.source-key','')
 services[svc]['BridgeID']=bridge;services[svc]['Published']=ports
# The PG probe image on X is an authenticated copy; there must never be a
# database container on this node. Keep it available for the next point.
for iid in sys.argv[7:]:
 arch,system,size,imageID=json.loads(docker('image','inspect','--format','[{{json .Architecture}},{{json .Os}},{{json .Size}},{{json .Id}}]',iid))
 if imageID!=iid or system!='linux' or arch not in ('amd64','arm64') or size<0:raise ValueError()
 images[iid]=dict(Platform=system+'/'+arch,Size=size)
result=dict(Services=services,Images=images,Internal=network['Internal'],NetworkID=network['Id'])
if any(not svc['PG'] for svc in services.values()):
 fd=os.open(config,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK)
 st=os.fstat(fd)
 if not stat.S_ISREG(st.st_mode) or st.st_nlink!=1 or st.st_size>4194304:raise ValueError()
 result['Config']=os.fdopen(fd,'rb').read(4194305).decode('utf-8')
print(json.dumps(result))`

type managedMount struct {
	Source, Volume      string
	ReadOnly, Directory bool
}
type managedContainer struct {
	BridgeID                                     string
	Published                                    []recoverylaunch.PortBinding
	SourceKey                                    string
	Exclusive                                    bool
	ID, Name, ImageID, WorkDir, Config, Hash, PG string
	Mounts                                       map[string]managedMount
}
type managedImage struct {
	Platform string
	Size     int64
}
type managedProject struct {
	Services  map[string]managedContainer
	Images    map[string]managedImage
	Internal  bool
	NetworkID string
	Config    string
}

func managedConfig(e RecoverySourceEvidence) string {
	return path.Join(e.Directory, ".xirang-compose-"+e.JobID+".json")
}

func (p *managedProject) verify(e RecoverySourceEvidence) (map[string]json.RawMessage, error) {
	split := e.DatabaseNodeID != 0
	if len(p.Services)+len(e.DatabaseServiceIDs) != len(e.ServiceIDs) || len(e.ServiceImages) != len(e.ServiceIDs) || (!split && !composeFullID.MatchString(p.NetworkID)) || split && (!p.Internal || p.NetworkID != e.DatabaseNetworkID || len(p.NetworkID) != 25) {
		return nil, errComposeSource
	}
	var generated struct {
		Services map[string]json.RawMessage `json:"services"`
		Networks map[string]struct {
			Name     string
			External bool
		} `json:"networks"`
	}
	if len(e.PGDigests) > len(e.ServiceIDs) {
		return nil, errComposeSource
	}
	apps := len(e.ServiceIDs) - len(e.PGDigests)
	if apps > 0 {
		if json.Unmarshal([]byte(p.Config), &generated) != nil || len(generated.Services) != apps {
			return nil, errComposeSource
		}
		if len(e.PGDigests) > 0 {
			n := generated.Networks["default"]
			expected := e.ProjectName + "_default"
			if split {
				expected = e.DatabaseNetworkName
			}
			if e.ApplicationBridgeID != "" {
				if len(generated.Networks) != 2 || n.Name != e.ProjectName+"_default" || n.External {
					return nil, errComposeSource
				}
				n = generated.Networks["database"]
			} else if len(generated.Networks) != 1 {
				return nil, errComposeSource
			}
			if !n.External || n.Name != expected {
				return nil, errComposeSource
			}
		} else if len(generated.Networks) != 0 {
			return nil, errComposeSource
		}
	}
	seen := map[string]bool{}
	for name, c := range p.Services {
		_, bridged := slices.BinarySearch(e.ApplicationBridgeServices, name)
		if bridged != (c.BridgeID != "") || bridged && c.BridgeID != e.ApplicationBridgeID {
			return nil, errComposeSource
		}
		digest, ok := strings.CutPrefix(c.ImageID, "sha256:")
		image, exists := p.Images[c.ImageID]
		if !ok || !exists || !composeFullID.MatchString(digest) || !composeFullID.MatchString(c.ID) || seen[c.ID] || e.ServiceIDs[name] != c.ID || e.ServiceImages[name] != c.ImageID || image.Size < 0 || image.Platform != "linux/amd64" && image.Platform != "linux/arm64" {
			return nil, errComposeSource
		}
		seen[c.ID] = true
		if digests, pg := e.PGDigests[name]; pg {
			if split {
				return nil, errComposeSource
			}
			if len(digests) == 0 || !p.Internal || generated.Services[name] != nil || c.Config != "" || c.WorkDir != "" || c.PG != c.Hash || !composeFullID.MatchString(c.PG) || len(c.Mounts) != 1 {
				return nil, errComposeSource
			}
			for _, d := range digests {
				if !composeFullID.MatchString(d) {
					return nil, errComposeSource
				}
			}
			for target, m := range c.Mounts {
				if target != "/var/lib/postgresql/data" && target != "/var/lib/postgresql" || !composeFullID.MatchString(m.Volume) || m.ReadOnly || m.Source != "" {
					return nil, errComposeSource
				}
			}
		} else if c.PG != "" || c.Config != managedConfig(e) || c.WorkDir != e.Directory || generated.Services[name] == nil {
			return nil, errComposeSource
		}
	}
	return generated.Services, nil
}

// The image archive is recaptured by ID. The private receipt is the only
// source of repository evidence for an ordinary tag, even if the destination
// has another local tag or a leftover index from the previous delivery.
func recoveredImageCopy(e RecoverySourceEvidence, s recoverylaunch.ComposeService, id, platform string) (recoverylaunch.ImageCopy, bool) {
	copy := recoverylaunch.ImageCopy{ID: id, Platform: platform}
	if id == "" || e.ServiceImages[s.Name] != id {
		return copy, false
	}
	if digest, ok := e.ServiceRepositoryDigests[s.Name]; ok {
		if !recoverylaunch.IndependentAuxiliary(s, digest) {
			return copy, false
		}
		copy.Digest = digest
	} else if len(e.PGDigests) > 0 && recoverylaunch.NeedsAuxiliaryProof(s) {
		return copy, false
	} else if strings.Contains(s.Image, "@") {
		copy.Digest = s.Image
	}
	return copy, true
}

func discoverDelivered(ctx context.Context, node model.Node, root string, items []recoverylaunch.Entry, e RecoverySourceEvidence, app *ComposeDiscovery) (*ComposeDiscovery, error) {
	if backupasset.ValidateOpaqueID(e.JobID) != nil || e.ProjectName != "xirang-"+e.JobID || !path.IsAbs(e.Directory) || path.Clean(e.Directory) != e.Directory || e.Directory == "/" || !strings.HasPrefix(root, e.Directory+"/") || len(e.ServiceIDs) == 0 {
		return app.block("project")
	}
	entries := map[string]recoverylaunch.EntryType{}
	for _, entry := range items {
		entries[entry.Path] = entry.Type
		if recoverylaunch.IsManifest(entry.Path) {
			app.Projects++
		}
	}
	if app.Projects == 0 {
		return nil, nil
	}
	if !e.ValidSplitBinding(node.ID) {
		return app.block("project")
	}
	args := []string{root, e.ProjectName, managedConfig(e), e.DatabaseNetworkName, e.DatabaseNetworkID, e.ApplicationBridgeID}
	for _, remote := range e.DatabaseServices {
		args = append(args, remote.ImageID)
	}
	raw, err := composeQuery(ctx, node, managedComposeScript, args...)
	defer clear(raw)
	var live managedProject
	if err != nil || json.Unmarshal(raw, &live) != nil {
		return app.block("project")
	}
	return verifyDelivered(ctx, node, root, items, entries, e, app, &live)
}

func verifyDelivered(ctx context.Context, node model.Node, root string, items []recoverylaunch.Entry, entries map[string]recoverylaunch.EntryType, e RecoverySourceEvidence, app *ComposeDiscovery, live *managedProject) (*ComposeDiscovery, error) {
	generated, err := live.verify(e)
	if err != nil {
		return app.block("project")
	}
	// A second file source can depend on a service in this one. The launch
	// document covers the whole project, even when discovery is per source.
	usedByProject := managedDependencies(generated)
	read := func(name string) ([]byte, error) {
		data, err := readComposeSource(ctx, node, root, name)
		if err != nil {
			return nil, errComposeSource
		}
		app.configs[name] = sha256.Sum256(data)
		return data, nil
	}
	containers := make(map[string]string, len(live.Services))
	binding := recoverylaunch.DeliveredProject{Output: strings.TrimPrefix(root, e.Directory+"/"), ServiceByKey: map[string]string{}}
	for name, c := range live.Services {
		containers[name] = c.Name
		if c.SourceKey != "" {
			if !composeFullID.MatchString(c.SourceKey) || binding.ServiceByKey[c.SourceKey] != "" {
				return app.block("project")
			}
			binding.ServiceByKey[c.SourceKey] = name
		}
	}
	if len(binding.ServiceByKey) != 0 && len(binding.ServiceByKey) != len(live.Services) {
		return app.block("project")
	}
	for _, remote := range e.DatabaseServices {
		s := remote.Service()
		key := recoverylaunch.ComposeSourceKey(s)
		if binding.ServiceByKey[key] != "" || containers[s.Name] != "" || live.Images[remote.ImageID].Platform != remote.Platform {
			return app.block("project")
		}
		binding.ServiceByKey[key] = s.Name
		containers[s.Name] = recoverylaunch.ComposeContainerName(e.ProjectName, s)
	}
	result, spec, err := recoverylaunch.CompileDeliveredProjects(items, read, e.PGDigests, containers, binding)
	if err != nil || spec == nil || result.Status != recoverylaunch.Supported {
		if result.Missing != "" {
			return app.block(result.Missing)
		}
		return app.block("config")
	}
	app.EncryptionAvailable = composeEncryptionAvailable()
	if !app.EncryptionAvailable {
		app.ConfigStatus = "unavailable"
		return app.block("encryption")
	}
	app.ConfigStatus = "seal_planned"
	app.ConfigPaths = slices.Sorted(maps.Keys(app.configs))
	app.ConfigFiles = len(app.ConfigPaths)
	app.SecretFiles = app.ConfigFiles - app.Projects
	spec.Imported = map[string]bool{}
	for name := range e.PGDigests {
		spec.Imported[name] = true
	}
	spec.ExternalNetwork = e.DatabaseNetworkName
	spec.ProjectBridge = e.ApplicationBridgeID != ""
	for i := range spec.Services {
		s := &spec.Services[i]
		c, ok := live.Services[s.Name]
		if e.DatabaseNodeID != 0 {
			if s.RequiresPGImport {
				for _, remote := range e.DatabaseServices {
					if remote.Name == s.Name && remote.Image == s.Image && remote.ContainerName == s.ContainerName && remote.Restart == s.Restart && remote.User == s.Environment["POSTGRES_USER"] && remote.Database == s.Environment["POSTGRES_DB"] {
						c = managedContainer{ID: e.DatabaseServiceIDs[s.Name], Name: containers[s.Name], ImageID: remote.ImageID}
						ok = true
						break
					}
				}
			} else {
				for _, dep := range s.DependsOn {
					if spec.Imported[dep] && recoverylaunch.RewriteSplitPGClient(s.Environment, e.ProjectName, dep) != nil {
						return app.block("dependency")
					}
				}
			}
		}
		if !ok || c.Name != recoverylaunch.ComposeContainerName(e.ProjectName, *s) {
			return app.block("project")
		}
		info := live.Images[c.ImageID]
		if s.Platform != "" && s.Platform != info.Platform {
			return app.block("architecture")
		}
		copy, ok := recoveredImageCopy(e, *s, c.ImageID, info.Platform)
		if !ok {
			return app.block("image")
		}
		p := app.projects[s.ProjectDir]
		if p.Images == nil {
			p = composeProject{Images: map[string]recoverylaunch.ImageCopy{}, Sizes: map[string]int64{}, Containers: map[string]composeContainer{}, Volumes: map[string]string{}, RetiredPGVolumes: map[string]bool{}}
		}
		if old, ok := p.Images[s.Image]; ok && old != copy {
			return app.block("image")
		}
		p.Images[s.Image] = copy
		p.Sizes[copy.ID] = info.Size
		if s.RequiresPGImport {
			if !spec.Imported[s.Name] || e.DatabaseNodeID == 0 && c.PG != recoverylaunch.PGImportBinding(e.ProjectName, s.Name, s.Image, e.PGDigests[s.Name]) {
				return app.block("dependency")
			}
			p.ImportedPG = append(p.ImportedPG, s.SourceName)
			for _, key := range s.RetiredPGVolumes {
				if p.Volumes[key] != "" || p.RetiredPGVolumes[key] {
					return app.block("mount")
				}
				if kind := entries[path.Join(s.ProjectDir, ".xirang-volumes", key)]; kind != "" {
					if kind != recoverylaunch.Directory {
						return app.block("mount")
					}
					p.RetiredPGVolumes[key] = true
				}
			}
		} else {
			if spec.Imported[s.Name] || len(c.Mounts) != len(s.Mounts) {
				return app.block("mount")
			}
			for _, m := range s.Mounts {
				actual, ok := c.Mounts[m.Target]
				source := path.Join(root, spec.Root, m.Source)
				if !ok || actual.Volume != "" || actual.Source != source || actual.ReadOnly != m.ReadOnly || actual.Directory != (m.Type == recoverylaunch.Directory) {
					return app.block("mount")
				}
				if key, ok := strings.CutPrefix(source, path.Join(root, s.ProjectDir, ".xirang-volumes")+"/"); ok {
					if !composeVolumeKey.MatchString(key) || !actual.Directory || p.RetiredPGVolumes[key] {
						return app.block("mount")
					}
					p.Volumes[key] = source
				}
			}
			s.Copy = &copy
			s.Platform = info.Platform
		}
		app.serviceIDs[s.Name] = c.ID
		if e.DatabaseNodeID != 0 && !s.RequiresPGImport {
			if len(s.Ports) > 0 != (c.BridgeID != "") || !samePublishedPorts(s.Ports, c.Published) {
				return app.block("project")
			}
			if c.BridgeID != "" {
				s.DefaultBridge = true
				p.recordBridge(*s, c.ImageID)
			}
		}
		p.Project = e.ProjectName
		writable := make(map[string]bool, len(c.Mounts))
		for target, mount := range c.Mounts {
			writable[target] = !mount.ReadOnly
		}
		p.Containers[s.SourceName] = composeContainer{ID: c.ID, Name: c.Name, Image: s.Image, Running: true, Exclusive: c.Exclusive && usedByProject != nil && !usedByProject[s.Name], Writable: writable}
		app.projects[s.ProjectDir] = p
	}
	if !matchesComposeEnvironment(ctx, node, app, spec, true) {
		return app.block("config")
	}
	if err := app.measureSealedScope(ctx, node, backupsource.Source{Path: root, Output: binding.Output}, items); err != nil {
		return app.block("config")
	}
	expected, err := recoverylaunch.GeneratedCompose(spec, path.Join(root, spec.Root), e.ProjectName)
	if err != nil {
		return app.block("config")
	}
	defer clear(expected)
	var canonical struct {
		Services map[string]json.RawMessage `json:"services"`
	}
	if json.Unmarshal(expected, &canonical) != nil {
		return app.block("config")
	}
	for name, service := range canonical.Services {
		if !recoverylaunch.MatchesGeneratedService(service, generated[name]) {
			return app.block("config")
		}
	}
	if checkRecoveryEntries(backupsource.Source{Path: root}, app, items) != nil {
		return app.block("mount")
	}
	app.measureImages()
	if len(app.Missing) > 0 {
		return app, errComposeSource
	}
	app.Ready = true
	app.offerPauseTargets(node.ID, root, spec)
	return app, nil
}
