package recoverydocker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func readinessClient(t *testing.T, inspect roundTripFunc, probe roundTripFunc) *Client {
	t.Helper()
	engineTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("Engine request was unbounded")
		}
		switch r.URL.Path {
		case "/_ping":
			return reply(200, "OK"), nil
		case "/version":
			return reply(200, `{"ApiVersion":"1.44","MinAPIVersion":"1.24","Os":"linux"}`), nil
		default:
			if r.Method != "GET" || r.URL.Path != "/v1.44/containers/"+containerHex+"/json" {
				t.Fatal("unexpected Engine operation")
			}
			return inspect(r)
		}
	})
	c, status := OpenWithTransports(context.Background(), engineTransport, probe)
	if status != OK || c == nil {
		t.Fatalf("handshake: %s", status)
	}
	return c
}

func httpInspection(id string, running bool, key, hostIP, hostPort string) string {
	return fmt.Sprintf(`{"Id":%q,"State":{"Running":%t},"NetworkSettings":{"Ports":{%q:[{"HostIp":%q,"HostPort":%q}]}}}`, id, running, key, hostIP, hostPort)
}

func TestProbeContainerHTTPRequiresObservedOwnedBinding(t *testing.T) {
	base := Port{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}
	good := httpInspection(containerHex, true, "3001/tcp", "0.0.0.0", "3001")
	goodLoopback := httpInspection(containerHex, true, "3001/tcp", "127.0.0.1", "3001")
	goodV6 := httpInspection(containerHex, true, "3001/tcp", "::", "3001")
	cases := []struct {
		name                string
		port                Port
		first, second       string
		httpCode            int
		probeError          bool
		want                Status
		inspections, probes int
		address             string
	}{
		{"implicit IPv4 wildcard", base, good, good, 200, false, Running, 2, 1, "127.0.0.1:3001"},
		{"loopback redirect", Port{HostIP: "127.0.0.1", HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}, goodLoopback, goodLoopback, 302, false, Running, 2, 1, "127.0.0.1:3001"},
		{"IPv6 wildcard", Port{HostIP: "::", HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}, goodV6, goodV6, 204, false, Running, 2, 1, "[::1]:3001"},
		{"stopped", base, httpInspection(containerHex, false, "3001/tcp", "0.0.0.0", "3001"), "", 200, false, NotReady, 1, 0, ""},
		{"other container port", base, httpInspection(containerHex, true, "8080/tcp", "0.0.0.0", "3001"), "", 200, false, NotReady, 1, 0, ""},
		{"other host port", base, httpInspection(containerHex, true, "3001/tcp", "0.0.0.0", "3002"), "", 200, false, NotReady, 1, 0, ""},
		{"nonlocal published address", base, httpInspection(containerHex, true, "3001/tcp", "192.0.2.1", "3001"), "", 200, false, NotReady, 1, 0, ""},
		{"wildcard not loopback policy", Port{HostIP: "127.0.0.1", HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}, good, "", 200, false, NotReady, 1, 0, ""},
		{"foreign ID", base, httpInspection(otherContainerHex, true, "3001/tcp", "0.0.0.0", "3001"), "", 200, false, Unknown, 1, 0, ""},
		{"missing port evidence", base, `{"Id":"` + containerHex + `","State":{"Running":true},"NetworkSettings":{}}`, "", 200, false, Unknown, 1, 0, ""},
		{"malformed binding", base, httpInspection(containerHex, true, "3001/tcp", "0.0.0.0", "bad"), "", 200, false, Unknown, 1, 0, ""},
		{"HTTP not ready", base, good, "", 503, false, NotReady, 1, 1, "127.0.0.1:3001"},
		{"connection unavailable", base, good, "", 0, true, Unavailable, 1, 1, "127.0.0.1:3001"},
		{"binding changed", base, good, httpInspection(containerHex, true, "3001/tcp", "0.0.0.0", "3002"), 200, false, NotReady, 2, 1, "127.0.0.1:3001"},
		{"ID changed", base, good, httpInspection(otherContainerHex, true, "3001/tcp", "0.0.0.0", "3001"), 200, false, Unknown, 2, 1, "127.0.0.1:3001"},
		{"stopped after probe", base, good, httpInspection(containerHex, false, "3001/tcp", "0.0.0.0", "3001"), 200, false, NotReady, 2, 1, "127.0.0.1:3001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inspections, probes := 0, 0
			c := readinessClient(t, func(r *http.Request) (*http.Response, error) {
				inspections++
				if inspections == 1 {
					return reply(200, tc.first), nil
				}
				if inspections == 2 {
					return reply(200, tc.second), nil
				}
				t.Fatal("unexpected repeated inspection")
				return nil, nil
			}, func(r *http.Request) (*http.Response, error) {
				probes++
				if probes != 1 || r.Method != "GET" || r.URL.Scheme != "http" || r.URL.Host != tc.address || r.URL.Path != "/" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
					t.Fatal("unexpected local HTTP request or redirect")
				}
				if _, ok := r.Context().Deadline(); !ok {
					t.Fatal("probe has no deadline")
				}
				if tc.probeError {
					return nil, errors.New("private network error")
				}
				resp := reply(tc.httpCode, "private response")
				resp.Request = r
				resp.Header.Set("Location", "http://foreign.invalid/")
				return resp, nil
			})
			got := c.ProbeContainerHTTP(context.Background(), ContainerID(containerHex), tc.port)
			if got != tc.want || inspections != tc.inspections || probes != tc.probes {
				t.Fatalf("status=%s inspections=%d probes=%d", got, inspections, probes)
			}
		})
	}
}

