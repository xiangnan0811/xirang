package recoverydocker

import (
	"context"
	"net/http"
	"testing"
)

func TestInspectContainerPortsRequiresRecordedBindings(t *testing.T) {
	for _, test := range []struct {
		name, ports string
		expected    []Port
		want        Status
	}{
		{"matching", `{"3001/tcp":[{"HostIp":"127.0.0.1","HostPort":"3100"}]}`, []Port{{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}}, Running},
		{"changed port", `{"3001/tcp":[{"HostIp":"127.0.0.1","HostPort":"3101"}]}`, []Port{{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}}, Unknown},
		{"extra port", `{"3001/tcp":[{"HostIp":"127.0.0.1","HostPort":"3100"}],"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"}]}`, []Port{{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}}, Unknown},
		{"empty", `{}`, []Port{}, Running},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := engine(t, func(r *http.Request) (*http.Response, error) {
				return reply(http.StatusOK, `{"Id":"`+containerHex+`","State":{"Running":true},"NetworkSettings":{"Ports":`+test.ports+`}}`), nil
			})
			if got := c.InspectContainerPorts(context.Background(), ContainerID(containerHex), test.expected); got != test.want {
				t.Fatalf("got %s, want %s", got, test.want)
			}
		})
	}
}
