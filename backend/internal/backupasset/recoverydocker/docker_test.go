package recoverydocker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

const (
	networkHex        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherNetworkHex   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	containerHex      = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	otherContainerHex = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	imageHex          = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func engine(t *testing.T, next roundTripFunc) *Client {
	t.Helper()
	client, status := OpenWithTransport(context.Background(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("request has no deadline")
		}
		if r.URL.Scheme != "http" || r.URL.Host != "docker.local" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Registry-Auth") != "" {
			t.Fatal("unexpected endpoint or credentials")
		}
		switch r.URL.Path {
		case "/_ping":
			return reply(200, "OK"), nil
		case "/version":
			return reply(200, `{"ApiVersion":"1.45","MinAPIVersion":"1.24","Os":"linux"}`), nil
		case "/v1.44/networks/" + networkHex:
			return reply(200, `{"Id":"`+networkHex+`"}`), nil
		case "/v1.44/networks/" + otherNetworkHex:
			return reply(200, `{"Id":"`+otherNetworkHex+`"}`), nil
		case "/v1.44/images/sha256:" + imageHex + "/json":
			return reply(200, `{"Id":"sha256:`+imageHex+`"}`), nil
		default:
			return next(r)
		}
	}))
	if status != OK || client == nil {
		t.Fatalf("handshake: %s", status)
	}
	return client
}
func spec() ContainerSpec {
	return ContainerSpec{
		Name: "restore-unique-7", Image: ImageID("sha256:" + imageHex), Network: NetworkID(networkHex), Alias: "api",
		ProjectRoot: "/srv/restore/project", Restart: RestartUnlessStopped,
		Environment: []Environment{{Name: "SECRET", Value: `private\value`}},
		Mounts:      []Bind{{Source: "data/config", Kind: BindFile, Target: "/var/config", ReadOnly: true}, {Source: "state", Kind: BindDirectory, Target: "/var/state"}},
		Ports:       []Port{{HostIP: "127.0.0.1", HostPort: 3001, ContainerPort: 80, Protocol: "tcp"}, {HostIP: "0.0.0.0", HostPort: 5300, ContainerPort: 53, Protocol: "udp"}},
	}
}

func TestHandshakeRequiresLinuxAndCompatibleBoundedAPI(t *testing.T) {
	cases := []struct {
		ping, version string
		want          Status
	}{
		{"OK", `{"ApiVersion":"1.44","MinAPIVersion":"1.44","Os":"linux"}`, OK},
		{"no", `{"ApiVersion":"1.44","MinAPIVersion":"1.24","Os":"linux"}`, Unavailable},
		{strings.Repeat("x", 33), `{"ApiVersion":"1.44","MinAPIVersion":"1.24","Os":"linux"}`, Unavailable},
		{"OK", `{"ApiVersion":"1.43","MinAPIVersion":"1.24","Os":"linux"}`, Unavailable},
		{"OK", `{"ApiVersion":"1.50","MinAPIVersion":"1.45","Os":"linux"}`, Unavailable},
		{"OK", `{"ApiVersion":"1.44","MinAPIVersion":"1.24","Os":"windows"}`, Unavailable},
		{"OK", `{"ApiVersion":"1.44","MinAPIVersion":"1.24","Os":"linux"} {}`, Unavailable},
	}
	for i, tc := range cases {
		c, status := OpenWithTransport(context.Background(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/_ping" {
				return reply(200, tc.ping), nil
			}
			return reply(200, tc.version), nil
		}))
		if status != tc.want || (c != nil) != (tc.want == OK) {
			t.Fatalf("case %d: %s", i, status)
		}
	}
}

