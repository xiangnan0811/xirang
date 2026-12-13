package recoverydocker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// ComposeServiceEvidence is obtained from Docker after a fresh Compose launch.
type ComposeServiceEvidence struct {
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
	networkResponse, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/networks/"+url.PathEscape(project+"_default"), nil)
	if err != nil {
		return nil, Unknown
	}
	networkBody, ok := boundedBody(networkResponse, maxResponse)
	var network struct {
		ID     NetworkID         `json:"Id"`
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
	}
	if !ok || networkResponse.StatusCode != http.StatusOK || !decodeJSON(networkBody, &network) || !validID(string(network.ID)) || network.Name != project+"_default" || network.Labels["com.docker.compose.project"] != project {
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
			ID    ContainerID `json:"Id"`
			Image ImageID     `json:"Image"`
			Name  string      `json:"Name"`
			State *struct {
				Running *bool `json:"Running"`
			} `json:"State"`
			Config *struct {
				Labels map[string]string `json:"Labels"`
			} `json:"Config"`
			NetworkSettings *struct {
				Networks map[string]*struct {
					NetworkID NetworkID `json:"NetworkID"`
				} `json:"Networks"`
			} `json:"NetworkSettings"`
		}
		if !ok || resp.StatusCode != http.StatusOK || !decodeJSON(body, &detail) || string(detail.ID) != container.ID || detail.Name != "/"+expectedNames[service] || !validImageID(detail.Image) ||
			detail.Config == nil || detail.Config.Labels["com.docker.compose.project"] != project || detail.Config.Labels["com.docker.compose.service"] != service || detail.NetworkSettings == nil {
			return nil, Unknown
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
		found[service] = ComposeServiceEvidence{Service: service, ContainerID: detail.ID, ImageID: detail.Image, NetworkID: network.ID, Started: started}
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
