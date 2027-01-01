package recoverytarget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"time"
)

type pgDockerInfo struct {
	ID, OSType, Architecture string
	Swarm                    struct {
		LocalNodeState, NodeID string
		ControlAvailable       bool
		Cluster                struct{ ID string }
	}
}
type pgDockerNode struct {
	ID          string
	Spec        struct{ Role, Availability string }
	Description struct {
		Platform struct{ OS, Architecture string }
	}
	Status        struct{ State, Addr string }
	ManagerStatus struct{ Reachability string }
}
type pgDockerNetwork struct {
	ID, Name, Scope, Driver                               string
	Internal, Attachable, Ingress, ConfigOnly, EnableIPv6 bool
	Options                                               map[string]string
	IPAM                                                  struct {
		Driver string
		Config []struct{ Subnet, Gateway, IPRange string }
	}
	Containers map[string]struct{ Name string }
	Services   map[string]json.RawMessage
}

func (n pgDockerNetwork) eligible() bool {
	encrypted, present := n.Options["encrypted"]
	if n.Driver != "overlay" || n.Scope != "swarm" || !n.Internal || !n.Attachable || n.Ingress || n.ConfigOnly || n.EnableIPv6 || !present || encrypted != "" && encrypted != "true" || !swarmPGID.MatchString(n.ID) || !swarmPGName.MatchString(n.Name) {
		return false
	}
	if n.IPAM.Driver != "default" || len(n.IPAM.Config) != 1 {
		return false
	}
	subnet, err := netip.ParsePrefix(n.IPAM.Config[0].Subnet)
	if err != nil || !subnet.Addr().Is4() || subnet.Masked() != subnet {
		return false
	}
	for _, p := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		block := netip.MustParsePrefix(p)
		if block.Bits() <= subnet.Bits() && block.Contains(subnet.Addr()) {
			return true
		}
	}
	return false
}

func pgDigest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Inventory both managers, not just Docker's data-plane gossip peers. Since
// these are the only members, two local endpoint inventories cover the swarm.
func pgNetworkProof(info pgDockerInfo, nodes []pgDockerNode, n pgDockerNetwork) (PGNetwork, bool) {
	if info.ID == "" || info.OSType != "linux" || info.Swarm.LocalNodeState != "active" || !info.Swarm.ControlAvailable || len(nodes) != 2 || !n.eligible() {
		return PGNetwork{}, false
	}
	proof := PGNetwork{ID: n.ID, Name: n.Name, Cluster: info.Swarm.Cluster.ID, Node: info.Swarm.NodeID, Engine: pgDigest(info.ID)}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	if nodes[0].ID == nodes[1].ID || nodes[0].Status.Addr == nodes[1].Status.Addr {
		return PGNetwork{}, false
	}
	for _, node := range nodes {
		if node.Spec.Role != "manager" || node.Spec.Availability != "active" || node.ManagerStatus.Reachability != "reachable" || node.Status.State != "ready" || node.Description.Platform.OS != "linux" || node.Description.Platform.Architecture == "" {
			return PGNetwork{}, false
		}
		if node.ID == proof.Node {
			switch node.Description.Platform.Architecture {
			case "amd64", "x86_64":
				proof.Platform = "linux/amd64"
			case "arm64", "aarch64":
				proof.Platform = "linux/arm64"
			default:
				return PGNetwork{}, false
			}
		} else {
			proof.Peer = node.ID
		}
	}
	// Exclude changing local endpoints and include effective IPAM and encryption.
	proof.Digest = pgDigest([]any{nodes, n.ID, n.Name, n.Options, n.IPAM})
	return proof, proof.valid()
}

func pgLocalEndpoints(n pgDockerNetwork, allowed []string, actual []string) bool {
	if len(n.Services) != 0 {
		return false
	}
	expected := make(map[string]bool, len(allowed))
	for _, id := range allowed {
		if !lowerHex(id, 64) {
			return false
		}
		expected[id] = true
	}
	for id, endpoint := range n.Containers {
		// Docker's internal overlay sandbox is not a workload endpoint.
		if id == "lb-"+n.Name && endpoint.Name == n.Name+"-endpoint" {
			continue
		}
		if !expected[id] {
			return false
		}
	}
	for _, id := range actual {
		if !expected[id] {
			return false
		}
		delete(expected, id)
	}
	return len(expected) == 0
}