func TestCreateNetworkAndContainerUseReservedIDsAndTypedMounts(t *testing.T) {
	c := engine(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1.44/networks/create":
			var body struct {
				Name, Driver   string
				CheckDuplicate bool
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Name != "restore-job-7" || body.Driver != "bridge" || !body.CheckDuplicate {
				t.Fatal("invalid bridge request")
			}
			return reply(201, `{"Id":"`+networkHex+`","Warning":"do not expose"}`), nil
		case "/v1.44/containers/create":
			if r.Method != "POST" || r.URL.Query().Get("name") != "restore-unique-7" {
				t.Fatal("name reservation absent")
			}
			var body struct {
				Image        string
				Env          []string
				ExposedPorts map[string]json.RawMessage
				HostConfig   struct {
					NetworkMode string
					Mounts      []struct {
						Type, Source, Target string
						ReadOnly             bool
						BindOptions          struct{ CreateMountpoint, NonRecursive *bool }
					}
					PortBindings map[string][]struct {
						HostIP   string `json:"HostIp"`
						HostPort string
					}
					RestartPolicy struct{ Name string }
				}
				NetworkingConfig struct {
					EndpointsConfig map[string]struct{ Aliases []string }
				}
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Fatal("invalid request JSON")
			}
			if body.Image != "sha256:"+imageHex || body.HostConfig.NetworkMode != networkHex || body.HostConfig.RestartPolicy.Name != "unless-stopped" || len(body.Env) != 1 || body.Env[0] != `SECRET=private\value` {
				t.Fatal("incorrect private config")
			}
			mounts := body.HostConfig.Mounts
			if len(mounts) != 2 || mounts[0].Type != "bind" || mounts[0].Source != "/srv/restore/project/data/config" || mounts[0].Target != "/var/config" || !mounts[0].ReadOnly || mounts[0].BindOptions.CreateMountpoint == nil || *mounts[0].BindOptions.CreateMountpoint || mounts[1].ReadOnly || mounts[1].BindOptions.CreateMountpoint == nil || *mounts[1].BindOptions.CreateMountpoint {
				t.Fatal("bind semantics changed")
			}
			for _, mount := range mounts {
				if mount.BindOptions.NonRecursive == nil || !*mount.BindOptions.NonRecursive {
					t.Fatal("bind must exclude descendant mounts")
				}
			}
			ports := body.HostConfig.PortBindings
			if len(body.ExposedPorts) != 2 || len(ports["80/tcp"]) != 1 || ports["80/tcp"][0].HostIP != "127.0.0.1" || ports["80/tcp"][0].HostPort != "3001" || len(ports["53/udp"]) != 1 || ports["53/udp"][0].HostIP != "0.0.0.0" || ports["53/udp"][0].HostPort != "5300" {
				t.Fatal("port binding semantics changed")
			}
			aliases := body.NetworkingConfig.EndpointsConfig[networkHex].Aliases
			if len(body.NetworkingConfig.EndpointsConfig) != 1 || len(aliases) != 1 || aliases[0] != "api" {
				t.Fatal("wrong network endpoint")
			}
			return reply(201, `{"Id":"`+containerHex+`","Warnings":["do not expose"]}`), nil
		default:
			t.Fatal("unexpected Engine operation")
			return nil, nil
		}
	})
	id, status := c.CreateNetwork(context.Background(), "restore-job-7")
	if id != NetworkID(networkHex) || status != OK {
		t.Fatalf("network receipt: %q %s", id, status)
	}
	container, status := c.CreateContainer(context.Background(), spec())
	if container != ContainerID(containerHex) || status != OK {
		t.Fatalf("container receipt: %q %s", container, status)
	}
}

func TestCreateNeverAdoptsOrReplays(t *testing.T) {
	cases := []struct {
		name           string
		code           int
		body           string
		transportError bool
		want           Status
	}{
		{"conflict", 409, `{"message":"secret"}`, false, Conflict},
		{"rejected", 403, `{"message":"secret"}`, false, Rejected},
		{"server failure", 500, `{"message":"secret"}`, false, Unknown},
		{"lost create response", 0, "", true, Unknown},
		{"missing ID", 201, `{}`, false, Unknown},
		{"short ID", 201, `{"Id":"cccc"}`, false, Unknown},
		{"malformed response", 201, `{"Id":`, false, Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/v1.44/containers/create" {
					t.Fatal("adoption or replay attempted")
				}
				if tc.transportError {
					return nil, errors.New("sensitive transport error")
				}
				return reply(tc.code, tc.body), nil
			})
			id, status := c.CreateContainer(context.Background(), spec())
			if id != "" || status != tc.want || calls != 1 {
				t.Fatalf("receipt=%q status=%s calls=%d", id, status, calls)
			}
		})
	}
}

func TestConnectAndStartOperateOnRetainedIDs(t *testing.T) {
	calls := 0
	c := engine(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1, 3:
			if r.Method != "GET" || r.URL.Path != "/v1.44/containers/"+containerHex+"/json" {
				t.Fatal("wrong preflight ID")
			}
			return reply(200, `{"Id":"`+containerHex+`","State":{"Running":false}}`), nil
		case 2:
			if r.Method != "POST" || r.URL.Path != "/v1.44/networks/"+otherNetworkHex+"/connect" {
				t.Fatal("wrong network")
			}
			var body struct {
				Container      string
				EndpointConfig struct{ Aliases []string }
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Container != containerHex || len(body.EndpointConfig.Aliases) != 1 || body.EndpointConfig.Aliases[0] != "api" {
				t.Fatal("wrong container or alias")
			}
			return reply(200, ""), nil
		case 4:
			if r.Method != "POST" || r.URL.Path != "/v1.44/containers/"+containerHex+"/start" {
				t.Fatal("wrong start ID")
			}
			return reply(204, ""), nil
		case 5:
			if r.Method != "GET" || r.URL.Path != "/v1.44/containers/"+containerHex+"/json" {
				t.Fatal("wrong inspected ID")
			}
			return reply(200, `{"Id":"`+containerHex+`","State":{"Running":true}}`), nil
		default:
			t.Fatal("unexpected operation")
			return nil, nil
		}
	})
	if got := c.Connect(context.Background(), NetworkID(otherNetworkHex), ContainerID(containerHex), "api"); got != OK {
		t.Fatalf("connect: %s", got)
	}
	if got := c.Start(context.Background(), ContainerID(containerHex)); got != Running {
		t.Fatalf("start: %s", got)
	}
	if got := c.Connect(context.Background(), NetworkID("job-network"), ContainerID(containerHex), "api"); got != Rejected {
		t.Fatalf("network name accepted: %s", got)
	}
	if got := c.Start(context.Background(), ContainerID("display-name")); got != Rejected {
		t.Fatalf("container name accepted: %s", got)
	}
	if calls != 5 {
		t.Fatalf("extra Engine requests: %d", calls)
	}
}

