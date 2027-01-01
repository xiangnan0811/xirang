package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"xirang/backend/internal/backupasset/recoverydocker"
	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

// PG18 mounts the parent of a versioned data directory. The caller may omit
// that parent only when every entry (including dotfiles) belongs to the chain.
const composePGDataProbe = `set -eu
only_child() {
 test -r "$1" && test -x "$1" && test -d "$1/$2" && test ! -L "$1/$2" || exit 1
 for f in "$1"/* "$1"/.[!.]* "$1"/..?*; do
  test -e "$f" || test -L "$f" || continue
  test "$f" = "$1/$2" || exit 1
 done
}
if test "$PG_MAJOR" = 18; then
 test "$1" = /var/lib/postgresql && test "$PGDATA" = "$1/18/docker" || exit 1
 only_child "$1" 18
 only_child "$1/18" docker
else
 test "$PGDATA" = "$1" || exit 1
fi
test "$(readlink -f "$PGDATA")" = "$PGDATA" || exit 1
cd "$PGDATA"
test -f PG_VERSION && test ! -L PG_VERSION && test "$(cat PG_VERSION)" = "$PG_MAJOR" || exit 1
test -s global/pg_control && test -d base && test -s postmaster.pid || exit 1
test "$(sed -n 2p postmaster.pid)" = "$PGDATA" || exit 1
for f in * .[!.]* ..?*; do
 test -e "$f" || test -L "$f" || continue
 test ! -L "$f" || exit 1
 case "$f" in PG_VERSION|base|global|pg_commit_ts|pg_dynshmem|pg_logical|pg_multixact|pg_notify|pg_replslot|pg_serial|pg_snapshots|pg_stat|pg_stat_tmp|pg_subtrans|pg_tblspc|pg_twophase|pg_wal|pg_xact|pg_hba.conf|pg_ident.conf|postgresql.conf|postgresql.auto.conf|postmaster.opts|postmaster.pid|current_logfiles|pg_internal.init) :;; *) exit 1;; esac
done
printf '%s ' "$PGDATA"
stat -Lc '%d:%i' "$1"`

