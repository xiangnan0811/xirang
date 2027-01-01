package executor

import "xirang/backend/internal/backupasset/recoverylaunch"

// An explicit port alone is not evidence that the original application had
// egress. Only the authenticated live project can produce a bridge marker.
const composeBridgeInspection = `
def bridge_proof(cid,project,ids,networks):
 try:
  name=project+'_default';endpoint=networks[name]
  if not endpoint.get('Gateway'):return '',[]
  net=json.loads(docker('network','inspect',endpoint['NetworkID']))[0]
  if net['Name']!=name or net['Id']!=endpoint['NetworkID'] or net['Internal'] or net['Driver']!='bridge' or net['Scope']!='local' or net['Labels'][label('project')]!=project or net['Labels'][label('network')]!='default' or net.get('Options') or cid not in net['Containers'] or not set(net['Containers']).issubset(ids):return '',[]
  if not set(docker('ps','-aq','--no-trunc','--filter','network='+name,'--filter','network='+net['Id']).splitlines()).issubset(ids):return '',[]
  fmt='[{{json .HostConfig.PublishAllPorts}},{{json .HostConfig.PortBindings}},{{json .NetworkSettings.Ports}}]'
  all_ports,configured,actual=json.loads(docker('container','inspect','--format',fmt,cid))
  if all_ports or not configured or not actual:return '',[]
  result=[];covered=set()
  for key,bindings in configured.items():
   port,protocol=key.split('/')
   for pair in bindings:
    host=pair['HostIp'];number=pair['HostPort']
    matches=[(key,b['HostIp'],b['HostPort']) for b in actual.get(key) or [] if b['HostPort']==number and (b['HostIp']==host or not host and b['HostIp'] in ('0.0.0.0','::'))]
    if not matches or not number:return '',[]
    covered.update(matches);result.append(dict(HostIP=host,HostPort=int(number),ContainerPort=int(port),Protocol=protocol))
  if any((k,b['HostIp'],b['HostPort']) not in covered for k,v in actual.items() for b in v or []):return '',[]
  return net['Id'],result
 except (KeyError,TypeError,IndexError,ValueError,OSError,subprocess.CalledProcessError):return '',[]
`

func samePublishedPorts(expected, observed []recoverylaunch.PortBinding) bool {
	if len(expected) != len(observed) {
		return false
	}
	counts := map[recoverylaunch.PortBinding]int{}
	for _, p := range expected {
		counts[p]++
	}
	for _, p := range observed {
		if counts[p] == 0 {
			return false
		}
		counts[p]--
	}
	return true
}

func (p *composeProject) recordBridge(s recoverylaunch.ComposeService, imageID string) {
	if p.BridgeProofs == nil {
		p.BridgeProofs = map[string]string{}
	}
	p.BridgeProofs[s.SourceName] = recoverylaunch.BridgeProof(s.SourceName, imageID, s.Ports)
}