func TestStartRequiresMatchingVerifiedRunningState(t *testing.T) {
	cases := []struct {
		name, inspect string
		code          int
		want          Status
	}{
		{"running", `{"Id":"` + containerHex + `","State":{"Running":true}}`, 200, Running},
		{"exited", `{"Id":"` + containerHex + `","State":{"Running":false}}`, 200, NotRunning},
		{"wrong ID", `{"Id":"` + otherContainerHex + `","State":{"Running":true}}`, 200, Unknown},
		{"missing state", `{"Id":"` + containerHex + `","State":{}}`, 200, Unknown},
		{"inspect rejected", `{}`, 404, Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return reply(200, `{"Id":"`+containerHex+`","State":{"Running":false}}`), nil
				}
				if calls == 2 {
					return reply(204, ""), nil
				}
				return reply(tc.code, tc.inspect), nil
			})
			if got := c.Start(context.Background(), ContainerID(containerHex)); got != tc.want || calls != 3 {
				t.Fatalf("status=%s calls=%d", got, calls)
			}
		})
	}
}

func TestResolveImagePullsOnlyExactDefaultTagAndReturnsID(t *testing.T) {
	calls := 0
	c := engine(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1, 3:
			if r.Method != "GET" || r.URL.EscapedPath() != "/v1.44/images/example%2Fapp/json" {
				t.Fatal("wrong image inspect reference")
			}
			if calls == 1 {
				return reply(404, ""), nil
			}
			return reply(200, `{"Id":"sha256:`+imageHex+`"}`), nil
		case 2:
			if r.Method != "POST" || r.URL.Path != "/v1.44/images/create" || r.URL.Query().Get("fromImage") != "example/app:latest" {
				t.Fatal("pull did not use exact default tag")
			}
			return reply(200, "{\"status\":\"Pulling\"}\n{\"status\":\"Done\"}\n"), nil
		default:
			t.Fatal("unexpected image operation")
			return nil, nil
		}
	})
	id, status := c.ResolveImage(context.Background(), "example/app")
	if status != OK || id != ImageID("sha256:"+imageHex) || calls != 3 {
		t.Fatalf("image receipt=%q status=%s calls=%d", id, status, calls)
	}
}

func TestResolveImageDoesNotAcceptFailedOrTruncatedPull(t *testing.T) {
	for _, stream := range []string{
		`{"errorDetail":{"message":"secret"},"error":"secret"}`,
		`{"status":"pulling"}` + "\n" + `{"status":`,
		"",
		strings.Repeat(" ", maxPullResponse+1),
	} {
		calls := 0
		c := engine(t, func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return reply(404, ""), nil
			}
			if calls != 2 {
				t.Fatal("failed pull was inspected or retried")
			}
			return reply(200, stream), nil
		})
		id, status := c.ResolveImage(context.Background(), "example/app:1")
		if id != "" || status != Unavailable || calls != 2 {
			t.Fatalf("image status=%s calls=%d", status, calls)
		}
	}
}

func TestInvalidLocalInputsNeverReachEngine(t *testing.T) {
	c := engine(t, func(*http.Request) (*http.Response, error) { t.Fatal("invalid input reached Engine"); return nil, nil })
	bad := spec()
	bad.Mounts[0].Source = "../outside"
	if _, status := c.CreateContainer(context.Background(), bad); status != Rejected {
		t.Fatalf("mount: %s", status)
	}
	bad = spec()
	bad.Mounts[0].Kind = "symlink"
	if _, status := c.CreateContainer(context.Background(), bad); status != Rejected {
		t.Fatalf("mount kind: %s", status)
	}
	bad = spec()
	bad.Image = ImageID("example:latest")
	if _, status := c.CreateContainer(context.Background(), bad); status != Rejected {
		t.Fatalf("image tag: %s", status)
	}
	bad = spec()
	bad.Ports[0].HostIP = "not-an-address"
	if _, status := c.CreateContainer(context.Background(), bad); status != Rejected {
		t.Fatalf("host IP: %s", status)
	}
	if _, status := c.ResolveImage(context.Background(), "https://registry/image"); status != Rejected {
		t.Fatalf("image URL: %s", status)
	}
}

