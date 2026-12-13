package recoverydocker

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestComposeVacantRejectsExistingResources(t *testing.T) {
	for _, collision := range []string{"project_container", "project_network", "project_volume", "container_name", "network_name", "none"} {
		t.Run(collision, func(t *testing.T) {
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					t.Fatal("vacancy check mutated Docker")
				}
				switch {
				case r.URL.Path == "/v1.44/containers/json":
					if collision == "project_container" {
						return reply(200, `[{"Id":"existing"}]`), nil
					}
					return reply(200, `[]`), nil
				case r.URL.Path == "/v1.44/networks":
					if collision == "project_network" {
						return reply(200, `[{"Id":"existing"}]`), nil
					}
					return reply(200, `[]`), nil
				case r.URL.Path == "/v1.44/volumes":
					if collision == "project_volume" {
						return reply(200, `{"Volumes":[{"Name":"existing"}]}`), nil
					}
					return reply(200, `{"Volumes":null}`), nil
				case strings.HasPrefix(r.URL.Path, "/v1.44/containers/"):
					if collision == "container_name" {
						return reply(200, `{}`), nil
					}
					return reply(404, `{}`), nil
				case strings.HasPrefix(r.URL.Path, "/v1.44/networks/"):
					if collision == "network_name" {
						return reply(200, `{}`), nil
					}
					return reply(404, `{}`), nil
				default:
					t.Fatalf("unexpected endpoint %s", r.URL.Path)
					return nil, nil
				}
			})
			want := Conflict
			if collision == "none" {
				want = OK
			}
			if got := c.ComposeVacant(context.Background(), "xirang-job", []string{"xirang-job-app"}); got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}
