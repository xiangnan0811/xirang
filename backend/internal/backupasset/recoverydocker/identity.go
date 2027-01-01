package recoverydocker

import (
	"context"
	"net/http"
)

// InspectContainerExpected reports Running only when the exact recorded
// container is running with the recorded image and attached network IDs. A
// stopped container is NotRunning; an identity mismatch or malformed response
// is Unknown. A request deadline is Unavailable. Object provenance remains the caller's responsibility.
func (c *Client) InspectContainerExpected(ctx context.Context, container ContainerID, image ImageID, network NetworkID) Status {
	return c.inspectContainerNetworks(ctx, container, image, network, "")
}

func (c *Client) InspectBridgedApplication(ctx context.Context, container ContainerID, image ImageID, network, bridge NetworkID) Status {
	if !validID(string(bridge)) || !overlayID.MatchString(string(network)) {
		return Rejected
	}
	return c.inspectContainerNetworks(ctx, container, image, network, bridge)
}

func (c *Client) inspectContainerNetworks(ctx context.Context, container ContainerID, image ImageID, network, bridge NetworkID) Status {
	if !validID(string(container)) || !validImageID(image) || (!validID(string(network)) && !overlayID.MatchString(string(network))) {
		return Rejected
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, "/v"+apiVersion+"/containers/"+string(container)+"/json", nil)
	if err != nil {
		return readOnlyInspectionError(ctx, err)
	}
	body, ok, readErr := boundedBodyWithError(resp, maxResponse)
	if !ok {
		return readOnlyInspectionError(ctx, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return mutationFailure(resp.StatusCode)
	}
	var result struct {
		ID    ContainerID `json:"Id"`
		Image ImageID     `json:"Image"`
		State *struct {
			Running *bool `json:"Running"`
		} `json:"State"`
		NetworkSettings *struct {
			Networks map[string]*struct {
				NetworkID NetworkID `json:"NetworkID"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if !decodeJSON(body, &result) || result.ID != container || result.Image != image || result.State == nil || result.State.Running == nil {
		return Unknown
	}
	if !*result.State.Running {
		return NotRunning
	}
	want := 1
	if bridge != "" {
		want++
	}
	if result.NetworkSettings == nil || overlayID.MatchString(string(network)) && len(result.NetworkSettings.Networks) != want {
		return Unknown
	}
	hasNetwork, hasBridge := false, bridge == ""
	for _, endpoint := range result.NetworkSettings.Networks {
		if endpoint != nil {
			hasNetwork = hasNetwork || endpoint.NetworkID == network
			hasBridge = hasBridge || endpoint.NetworkID == bridge
		}
	}
	if !hasNetwork || !hasBridge {
		return Unknown
	}
	return Running
}