type pgSwarmTask struct {
	Status              struct{ State string }
	Spec                struct{ Networks []struct{ Target string } }
	NetworksAttachments []struct {
		Network struct {
			ID   string
			Spec struct{ Name string }
		}
	}
}

// During a rolling service update, tasks from the previous specification can
// remain live after the manager stops advertising the old network on the
// service. Inspect assigned and pending tasks as well as materialized endpoints.
func (task pgSwarmTask) usesNetwork(n pgDockerNetwork) bool {
	switch task.Status.State {
	case "complete", "shutdown", "failed", "rejected", "remove":
		return false
	}
	for _, ref := range task.Spec.Networks {
		if ref.Target == n.ID || ref.Target == n.Name {
			return true
		}
	}
	for _, endpoint := range task.NetworksAttachments {
		if endpoint.Network.ID == n.ID || endpoint.Network.Spec.Name == n.Name {
			return true
		}
	}
	return false
}

func readPGNetwork(ctx context.Context, allowed []string) (PGNetwork, error) {
	get := func(route string, out any) bool { return pgAPI(ctx, route, nil, http.StatusOK, out) == nil }
	var info pgDockerInfo
	var nodes []pgDockerNode
	var nets []pgDockerNetwork
	if !get("/info", &info) || !info.Swarm.ControlAvailable || !get("/nodes", &nodes) || !get("/networks", &nets) {
		return PGNetwork{}, errPG
	}
	var selected pgDockerNetwork
	for _, n := range nets {
		if n.eligible() {
			if selected.ID != "" {
				return PGNetwork{}, errPG
			}
			selected = n
		}
	}
	if selected.ID == "" {
		return PGNetwork{}, errPG
	}
	for _, n := range nets {
		if n.Name == selected.Name && n.ID != selected.ID {
			return PGNetwork{}, errPG
		}
	}
	var network pgDockerNetwork
	// A verbose inspect synthesizes a service with an empty name for ordinary
	// standalone endpoints. Inspect the authoritative service list separately.
	if !get("/networks/"+selected.ID, &network) || network.ID != selected.ID || network.Name != selected.Name {
		return PGNetwork{}, errPG
	}
	proof, ok := pgNetworkProof(info, nodes, network)
	if !ok {
		return PGNetwork{}, errPG
	}
	var services []struct {
		Spec struct {
			TaskTemplate struct{ Networks []struct{ Target string } }
			Networks     []struct{ Target string }
		}
	}
	if !get("/services", &services) || services == nil {
		return PGNetwork{}, errPG
	}
	for _, svc := range services {
		for _, attachment := range append(svc.Spec.TaskTemplate.Networks, svc.Spec.Networks...) {
			if attachment.Target == network.ID || attachment.Target == network.Name {
				return PGNetwork{}, errPG
			}
		}
	}
	var tasks []pgSwarmTask
	if !get("/tasks", &tasks) || tasks == nil {
		return PGNetwork{}, errPG
	}
	for _, task := range tasks {
		if task.usesNetwork(network) {
			return PGNetwork{}, errPG
		}
	}
	// Include stopped standalone containers, which need not appear in the
	// overlay's current endpoint table but could later rejoin on restart.
	if !pgCheckLocalInventory(ctx, network, allowed) {
		return PGNetwork{}, errPG
	}
	return proof, nil
}

func pgCheckLocalInventory(ctx context.Context, network pgDockerNetwork, allowed []string) bool {
	// Created but not yet started containers have a network name and an
	// empty endpoint ID. Docker's ID-only filter would miss them entirely.
	var local []struct{ ID string }
	filters := url.Values{"filters": {`{"network":["` + network.ID + `","` + network.Name + `"]}`}, "all": {"true"}}
	if pgAPI(ctx, "/containers/json?"+filters.Encode(), nil, http.StatusOK, &local) != nil || local == nil {
		return false
	}
	ids := make([]string, len(local))
	for i, c := range local {
		ids[i] = c.ID
	}
	return pgLocalEndpoints(network, allowed, ids)
}

func CheckPGNetwork(ctx context.Context, n PGNetwork, containers []string) bool {
	current, err := readPGNetwork(ctx, containers)
	return err == nil && n == current
}

func inspectPGNetwork(req Request) Response {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	n, err := readPGNetwork(ctx, req.PGContainers)
	if err != nil {
		return response(Unavailable)
	}
	r := response(Ready)
	r.PGNetwork = &n
	return r
}
