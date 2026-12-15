package recoverydocker

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
)

// ProbeContainerHTTP checks an owned container's published TCP port and then
// requests its root over loopback. A successful HTTP response is evidence only
// after the same ID and binding have been re-observed. The caller must authorize
// the ID and expected port from its own durable receipt. This does not prove
// atomicity against a trusted Docker administrator changing the host meanwhile.
//
// 2xx and 3xx are considered responses; redirects are never followed. Other
// HTTP status codes mean NotReady. A local transport failure is Unavailable;
// malformed or indeterminate Engine evidence is Unknown. No response data or
// transport errors are returned.
func (c *Client) ProbeContainerHTTP(ctx context.Context, container ContainerID, expected Port) Status {
	address, expectedIP, ok := localProbeAddress(expected)
	if !validID(string(container)) || !ok {
		return Rejected
	}
	if status := c.inspectHTTPBinding(ctx, container, expected, expectedIP); status != Running {
		return status
	}

	probeCtx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()
	u := url.URL{Scheme: "http", Host: address, Path: "/"}
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Unknown
	}
	resp, err := c.probe.Do(req)
	if err != nil {
		return Unavailable
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return NotReady
	}
	return c.inspectHTTPBinding(ctx, container, expected, expectedIP)
}

// localProbeAddress accepts only wildcard or loopback bindings. An omitted
// HostIP means IPv4 wildcard for this local probe; it does not infer IPv6
// exposure. It returns a literal loopback address, never a hostname.
func localProbeAddress(p Port) (string, net.IP, bool) {
	if p.Protocol != "tcp" || p.HostPort == 0 || p.ContainerPort == 0 {
		return "", nil, false
	}
	var bindIP net.IP
	if p.HostIP == "" {
		bindIP = net.ParseIP("0.0.0.0")
	} else {
		bindIP = net.ParseIP(p.HostIP)
	}
	if bindIP == nil || !bindIP.IsLoopback() && !bindIP.IsUnspecified() {
		return "", nil, false
	}
	probeIP := bindIP
	if bindIP.IsUnspecified() {
		if bindIP.To4() != nil {
			probeIP = net.ParseIP("127.0.0.1")
		} else {
			probeIP = net.ParseIP("::1")
		}
	}
	return net.JoinHostPort(probeIP.String(), strconv.Itoa(int(p.HostPort))), bindIP, true
}

type httpInspect struct {
	ID    ContainerID `json:"Id"`
	State *struct {
		Running *bool `json:"Running"`
	} `json:"State"`
	NetworkSettings *struct {
		Ports json.RawMessage `json:"Ports"`
	} `json:"NetworkSettings"`
}

type inspectedPortBinding struct {
	HostIP   *string `json:"HostIp"`
	HostPort *string `json:"HostPort"`
}

// inspectHTTPBinding re-observes the whole ID, running state, and actual
// NetworkSettings.Ports, rather than trusting requested HostConfig bindings.
func (c *Client) inspectHTTPBinding(ctx context.Context, container ContainerID, expected Port, expectedIP net.IP) Status {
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
	var result httpInspect
	if !decodeJSON(body, &result) || result.ID != container || result.State == nil || result.State.Running == nil {
		return Unknown
	}
	if !*result.State.Running {
		return NotReady
	}
	if result.NetworkSettings == nil || len(result.NetworkSettings.Ports) == 0 {
		return Unknown
	}
	var ports map[string][]inspectedPortBinding
	if !decodeJSON(result.NetworkSettings.Ports, &ports) {
		return Unknown
	}
	key := strconv.Itoa(int(expected.ContainerPort)) + "/tcp"
	found := false
	for _, binding := range ports[key] {
		if binding.HostIP == nil || binding.HostPort == nil {
			return Unknown
		}
		ip := net.ParseIP(*binding.HostIP)
		port, err := strconv.ParseUint(*binding.HostPort, 10, 16)
		if ip == nil || err != nil || port == 0 {
			return Unknown
		}
		if ip.Equal(expectedIP) && uint16(port) == expected.HostPort {
			found = true
		}
	}
	if !found {
		return NotReady
	}
	return Running
}
