package recoverydocker

import (
	"context"
	"net/http"
	"testing"
)

func TestComposeEvidencePreservesIdentitiesAndObservedState(t *testing.T) {
	const project = "xirang-job"
	for _, tc := range []struct {
		name, state string
		want        *bool
	}{
		{name: "running", state: `,"State":{"Running":true}`, want: new(true)},
		{name: "stopped", state: `,"State":{"Running":false}`, want: new(false)},
		{name: "state missing", state: "", want: nil},
		{name: "running missing", state: `,"State":{}`, want: nil},
		{name: "state null", state: `,"State":null`, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/v1.44/containers/json":
					return reply(200, `[{"Id":"`+containerHex+`","Labels":{"com.docker.compose.project":"`+project+`","com.docker.compose.service":"app"}}]`), nil
				case "/v1.44/networks/" + project + "_default":
					return reply(200, `{"Id":"`+networkHex+`","Name":"`+project+`_default","Labels":{"com.docker.compose.project":"`+project+`"}}`), nil
				case "/v1.44/containers/" + containerHex + "/json":
					return reply(200, `{"Id":"`+containerHex+`","Name":"/xirang-job-app","Image":"sha256:`+imageHex+`"`+tc.state+`,"Config":{"Labels":{"com.docker.compose.project":"`+project+`","com.docker.compose.service":"app"}},"NetworkSettings":{"Networks":{"default":{"NetworkID":"`+networkHex+`"}}}}`), nil
				default:
					t.Fatalf("unexpected request %s", r.URL.Path)
					return nil, nil
				}
			})
			result, status := c.ComposeEvidence(context.Background(), project, []string{"app"}, []string{"xirang-job-app"})
			if status != OK || len(result) != 1 || result[0].ContainerID != ContainerID(containerHex) || result[0].NetworkID != NetworkID(networkHex) || result[0].ImageID != ImageID("sha256:"+imageHex) {
				t.Fatalf("evidence = %+v, %s", result, status)
			}
			if (result[0].Started == nil) != (tc.want == nil) || (tc.want != nil && *result[0].Started != *tc.want) {
				t.Fatalf("observed state = %v, want %v", result[0].Started, tc.want)
			}
		})
	}
}
