package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/model"
)

// Compare explicit values by digest. Every remaining key must match the
// immutable image's defaults, including after the last override was removed.
// Neither the source environment nor image defaults leave the node.
const composeEnvironmentProof = `import sys,subprocess,json,hashlib

def environment(pairs):
 values={}
 for pair in pairs or []:
  k,eq,v=pair.partition('=')
  if not eq or not k or k in values:sys.exit(1)
  values[k]=v
 return values

def matches(actual,defaults,keys,want):
 digest=hashlib.sha256()
 for key in keys or []:
  if key not in actual:return False
  digest.update((key+'='+actual[key]+'\x00').encode('utf-8'))
 explicit=set(keys or [])
 return digest.hexdigest()==want and actual.keys()==defaults.keys()|explicit and all(actual[k]==v for k,v in defaults.items() if k not in explicit)
`

const compareComposeEnvironment = composeEnvironmentProof + `
def inspect(kind,ref,fmt):
 return json.loads(subprocess.check_output(['docker','--host=unix:///var/run/docker.sock',kind,'inspect','--format',fmt,ref],env={'PATH':'/usr/local/bin:/usr/bin:/bin','HOME':'/'},stderr=subprocess.DEVNULL))

images={}
for cid,keys,want in json.load(sys.stdin):
 actual_id,iid,env=inspect('container',cid,'[{{json .Id}},{{json .Image}},{{json (index .Config "Env")}}]')
 if actual_id!=cid:sys.exit(1)
 if iid not in images:
  # Imported images can omit Env entirely. A missing map key is an empty
  # default set, while a failed image inspection must still block capture.
  image_id,defaults=inspect('image',iid,'[{{json .Id}},{{json (index .Config "Env")}}]')
  if image_id!=iid:sys.exit(1)
  images[iid]=environment(defaults)
 if not matches(environment(env),images[iid],keys,want):sys.exit(1)
print('match')`

func matchesComposeEnvironment(ctx context.Context, node model.Node, app *ComposeDiscovery, spec *recoverylaunch.ComposeSpec, delivered bool) bool {
	var requests [][3]any
	for _, s := range spec.Services {
		if delivered && s.RequiresPGImport {
			continue
		}
		values := s.Environment
		if !delivered && s.OriginalEnvironment != nil {
			values = s.OriginalEnvironment
		}
		id := app.projects[s.ProjectDir].Containers[s.SourceName].ID
		if !composeFullID.MatchString(id) {
			return false
		}
		names := slices.Sorted(maps.Keys(values))
		hash := sha256.New()
		for _, name := range names {
			hash.Write([]byte(name + "=" + values[name] + "\x00"))
		}
		requests = append(requests, [3]any{id, names, hex.EncodeToString(hash.Sum(nil))})
	}
	if len(requests) == 0 {
		return true
	}
	data, err := json.Marshal(requests)
	if err != nil {
		return false
	}
	defer clear(data)
	var output composeBuffer
	output.limit = 16
	return composeNodeInput(ctx, node, &output, data, "python3", "-I", "-c", compareComposeEnvironment) == nil && bytes.Equal(output.Bytes(), []byte("match\n"))
}
