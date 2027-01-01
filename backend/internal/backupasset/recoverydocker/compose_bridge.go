package recoverydocker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// A stopped container might not yet have an endpoint ID. Inspect the exact
// project network and include stopped attachments in the membership proof.
func (c *Client) projectBridge(ctx context.Context, project string, members map[string]NetworkID, created bool) (NetworkID, bool) {
	name := project + "_default"
	response, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/networks/"+url.PathEscape(name), nil)
	if err != nil {
		return "", false
	}
	body, ok := boundedBody(response, maxResponse)
	var bridge struct {
		ID                  NetworkID `json:"Id"`
		Name, Driver, Scope string
		Internal            *bool
		Options, Labels     map[string]string
		Containers          map[string]json.RawMessage
	}
	if !ok || response.StatusCode != http.StatusOK || !decodeJSON(body, &bridge) || !validID(string(bridge.ID)) || bridge.Name != name || bridge.Driver != "bridge" || bridge.Scope != "local" || bridge.Internal == nil || *bridge.Internal || len(bridge.Options) != 0 || bridge.Labels["com.docker.compose.project"] != project || bridge.Labels["com.docker.compose.network"] != "default" {
		return "", false
	}
	for id, endpoint := range members {
		if endpoint != "" && endpoint != bridge.ID || !created && (endpoint == "" || bridge.Containers[id] == nil) {
			return "", false
		}
	}
	for id := range bridge.Containers {
		if _, found := members[id]; !found {
			return "", false
		}
	}
	filters, _ := json.Marshal(map[string][]string{"network": {name, string(bridge.ID)}})
	query := url.Values{"all": {"1"}, "filters": {string(filters)}}
	response, err = c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/json?"+query.Encode(), nil)
	if err != nil {
		return "", false
	}
	body, ok = boundedBody(response, maxResponse)
	var containers []struct {
		ID string `json:"Id"`
	}
	if !ok || response.StatusCode != http.StatusOK || !decodeJSON(body, &containers) || len(containers) != len(members) {
		return "", false
	}
	for _, item := range containers {
		if _, found := members[item.ID]; !found {
			return "", false
		}
		delete(members, item.ID)
	}
	return bridge.ID, len(members) == 0
}
