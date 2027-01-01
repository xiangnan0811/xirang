package recoverydocker

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestSplitOverlayEvidence(t *testing.T) {
	network := strings.Repeat("n", 25)
	cid := strings.Repeat("a", 64)
	image := "sha256:" + strings.Repeat("b", 64)
	for _, scenario := range []string{"created", "running", "wrong-network", "extra-network", "replaced", "wrong-mode", "early-start", "publish-all", "dynamic-port", "binding", "created-bridge", "created-overlay-primary", "missing-runtime-port", "extra-runtime-port", "wildcard-expansion"} {
		t.Run(scenario, func(t *testing.T) {
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" {
					t.Fatal("mutation during observation")
				}
				labels := `{"com.docker.compose.project":"testapp","com.docker.compose.service":"app"}`
				switch r.URL.Path {
				case "/v1.44/containers/json":
					return reply(200, `[{"Id":"`+cid+`","Labels":`+labels+`}]`), nil
				case "/v1.44/networks/testapp_default":
					return reply(200, `{"Id":"`+strings.Repeat("c", 64)+`","Name":"testapp_default","Scope":"local","Driver":"bridge","Internal":false,"Labels":{"com.docker.compose.project":"testapp","com.docker.compose.network":"default"},"Containers":{"`+cid+`":{}}}`), nil
				case "/v1.44/networks/" + network:
					actual := network
					if scenario == "replaced" {
						actual = strings.Repeat("z", 25)
					}
					return reply(200, `{"Id":"`+actual+`","Name":"existing"}`), nil
				case "/v1.44/containers/" + cid + "/json":
					state := `{"Status":"running","Running":true}`
					endpoint := network
					mode := "existing"
					extra := ""
					published := ""
					runtimePorts := `{"8080/tcp":null}`
					switch scenario {
					case "publish-all":
						published = `,"PublishAllPorts":true`
					case "dynamic-port":
						published = `,"PortBindings":{"8080/tcp":[{"HostIp":"","HostPort":""}]}`
					case "created-bridge", "created-overlay-primary":
						state = `{"Status":"created","Running":false}`
						endpoint = ""
						if scenario == "created-bridge" {
							mode = "testapp_default"
						}
						extra = `,"testapp_default":{"NetworkID":""}`
						published = `,"PortBindings":{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"9080"}]}`
					case "binding", "missing-runtime-port", "extra-runtime-port", "wildcard-expansion":
						mode = "testapp_default"
						extra = `,"testapp_default":{"NetworkID":"` + strings.Repeat("c", 64) + `"}`
						if scenario != "extra-runtime-port" {
							published = `,"PortBindings":{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"9080"}]}`
						}
						if scenario != "missing-runtime-port" {
							runtimePorts = `{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"9080"}]}`
						}
						if scenario == "wildcard-expansion" {
							runtimePorts = `{"8080/tcp":[{"HostIp":"0.0.0.0","HostPort":"9080"}]}`
						}
					case "created":
						state = `{"Status":"created","Running":false}`
						endpoint = ""
					case "extra-network":
						extra = `,"public":{"NetworkID":"other"}`
					case "wrong-network":
						endpoint = "other"
					case "wrong-mode":
						mode = "host"
					}
					return reply(200, fmt.Sprintf(`{"Id":%q,"Name":"/test-app","Image":%q,"State":%s,"HostConfig":{"NetworkMode":%q%s},"Config":{"Labels":%s},"NetworkSettings":{"Ports":%s,"Networks":{"existing":{"NetworkID":%q}%s}}}`, cid, image, state, mode, published, labels, runtimePorts, endpoint, extra)), nil
				default:
					t.Fatalf("unexpected path %s", r.URL.Path)
					return nil, nil
				}
			})
			items, status := c.OverlayEvidence(t.Context(), "testapp", []string{"app"}, []string{"test-app"}, "existing", network, strings.HasPrefix(scenario, "created") || scenario == "early-start")
			if scenario == "binding" || scenario == "created-bridge" {
				if status != OK || len(items) != 1 || string(items[0].BridgeID) != strings.Repeat("c", 64) || len(items[0].Ports) != 1 || items[0].Ports[0] != (Port{HostIP: "127.0.0.1", HostPort: 9080, ContainerPort: 8080, Protocol: "tcp"}) {
					t.Fatal("lost actual Docker binding")
				}
			} else if scenario == "created" || scenario == "running" {
				if status != OK || len(items) != 1 || string(items[0].NetworkID) != network || *items[0].Started != (scenario == "running") {
					t.Fatal("missing verified endpoint")
				}
			} else if status == OK || items != nil {
				t.Fatal("adopted a different endpoint")
			}
		})
	}
}
