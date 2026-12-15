package recoverydocker

import (
	"context"
	"net"
	"net/http"
	"strconv"
)

// InspectContainerPorts verifies each recorded binding against the exact
// running container's observed ports. It does not probe an arbitrary endpoint.
func (c *Client) InspectContainerPorts(ctx context.Context, container ContainerID, expected []Port) Status {
	if !validID(string(container)) || expected == nil || len(expected) > 256 {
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
	var result struct {
		ID    ContainerID `json:"Id"`
		State *struct {
			Running *bool `json:"Running"`
		} `json:"State"`
		NetworkSettings *struct {
			Ports map[string][]struct {
				HostIP   string `json:"HostIp"`
				HostPort string `json:"HostPort"`
			} `json:"Ports"`
		} `json:"NetworkSettings"`
	}
	if !ok || resp.StatusCode != http.StatusOK || !decodeJSON(body, &result) || result.ID != container || result.State == nil || result.State.Running == nil {
		return Unknown
	}
	if !*result.State.Running {
		return NotRunning
	}
	if result.NetworkSettings == nil || result.NetworkSettings.Ports == nil {
		return Unknown
	}
	matchesBinding := func(port Port, ip, number string) bool {
		if number != strconv.Itoa(int(port.HostPort)) {
			return false
		}
		actual := net.ParseIP(ip)
		if ip != "" && actual == nil {
			return false
		}
		if port.HostIP == "" {
			return ip == "" || actual.IsUnspecified()
		}
		wanted := net.ParseIP(port.HostIP)
		return wanted != nil && actual != nil && wanted.Equal(actual)
	}
	for _, port := range expected {
		if port.HostPort == 0 || port.ContainerPort == 0 || (port.Protocol != "tcp" && port.Protocol != "udp") {
			return Rejected
		}
		wanted := net.ParseIP(port.HostIP)
		if port.HostIP != "" && wanted == nil {
			return Rejected
		}
		bindings := result.NetworkSettings.Ports[strconv.Itoa(int(port.ContainerPort))+"/"+port.Protocol]
		matched := false
		for _, binding := range bindings {
			if matchesBinding(port, binding.HostIP, binding.HostPort) {
				matched = true
				break
			}
		}
		if !matched {
			return Unknown
		}
	}
	for key, bindings := range result.NetworkSettings.Ports {
		for _, binding := range bindings {
			matched := false
			for _, port := range expected {
				if key == strconv.Itoa(int(port.ContainerPort))+"/"+port.Protocol && matchesBinding(port, binding.HostIP, binding.HostPort) {
					matched = true
					break
				}
			}
			if !matched {
				return Unknown
			}
		}
	}
	return Running
}