// Inspect only containers whose Compose labels bind the exact config file and
// directory. Never export Docker Config.Env or run Compose on source input.
const composeInspectScript = `import json,sys,os,subprocess
root,manifest=sys.argv[1:]
def docker(*args):
 return subprocess.check_output(['docker','--host=unix:///var/run/docker.sock',*args],env={'PATH':'/usr/local/bin:/usr/bin:/bin','HOME':'/'},stderr=subprocess.DEVNULL,text=True).strip()
def label(k):return 'com.docker.compose.'+k
ids=docker('ps','-aq','--no-trunc','--filter','label='+label('project.working_dir')+'='+root).splitlines()
if not ids or len(ids)>128:raise ValueError()
containers={};volumes={};images={};sizes={};project=None
` + composeBridgeInspection + `
` + composePauseInspection + `
def blocked(reason):
 print(json.dumps(dict(Failure=reason)));sys.exit()
for cid in ids:
 fmt='[{{json .Config.Labels}},{{json .Config.Image}},{{json .Image}},{{json .Mounts}},{{json .State.Running}},{{json .Id}},{{json .NetworkSettings.Networks}},{{json .Name}}]'
 labels,ref,iid,mounts,running,actual_id,networks,name=json.loads(docker('container','inspect','--format',fmt,cid))
 if actual_id!=cid or labels[label('project.working_dir')]!=root:raise ValueError()
 service=labels[label('service')];owner=labels[label('project')]
 if not owner or project not in (None,owner) or service in containers or labels[label('project.config_files')]!=os.path.join(root,manifest) or labels.get(label('oneoff'),'False').lower()!='false':raise ValueError()
 project=owner
 try:
  arch,system,digests,size,actual=json.loads(docker('image','inspect','--format','[{{json .Architecture}},{{json .Os}},{{json .RepoDigests}},{{json .Size}},{{json .Id}}]',iid))
 except subprocess.CalledProcessError:
  if iid not in docker('image','ls','-aq','--no-trunc').splitlines():blocked('image')
  raise
 if actual!=iid or not isinstance(size,int) or size<0:raise ValueError()
 if system!='linux' or arch not in ('amd64','arm64'):blocked('architecture')
 sizes[iid]=size
 digest=next((d for d in (digests or []) if '@' not in ref or d.split('@')[-1]==ref.split('@')[-1]),'')
 if '@' in ref and not digest:raise ValueError()
 image=dict(id=iid,platform=system+'/'+arch,digest=digest)
 if ref in images and images[ref]!=image:raise ValueError()
 images[ref]=image
 bindings={}
 for m in mounts:
  if m['Type']=='bind': bindings[m['Destination']]=m['Source'];continue
  if m['Type']!='volume' or m['Driver']!='local':blocked('mount')
  v=json.loads(docker('volume','inspect',m['Name']))[0];key=(v.get('Labels') or {}).get(label('volume'))
  if not key or v['Labels'].get(label('project'))!=project or v.get('Options') or v['Mountpoint']!=m['Source'] or v['Driver']!='local' or os.path.realpath(m['Source'])!=m['Source']:blocked('mount')
  if key in volumes and volumes[key]!=m['Source']:blocked('mount')
  users=docker('ps','-aq','--no-trunc','--filter','volume='+m['Name']).splitlines()
  if not users or not set(users).issubset(ids):blocked('mount')
  volumes[key]=m['Source'];bindings[m['Destination']]=key
 writable={m['Destination']:m.get('RW') is True for m in mounts}
 eligible=running and exclusive_mounts(cid,mounts) and isolated_networks(networks,project,ids,cid)
 pgdata='';verified=False
 if ref.split('@')[0].split(':')[0] in ('postgres','library/postgres','docker.io/library/postgres','docker.io/postgres') and running and len(mounts)==1:
  m=mounts[0]
  if m['Destination'] in ('/var/lib/postgresql/data','/var/lib/postgresql') and exclusive_mounts(cid,mounts):
   probe='''` + composePGDataProbe + `'''
   try:
    pgdata,identity=docker('exec',cid,'sh','-c',probe,'sh',m['Destination']).split()
    if m['Type']=='bind':
     st=os.stat(m['Source'],follow_symlinks=False)
     if identity!=str(st.st_dev)+':'+str(st.st_ino):blocked('mount')
    verified=True
   except (subprocess.CalledProcessError,OSError,ValueError):blocked('mount')
 containers[service]=dict(ID=cid,Name=name.lstrip('/'),Image=ref,Running=running,Mounts=bindings,Exclusive=eligible,Writable=writable,PGData=pgdata,PGDataVerified=verified)
 if running and set(networks)=={project+'_default'}:
  bridge,ports=bridge_proof(cid,project,ids,networks)
  containers[service].update(BridgeID=bridge,Published=ports)
print(json.dumps(dict(Project=project,Containers=containers,Volumes=volumes,Images=images,Sizes=sizes)))`

var composeFullID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var composeVolumeKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func inspectComposeProject(ctx context.Context, node model.Node, root, manifest string) (composeProject, error) {
	var p composeProject
	raw, err := composeQuery(ctx, node, composeInspectScript, root, manifest)
	if err != nil || json.Unmarshal(raw, &p) != nil || len(p.Containers) == 0 {
		return p, errComposeSource
	}
	for _, c := range p.Containers {
		if !composeFullID.MatchString(c.ID) {
			return p, errComposeSource
		}
	}
	for _, image := range p.Images {
		if !strings.HasPrefix(image.ID, "sha256:") || !composeFullID.MatchString(image.ID[7:]) {
			return p, errComposeSource
		}
	}
	for key, source := range p.Volumes {
		if !composeVolumeKey.MatchString(key) || !filepath.IsAbs(source) || filepath.Clean(source) != source || filepath.Base(source) != "_data" || strings.ContainsAny(source, "\r\n") {
			return p, errComposeSource
		}
	}
	return p, nil
}