func TestMutationsRefuseEngineNameFallback(t *testing.T) {
	for _, operation := range []string{"network", "image", "start", "connect"} {
		t.Run(operation, func(t *testing.T) {
			posts := 0
			c, status := OpenWithTransport(context.Background(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == "POST" {
					posts++
					return reply(500, ""), nil
				}
				switch r.URL.Path {
				case "/_ping":
					return reply(200, "OK"), nil
				case "/version":
					return reply(200, `{"ApiVersion":"1.44","MinAPIVersion":"1.24","Os":"linux"}`), nil
				case "/v1.44/networks/" + networkHex:
					if operation == "network" {
						return reply(200, `{"Id":"`+otherNetworkHex+`"}`), nil
					}
					return reply(200, `{"Id":"`+networkHex+`"}`), nil
				case "/v1.44/images/sha256:" + imageHex + "/json":
					return reply(200, `{"Id":"sha256:`+otherContainerHex+`"}`), nil
				case "/v1.44/containers/" + containerHex + "/json":
					return reply(200, `{"Id":"`+otherContainerHex+`","State":{"Running":false}}`), nil
				default:
					t.Fatal("unexpected preflight")
					return nil, nil
				}
			}))
			if status != OK {
				t.Fatalf("handshake: %s", status)
			}
			var got Status
			switch operation {
			case "network", "image":
				_, got = c.CreateContainer(context.Background(), spec())
			case "start":
				got = c.Start(context.Background(), ContainerID(containerHex))
			case "connect":
				got = c.Connect(context.Background(), NetworkID(networkHex), ContainerID(containerHex), "api")
			}
			if got != Unknown || posts != 0 {
				t.Fatalf("fallback status=%s mutations=%d", got, posts)
			}
		})
	}
}

func TestLostStartResponseIsNotReplayed(t *testing.T) {
	calls := 0
	c := engine(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 && r.Method == "GET" {
			return reply(200, `{"Id":"`+containerHex+`","State":{"Running":false}}`), nil
		}
		if calls == 2 && r.Method == "POST" {
			return nil, errors.New("sensitive lost response")
		}
		t.Fatal("lost start was replayed or inspected")
		return nil, nil
	})
	if got := c.Start(context.Background(), ContainerID(containerHex)); got != Unknown || calls != 2 {
		t.Fatalf("status=%s calls=%d", got, calls)
	}
}

func TestNetworkCreateDoesNotAdoptAfterFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		lost bool
		want Status
	}{
		{"conflict", 409, false, Conflict},
		{"lost response", 0, true, Unknown},
		{"malformed success", 201, false, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/v1.44/networks/create" {
					t.Fatal("network adoption or replay attempted")
				}
				if tc.lost {
					return nil, errors.New("sensitive lost response")
				}
				return reply(tc.code, `{}`), nil
			})
			id, got := c.CreateNetwork(context.Background(), "restore-job-7")
			if id != "" || got != tc.want || calls != 1 {
				t.Fatalf("network receipt=%q status=%s calls=%d", id, got, calls)
			}
		})
	}
}

func TestResolveImageUsesAlreadyPresentImmutableID(t *testing.T) {
	calls := 0
	c := engine(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.EscapedPath() != "/v1.44/images/registry.example%2Fapp:1/json" {
			t.Fatal("existing image was pulled or wrong reference used")
		}
		return reply(200, `{"Id":"sha256:`+imageHex+`"}`), nil
	})
	id, got := c.ResolveImage(context.Background(), "registry.example/app:1")
	if got != OK || id != ImageID("sha256:"+imageHex) || calls != 1 {
		t.Fatalf("image receipt=%q status=%s calls=%d", id, got, calls)
	}
}

func TestConnectMalformedSuccessIsUnknown(t *testing.T) {
	calls := 0
	c := engine(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 && r.Method == "GET" {
			return reply(200, `{"Id":"`+containerHex+`","State":{"Running":false}}`), nil
		}
		if calls == 2 && r.Method == "POST" {
			return reply(200, `{"unexpected":true}`), nil
		}
		t.Fatal("connect unexpectedly replayed")
		return nil, nil
	})
	if got := c.Connect(context.Background(), NetworkID(networkHex), ContainerID(containerHex), "api"); got != Unknown || calls != 2 {
		t.Fatalf("status=%s calls=%d", got, calls)
	}
}