type deadlineResponseBody struct{ ctx context.Context }

func (body deadlineResponseBody) Read([]byte) (int, error) {
	<-body.ctx.Done()
	return 0, body.ctx.Err()
}
func (deadlineResponseBody) Close() error { return nil }

func TestReadOnlyDockerInspectionDistinguishesDeadlineFromFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		inspect func(*Client, context.Context) Status
	}{
		{name: "identity", inspect: func(c *Client, ctx context.Context) Status {
			return c.InspectContainerExpected(ctx, ContainerID(containerHex), ImageID("sha256:"+imageHex), NetworkID(networkHex))
		}},
		{name: "ports", inspect: func(c *Client, ctx context.Context) Status {
			return c.InspectContainerPorts(ctx, ContainerID(containerHex), []Port{})
		}},
		{name: "probe binding", inspect: func(c *Client, ctx context.Context) Status {
			return c.ProbeContainerHTTP(ctx, ContainerID(containerHex), Port{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, failure := range []string{"connection", "request_timeout", "body_timeout"} {
				c := readinessClient(t, func(r *http.Request) (*http.Response, error) {
					switch failure {
					case "request_timeout":
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "body_timeout":
						response := reply(http.StatusOK, "")
						response.Body = deadlineResponseBody{ctx: r.Context()}
						return response, nil
					default:
						return nil, errors.New("connection failed")
					}
				}, func(*http.Request) (*http.Response, error) {
					t.Fatal("application probe without an established identity")
					return nil, nil
				})
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
				got := tc.inspect(c, ctx)
				cancel()
				want := Unknown
				if failure != "connection" {
					want = Unavailable
				}
				if got != want {
					t.Fatalf("failure=%s status=%s want=%s", failure, got, want)
				}
			}
		})
	}
}

func TestProbeRejectsNonlocalOrInvalidInputs(t *testing.T) {
	inspections, probes := 0, 0
	c := readinessClient(t, func(*http.Request) (*http.Response, error) { inspections++; return reply(500, ""), nil }, func(*http.Request) (*http.Response, error) { probes++; return reply(500, ""), nil })
	for _, port := range []Port{
		{HostIP: "192.0.2.1", HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"},
		{HostIP: "localhost", HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"},
		{HostPort: 3001, ContainerPort: 3001, Protocol: "udp"},
		{HostPort: 0, ContainerPort: 3001, Protocol: "tcp"},
	} {
		if got := c.ProbeContainerHTTP(context.Background(), ContainerID(containerHex), port); got != Rejected {
			t.Fatalf("invalid probe: %s", got)
		}
	}
	port := Port{HostPort: 3001, ContainerPort: 3001, Protocol: "tcp"}
	if got := c.ProbeContainerHTTP(context.Background(), ContainerID("display-name"), port); got != Rejected {
		t.Fatalf("invalid ID: %s", got)
	}
	if inspections != 0 || probes != 0 {
		t.Fatalf("invalid inputs reached external boundary")
	}
}

func TestInspectContainerExpectedRequiresImageAndNetwork(t *testing.T) {
	makeInspect := func(id, image, network string, running bool) string {
		return fmt.Sprintf(`{"Id":%q,"Image":%q,"State":{"Running":%t},"NetworkSettings":{"Networks":{"private-name":{"NetworkID":%q}}}}`, id, image, running, network)
	}
	cases := []struct {
		name, response string
		want           Status
	}{
		{"all exact", makeInspect(containerHex, "sha256:"+imageHex, networkHex, true), Running},
		{"stopped", makeInspect(containerHex, "sha256:"+imageHex, "", false), NotRunning},
		{"wrong ID", makeInspect(otherContainerHex, "sha256:"+imageHex, networkHex, true), Unknown},
		{"wrong image", makeInspect(containerHex, "sha256:"+otherContainerHex, networkHex, true), Unknown},
		{"wrong network", makeInspect(containerHex, "sha256:"+imageHex, otherNetworkHex, true), Unknown},
		{"missing state", `{"Id":"` + containerHex + `","Image":"sha256:` + imageHex + `"}`, Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := readinessClient(t, func(*http.Request) (*http.Response, error) { calls++; return reply(200, tc.response), nil }, func(*http.Request) (*http.Response, error) {
				t.Fatal("identity inspection did HTTP probe")
				return nil, nil
			})
			got := c.InspectContainerExpected(context.Background(), ContainerID(containerHex), ImageID("sha256:"+imageHex), NetworkID(networkHex))
			if got != tc.want || calls != 1 {
				t.Fatalf("status=%s calls=%d", got, calls)
			}
		})
	}
}