func writeImageIndex(images string, p composeProject) error {
	data, err := json.Marshal(p.Images)
	if err != nil || os.WriteFile(filepath.Join(images, "index.json"), data, 0600) != nil {
		return errComposeSource
	}
	if len(p.BridgeProofs) > 0 {
		data, err := json.Marshal(p.BridgeProofs)
		if err != nil || os.WriteFile(filepath.Join(images, "bridge.json"), data, 0600) != nil {
			return errComposeSource
		}
	}
	if len(p.ImportedPG) > 0 {
		data, err := json.Marshal(p.ImportedPG)
		if err != nil || os.WriteFile(filepath.Join(images, "pg-import.json"), data, 0600) != nil {
			return errComposeSource
		}
	}
	return nil
}

func PreserveCompose(ctx context.Context, node model.Node, src backupsource.Source, output string, item *backupsource.InventoryItem, app *ComposeDiscovery) error {
	if evidence, ok := RecoverySourceEvidenceFromContext(ctx); ok && src.Path != filepath.Join(evidence.Directory, src.Output) {
		return errComposeSource
	}
	if app == nil || !app.Ready {
		return errComposeSource
	}
	for dir, p := range app.projects {
		project := filepath.Join(output, dir)
		resolved, err := filepath.EvalSymlinks(project)
		if err != nil || resolved != project {
			return errComposeSource
		}
		images := filepath.Join(project, ".xirang-images")
		if err = os.Mkdir(images, 0700); err != nil {
			return errComposeSource
		}
		saved := map[string]bool{}
		for _, image := range p.Images {
			if saved[image.ID] {
				continue
			}
			saved[image.ID] = true
			file, err := os.OpenFile(filepath.Join(images, image.ID[7:]+".tar"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return errComposeSource
			}
			err = composeNodeCommand(ctx, node, file, "docker", "--host=unix:///var/run/docker.sock", "image", "save", image.ID)
			if errors.Join(err, file.Close()) != nil {
				return errComposeSource
			}
			archive, err := os.Open(file.Name())
			if err != nil {
				return errComposeSource
			}
			valid := recoverydocker.ValidateImageCopy(archive, recoverydocker.ImageID(image.ID), image.Platform)
			if archive.Close() != nil || !valid {
				return errComposeSource
			}
		}
		if err := writeImageIndex(images, p); err != nil {
			return errComposeSource
		}
		prefix := filepath.Join(src.Output, dir, ".xirang-images")
		item.Generated = append(item.Generated, prefix, filepath.Join(prefix, "index.json"))
		if len(p.BridgeProofs) > 0 {
			item.Generated = append(item.Generated, filepath.Join(prefix, "bridge.json"))
		}
		for id := range saved {
			item.Generated = append(item.Generated, filepath.Join(prefix, id[7:]+".tar"))
		}
		if len(p.ImportedPG) > 0 {
			item.Generated = append(item.Generated, filepath.Join(prefix, "pg-import.json"))
		}
		if len(p.Volumes) > 0 {
			parent := filepath.Join(project, ".xirang-volumes")
			item.Generated = append(item.Generated, filepath.Join(src.Output, dir, ".xirang-volumes"))
			if os.Mkdir(parent, 0700) != nil {
				return errComposeSource
			}
			for key, source := range p.Volumes {
				target := filepath.Join(parent, key)
				task := model.Task{Node: node, NodeID: node.ID}
				volume := backupsource.Source{Kind: backupsource.KindFiles, Path: source + "/", ID: src.ID, Output: filepath.Join(src.Output, dir, ".xirang-volumes", key)}
				if captureComposedFiles(ctx, task, rsyncconfinement.Policy{}, volume, target, filepath.Dir(output), nil) != nil {
					return errComposeSource
				}
				metadata, err := sourceFileMetadata(ctx, node, volume, target)
				if err != nil {
					return errComposeSource
				}
				item.Fidelity = append(item.Fidelity, metadata...)
			}
		}
	}
	slices.Sort(item.Generated)
	for name, digest := range app.configs {
		data, err := readComposeSource(ctx, model.Node{}, output, name)
		if err != nil || sha256.Sum256(data) != digest {
			return errComposeSource
		}
	}
	entries, err := composeInventory(ctx, model.Node{}, output)
	if err != nil {
		return errComposeSource
	}
	classified, _, err := recoverylaunch.CompileProjects(entries, func(name string) ([]byte, error) { return readComposeSource(ctx, model.Node{}, output, name) })
	if err != nil || classified.Status != recoverylaunch.Supported {
		return errComposeSource
	}
	return nil
}
