package recoverydocker

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestComposeBridgeEvidence(t *testing.T) {
	overlay, bridge, container, image := strings.Repeat("n", 25), strings.Repeat("c", 64), strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	for _, test := range []string{"verified", "foreign-member", "wrong-owner", "different-id", "internal", "not-bridge", "only-overlay", "wrong-bridge", "third-endpoint"} {
		t.Run(test, func(t *testing.T) {
			client := engine(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" {
					t.Fatal("recheck attempted mutation")
				}
				switch r.URL.Path {
				case "/v1.44/networks/test_default":
					project, driver := "test", "bridge"
					if test == "wrong-owner" {
						project = "foreign"
					}
					if test == "not-bridge" {
						driver = "macvlan"
					}
					return reply(200, fmt.Sprintf(`{"Id":%q,"Name":"test_default","Scope":"local","Driver":%q,"Internal":%t,"Labels":{"com.docker.compose.project":%q,"com.docker.compose.network":"default"},"Containers":{%q:{}}}`, bridge, driver, test == "internal", project, container)), nil
				case "/v1.44/containers/json":
					extra := ""
					if test == "foreign-member" {
						extra = `,{"Id":"unknown"}`
					}
					return reply(200, `[{"Id":"`+container+`"}`+extra+`]`), nil
				case "/v1.44/containers/" + container + "/json":
					actual := bridge
					if test == "wrong-bridge" {
						actual = strings.Repeat("d", 64)
					}
					additional := `,"test_default":{"NetworkID":"` + actual + `"}`
					if test == "only-overlay" {
						additional = ""
					}
					if test == "third-endpoint" {
						additional += `,"other":{"NetworkID":"extra"}`
					}
					return reply(200, fmt.Sprintf(`{"Id":%q,"Image":%q,"State":{"Running":true},"NetworkSettings":{"Networks":{"pg":{"NetworkID":%q}%s}}}`, container, image, overlay, additional)), nil
				}
				t.Fatalf("unexpected request %s", r.URL.Path)
				return nil, nil
			})
			endpoint := bridge
			if test == "different-id" {
				endpoint = strings.Repeat("e", 64)
			}
			ctx, cancel := context.WithTimeout(t.Context(), requestBudget)
			defer cancel()
			_, ok := client.projectBridge(ctx, "test", map[string]NetworkID{container: NetworkID(endpoint)}, false)
			if ok != (test == "verified" || test == "only-overlay" || test == "wrong-bridge" || test == "third-endpoint") {
				t.Fatal("wrong bridge ownership verdict")
			}
			status := client.InspectBridgedApplication(t.Context(), ContainerID(container), ImageID(image), NetworkID(overlay), NetworkID(bridge))
			if (status == Running) != (test != "only-overlay" && test != "wrong-bridge" && test != "third-endpoint") {
				t.Fatal("unexpected bridge identity check")
			}
		})
	}
}

func TestComposeImageRecheckDoesNotPull(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	for _, code := range []int{200, 404, 503} {
		client := engine(t, func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.Path != "/v1.44/images/"+id+"/json" {
				t.Fatal("unexpected image mutation")
			}
			return reply(code, `{"Id":"`+id+`"}`), nil
		})
		if client.HasImage(t.Context(), ImageID(id)) != (code == 200) {
			t.Fatal("wrong cache evidence")
		}
	}
}
