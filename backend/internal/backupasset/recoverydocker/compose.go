package recoverydocker

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ComposeServiceEvidence is obtained from Docker after a fresh Compose launch.
type ComposeServiceEvidence struct {
	BridgeID    NetworkID
	Ports       []Port
	Service     string
	ContainerID ContainerID
	ImageID     ImageID
	NetworkID   NetworkID
	Started     *bool
}

// ComposeVacant rejects every pre-existing project-labeled container and the
// exact network and container names which Compose will create. It never adopts
// existing resources. Docker administration remains the trusted race boundary.
func (c *Client) ComposeVacant(ctx context.Context, project string, names []string) Status {
	if !validName(project) {
		return Rejected
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	filters, _ := json.Marshal(map[string][]string{"label": {"com.docker.compose.project=" + project}})
	query := url.Values{"all": {"1"}, "filters": {string(filters)}}
	resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/json?"+query.Encode(), nil)
	if err != nil {
		return Unavailable
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok || resp.StatusCode != http.StatusOK {
		return Unavailable
	}
	var containers []json.RawMessage
	if !decodeJSON(body, &containers) || containers == nil {
		return Unknown
	}
	if len(containers) != 0 {
		return Conflict
	}
	networkQuery := url.Values{"filters": {string(filters)}}
	resp, err = c.request(ctx, http.MethodGet, "/v"+apiVersion+"/networks?"+networkQuery.Encode(), nil)
	if err != nil {
		return Unavailable
	}
	body, ok = boundedBody(resp, maxResponse)
	var networks []json.RawMessage
	if !ok || resp.StatusCode != http.StatusOK || !decodeJSON(body, &networks) || networks == nil {
		return Unknown
	}
	if len(networks) != 0 {
		return Conflict
	}
	resp, err = c.request(ctx, http.MethodGet, "/v"+apiVersion+"/volumes?"+networkQuery.Encode(), nil)
	if err != nil {
		return Unavailable
	}
	body, ok = boundedBody(resp, maxResponse)
	var volumeList struct {
		Volumes json.RawMessage `json:"Volumes"`
	}
	if !ok || resp.StatusCode != http.StatusOK || !decodeJSON(body, &volumeList) || len(volumeList.Volumes) == 0 {
		return Unknown
	}
	if string(volumeList.Volumes) != "null" {
		var volumes []json.RawMessage
		if json.Unmarshal(volumeList.Volumes, &volumes) != nil || volumes == nil {
			return Unknown
		}
		if len(volumes) != 0 {
			return Conflict
		}
	}
	for _, name := range names {
		if !validName(name) {
			return Rejected
		}
		resp, err = c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/"+url.PathEscape(name)+"/json", nil)
		if err != nil {
			return Unavailable
		}
		_, ok = boundedBody(resp, maxResponse)
		if !ok {
			return Unavailable
		}
		if resp.StatusCode == http.StatusOK {
			return Conflict
		}
		if resp.StatusCode != http.StatusNotFound {
			return Unavailable
		}
	}
	resp, err = c.request(ctx, http.MethodGet, "/v"+apiVersion+"/networks/"+url.PathEscape(project+"_default"), nil)
	if err != nil {
		return Unavailable
	}
	_, ok = boundedBody(resp, maxResponse)
	if !ok {
		return Unavailable
	}
	if resp.StatusCode == http.StatusOK {
		return Conflict
	}
	if resp.StatusCode != http.StatusNotFound {
		return Unavailable
	}
	return OK
}

// ComposeEvidence retrieves the freshly created project's exact Docker IDs.
// It requires one container per expected service and one exact project network.
func (c *Client) ComposeEvidence(ctx context.Context, project string, services, names []string) ([]ComposeServiceEvidence, Status) {
	return c.composeEvidence(ctx, project, services, names, "", "", false)
}

var overlayID = regexp.MustCompile(`^[a-z0-9]{25}$`)

func observedPortBindings(bindings map[string][]enginePortBinding) ([]Port, bool) {
	var ports []Port
	for key, values := range bindings {
		target, proto, ok := strings.Cut(key, "/")
		n, err := strconv.ParseUint(target, 10, 16)
		if !ok || err != nil || n == 0 || proto != "tcp" && proto != "udp" || len(values) == 0 {
			return nil, false
		}
		for _, binding := range values {
			host, err := strconv.ParseUint(binding.HostPort, 10, 16)
			if err != nil || host == 0 || binding.HostIP != "" && net.ParseIP(binding.HostIP) == nil || len(ports) >= 256 {
				return nil, false
			}
			ports = append(ports, Port{HostIP: binding.HostIP, HostPort: uint16(host), ContainerPort: uint16(n), Protocol: proto})
		}
	}
	return ports, true
}

// OverlayEvidence never adopts a same-named bridge. The caller separately
// checks the authorized Swarm membership and encryption policy at both ends.
func (c *Client) OverlayEvidence(ctx context.Context, project string, services, names []string, networkName, networkID string, created bool) ([]ComposeServiceEvidence, Status) {
	if !overlayID.MatchString(networkID) || !validName(networkName) {
		return nil, Rejected
	}
	return c.composeEvidence(ctx, project, services, names, networkName, networkID, created)
}

func (c *Client) composeEvidence(ctx context.Context, project string, services, names []string, networkName, expectedID string, created bool) ([]ComposeServiceEvidence, Status) {
	if !validName(project) || len(services) == 0 || len(services) > 128 || len(names) != len(services) {
		return nil, Rejected
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	filters, _ := json.Marshal(map[string][]string{"label": {"com.docker.compose.project=" + project}})
	query := url.Values{"all": {"1"}, "filters": {string(filters)}}
	resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/json?"+query.Encode(), nil)
	if err != nil {
		return nil, Unknown
	}
	body, ok := boundedBody(resp, maxResponse)
	if !ok || resp.StatusCode != http.StatusOK {
		return nil, Unknown
	}
	var containers []struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	if !decodeJSON(body, &containers) || len(containers) != len(services) {
		return nil, Unknown
	}
	selector := expectedID
	if selector == "" {
		selector = project + "_default"
	}
	networkResponse, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/networks/"+url.PathEscape(selector), nil)
	if err != nil {
		return nil, Unknown
	}
	networkBody, ok := boundedBody(networkResponse, maxResponse)
	var network struct {
		ID     NetworkID         `json:"Id"`
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
	}
	if !ok || networkResponse.StatusCode != http.StatusOK || !decodeJSON(networkBody, &network) {
		return nil, Unknown
	}
	if expectedID != "" {
		if string(network.ID) != expectedID || network.Name != networkName {
			return nil, Unknown
		}
	} else if !validID(string(network.ID)) || network.Name != project+"_default" || network.Labels["com.docker.compose.project"] != project {
		return nil, Unknown
	}
	expectedNames := make(map[string]string, len(services))
	for i, service := range services {
		if !validName(service) || !validName(names[i]) || expectedNames[service] != "" {
			return nil, Rejected
		}
		expectedNames[service] = names[i]
	}
	found := make(map[string]ComposeServiceEvidence, len(containers))
	bridgeMembers := map[string]NetworkID{}
	for _, container := range containers {
		service := container.Labels["com.docker.compose.service"]
		if !validID(container.ID) || container.Labels["com.docker.compose.project"] != project || expectedNames[service] == "" || found[service].Service != "" {
			return nil, Unknown
		}
		resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/"+container.ID+"/json", nil)
		if err != nil {
			return nil, Unknown
		}
		body, ok := boundedBody(resp, maxResponse)
		var detail struct {
			ID         ContainerID `json:"Id"`
			Image      ImageID     `json:"Image"`
			Name       string      `json:"Name"`
			HostConfig *struct {
				NetworkMode     string                         `json:"NetworkMode"`
				PublishAllPorts bool                           `json:"PublishAllPorts"`
				PortBindings    map[string][]enginePortBinding `json:"PortBindings"`
			} `json:"HostConfig"`
			State *struct {
				Status  string `json:"Status"`
				Running *bool  `json:"Running"`
			} `json:"State"`
			Config *struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
			NetworkSettings *struct {
				Ports    map[string][]enginePortBinding `json:"Ports"`
				Networks map[string]*struct {
					NetworkID NetworkID `json:"NetworkID"`
				} `json:"Networks"`
			} `json:"NetworkSettings"`
		}
		if !ok || resp.StatusCode != http.StatusOK || !decodeJSON(body, &detail) || string(detail.ID) != container.ID || detail.Name != "/"+expectedNames[service] || !validImageID(detail.Image) ||
			detail.Config == nil || detail.Config.Labels["com.docker.compose.project"] != project || detail.Config.Labels["com.docker.compose.service"] != service || detail.NetworkSettings == nil {
			return nil, Unknown
		}
		var ports []Port
		if expectedID != "" {
			if detail.HostConfig == nil || detail.State == nil || detail.State.Running == nil {
				return nil, Unknown
			}
			if detail.HostConfig.PublishAllPorts {
				return nil, Unknown
			}
			ports, ok = observedPortBindings(detail.HostConfig.PortBindings)
			if !ok {
				return nil, Unknown
			}
			endpoint := detail.NetworkSettings.Networks[networkName]
			if endpoint == nil {
				endpoint = detail.NetworkSettings.Networks[expectedID]
			}
			mode := detail.HostConfig.NetworkMode
			if endpoint == nil {
				return nil, Unknown
			}
			if len(ports) > 0 {
				bridge := detail.NetworkSettings.Networks[project+"_default"]
				if len(detail.NetworkSettings.Networks) != 2 || bridge == nil || mode != project+"_default" || !created && !validID(string(bridge.NetworkID)) {
					return nil, Unknown
				}
				bridgeMembers[container.ID] = bridge.NetworkID
			} else if len(detail.NetworkSettings.Networks) != 1 || mode != expectedID && mode != networkName {
				return nil, Unknown
			}
			if !created && (detail.NetworkSettings.Ports == nil || compareRuntimePorts(ports, detail.NetworkSettings.Ports) != Running) {
				return nil, Unknown
			}
			if created {
				if detail.State.Status != "created" || *detail.State.Running || endpoint.NetworkID != "" && string(endpoint.NetworkID) != expectedID {
					return nil, Unknown
				}
				found[service] = ComposeServiceEvidence{Service: service, ContainerID: detail.ID, ImageID: detail.Image, NetworkID: network.ID, Started: detail.State.Running, Ports: ports}
				continue
			}
		}
		matchedNetwork := false
		for _, endpoint := range detail.NetworkSettings.Networks {
			if endpoint != nil && endpoint.NetworkID == network.ID {
				matchedNetwork = true
			}
		}
		if !matchedNetwork {
			return nil, Unknown
		}
		var started *bool
		if detail.State != nil {
			started = detail.State.Running
		}
		found[service] = ComposeServiceEvidence{Service: service, ContainerID: detail.ID, ImageID: detail.Image, NetworkID: network.ID, Started: started, Ports: ports}
	}
	if len(bridgeMembers) > 0 {
		bridge, ok := c.projectBridge(ctx, project, bridgeMembers, created)
		if !ok {
			return nil, Unknown
		}
		for name, item := range found {
			if len(item.Ports) > 0 {
				item.BridgeID = bridge
				found[name] = item
			}
		}
	}
	result := make([]ComposeServiceEvidence, 0, len(services))
	for _, service := range services {
		evidence, ok := found[service]
		if !ok {
			return nil, Unknown
		}
		result = append(result, evidence)
	}
	return result, OK
}
