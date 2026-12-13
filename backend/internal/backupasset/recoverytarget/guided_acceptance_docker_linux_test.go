//go:build linux

package recoverytarget

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xirang/backend/internal/backupasset/recoverydocker"
)

// This opt-in test uses the helper's fixed local Docker socket. Run only on an
// isolated daemon with the image preloaded. A fresh bridge carries the test
// container. Only returned full IDs are removed.
func TestGuidedAcceptanceDockerEngine(t *testing.T) {
	if os.Getenv("XIRANG_GUIDED_ACCEPTANCE_DOCKER") != "1" {
		t.Skip("set XIRANG_GUIDED_ACCEPTANCE_DOCKER=1 on an isolated local Docker daemon")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}, DisableKeepAlives: true}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	t.Cleanup(transport.CloseIdleConnections)
	resp, err := client.Get("http://docker/v1.44/images/louislam/uptime-kuma:1.23.17/json")
	if err != nil {
		t.Fatalf("inspect local image: %v", err)
	}
	var image struct {
		ID string `json:"Id"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&image)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil || len(image.ID) != 71 || image.ID[:7] != "sha256:" || !lowerHex(image.ID[7:], 64) {
		t.Fatalf("local Kuma image unavailable or invalid: HTTP %d, %v", resp.StatusCode, decodeErr)
	}
	cleanup := func(kind, id string) {
		if !lowerHex(id, 64) {
			t.Errorf("refusing cleanup of invalid %s ID", kind)
			return
		}
		url := "http://docker/v1.44/" + kind + "/" + id
		if kind == "containers" {
			url += "?force=1&v=1"
		}
		req, err := http.NewRequest(http.MethodDelete, url, nil)
		if err != nil {
			t.Errorf("cleanup %s %s: %v", kind, id, err)
			return
		}
		response, err := client.Do(req)
		if err != nil {
			t.Errorf("cleanup %s %s: %v", kind, id, err)
			return
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusNotFound {
			t.Errorf("cleanup %s %s: HTTP %d", kind, id, response.StatusCode)
		}
	}
	for _, conflict := range []bool{false, true} {
		name := "ready"
		if conflict {
			name = "occupied_port_preserves_delivery"
		}
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := listener.Addr().(*net.TCPAddr).Port
			defer func() { _ = listener.Close() }()
			if !conflict {
				if err := listener.Close(); err != nil {
					t.Fatal(err)
				}
			}
			f := newUnpreparedFixture(t)
			var random [16]byte
			if _, err := rand.Read(random[:]); err != nil {
				t.Fatal(err)
			}
			jobID := hex.EncodeToString(random[:])
			newJobDir := filepath.Join(f.root, "jobs", jobID)
			if err := os.Rename(f.jobDir, newJobDir); err != nil {
				t.Fatal(err)
			}
			f.jobDir, f.payload, f.inspect.JobID = newJobDir, filepath.Join(newJobDir, "payload"), jobID
			request := f.prepareRequest(t)
			prepared := Execute(request)
			if prepared.Outcome != Prepared || prepared.PayloadIdentity == nil {
				t.Fatalf("prepare: %+v", prepared)
			}
			if err := os.Mkdir(filepath.Join(f.payload, "data"), 0o700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf("services:\n  app:\n    image: louislam/uptime-kuma:1.23.17\n    environment:\n      UPTIME_KUMA_DISABLE_VERSION_CHECK: \"true\"\n    ports:\n      - \"127.0.0.1:%d:3001\"\n    volumes:\n      - \"./data:/app/data\"\n", port)
			items := []Item{{Path: "", Type: "directory"}, {Path: "data", Type: "directory"}}
			add := func(name string, block []byte, repeats int) string {
				file, err := os.OpenFile(filepath.Join(f.payload, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				hash := sha256.New()
				writer := io.MultiWriter(file, hash)
				for range repeats {
					if _, err := writer.Write(block); err != nil {
						_ = file.Close()
						t.Fatal(err)
					}
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				digest := hex.EncodeToString(hash.Sum(nil))
				items = append(items, Item{Path: name, Type: "regular", Size: uint64(len(block) * repeats), SHA256: digest})
				return digest
			}
			manifestDigest := add("docker-compose.yml", []byte(manifest), 1)
			for i := range 5 {
				add(fmt.Sprintf("item-%d", i), []byte(fmt.Sprintf("acceptance item %d\n", i)), 1)
			}
			largeDigest := add("large", bytes.Repeat([]byte("0123456789abcdef"), 4096), 1024)
			request.Operation, request.ExpectedPayloadIdentity, request.Items = "publish", prepared.PayloadIdentity, items
			published := Execute(request)
			if published.Outcome != Published || published.PublishedIdentity == nil || published.ItemCount != 9 {
				t.Fatalf("publish: %+v", published)
			}
			destination := filepath.Join(f.parent, "restored")
			checkFiles := func() {
				file, err := os.Open(filepath.Join(destination, "large"))
				if err != nil {
					t.Fatal(err)
				}
				hash := sha256.New()
				count, copyErr := io.Copy(hash, file)
				closeErr := file.Close()
				if copyErr != nil || closeErr != nil || count != 64<<20 || hex.EncodeToString(hash.Sum(nil)) != largeDigest {
					t.Fatalf("delivered large file: bytes=%d read=%v close=%v", count, copyErr, closeErr)
				}
				for i := range 5 {
					data, err := os.ReadFile(filepath.Join(destination, fmt.Sprintf("item-%d", i)))
					if err != nil || string(data) != fmt.Sprintf("acceptance item %d\n", i) {
						t.Fatalf("delivered item %d: %q, %v", i, data, err)
					}
				}
				data, err := os.ReadFile(filepath.Join(destination, "docker-compose.yml"))
				if err != nil || string(data) != manifest {
					t.Fatalf("delivered manifest: %v", err)
				}
			}
			checkFiles()
			request.Operation, request.ExpectedWorkspaceMarkerSHA256, request.ExpectedPayloadIdentity = "launch", "", nil
			request.ExpectedPublishedIdentity = published.PublishedIdentity
			// This dedicated bridge permits Docker to publish the loopback port.
			networkBody, err := json.Marshal(struct {
				Name           string `json:"Name"`
				Driver         string `json:"Driver"`
				CheckDuplicate bool   `json:"CheckDuplicate"`
			}{Name: "xirang-acceptance-" + jobID, Driver: "bridge", CheckDuplicate: true})
			if err != nil {
				t.Fatal(err)
			}
			networkResponse, err := client.Post("http://docker/v1.44/networks/create", "application/json", bytes.NewReader(networkBody))
			if err != nil {
				t.Fatalf("network creation outcome unknown; investigate job %s: %v", jobID, err)
			}
			var network struct {
				ID string `json:"Id"`
			}
			networkErr := json.NewDecoder(io.LimitReader(networkResponse.Body, 1<<20)).Decode(&network)
			_ = networkResponse.Body.Close()
			if networkResponse.StatusCode != http.StatusCreated || networkErr != nil || !lowerHex(network.ID, 64) {
				t.Fatalf("network creation did not return an exact ID; investigate job %s: HTTP %d, %v", jobID, networkResponse.StatusCode, networkErr)
			}
			networkID := network.ID
			t.Cleanup(func() { cleanup("networks", networkID) })
			request.Launch = &LaunchCommand{Action: "create_container", ManifestSHA256: manifestDigest, Service: "app", ImageID: image.ID, NetworkID: networkID}
			created := Execute(request)
			if created.Outcome != Ready || created.Launch == nil || created.Launch.Status != recoverydocker.OK || !lowerHex(created.Launch.ObjectID, 64) {
				t.Fatalf("create container (unknown effects require manual investigation; job %s): %+v", jobID, created)
			}
			containerID := created.Launch.ObjectID
			// Kuma may chown its data directory to root. Once the application
			// container is removed, restore ownership only inside this test's
			// bind mount; -h prevents following links created by the application.
			t.Cleanup(func() {
				if os.Geteuid() == 0 {
					return
				}
				dataDir := filepath.Join(destination, "data")
				body, err := json.Marshal(map[string]any{
					"Image":      image.ID,
					"User":       "0:0",
					"Entrypoint": []string{"/bin/chown"},
					"Cmd":        []string{"-hR", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "/cleanup"},
					"HostConfig": map[string]any{
						"NetworkMode": "none",
						"Mounts":      []map[string]any{{"Type": "bind", "Source": dataDir, "Target": "/cleanup"}},
					},
				})
				if err != nil {
					t.Errorf("prepare data ownership cleanup: %v", err)
					return
				}
				resp, err := client.Post("http://docker/v1.44/containers/create?name=xirang-acceptance-clean-"+jobID, "application/json", bytes.NewReader(body))
				if err != nil {
					t.Errorf("data cleanup container creation outcome unknown for job %s: %v", jobID, err)
					return
				}
				var created struct {
					ID string `json:"Id"`
				}
				decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&created)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusCreated || decodeErr != nil || !lowerHex(created.ID, 64) {
					t.Errorf("data cleanup container has no exact ID for job %s: HTTP %d, %v", jobID, resp.StatusCode, decodeErr)
					return
				}
				defer cleanup("containers", created.ID)
				resp, err = client.Post("http://docker/v1.44/containers/"+created.ID+"/start", "application/json", nil)
				if err != nil {
					t.Errorf("start data cleanup container %s: %v", created.ID, err)
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusNoContent {
					t.Errorf("start data cleanup container %s: HTTP %d", created.ID, resp.StatusCode)
					return
				}
				resp, err = client.Post("http://docker/v1.44/containers/"+created.ID+"/wait?condition=not-running", "application/json", nil)
				if err != nil {
					t.Errorf("wait for data cleanup container %s: %v", created.ID, err)
					return
				}
				var finished struct {
					StatusCode *int `json:"StatusCode"`
				}
				decodeErr = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&finished)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK || decodeErr != nil || finished.StatusCode == nil || *finished.StatusCode != 0 {
					t.Errorf("data cleanup container %s failed: HTTP %d, result %+v, %v", created.ID, resp.StatusCode, finished, decodeErr)
				}
			})
			t.Cleanup(func() { cleanup("containers", containerID) })
			if created.Launch.BindIdentities == nil {
				t.Fatal("create did not return bind identities")
			}
			request.Launch = &LaunchCommand{Action: "start", ManifestSHA256: manifestDigest, Service: "app", ContainerID: containerID, BindIdentities: created.Launch.BindIdentities}
			result := Execute(request)
			if conflict {
				if result.Launch == nil || result.Launch.Status == recoverydocker.Running {
					t.Fatalf("occupied port did not prevent start: %+v", result)
				}
				engine, status := recoverydocker.Open(context.Background())
				if status != recoverydocker.OK || engine.InspectContainer(context.Background(), recoverydocker.ContainerID(containerID)) != recoverydocker.NotRunning {
					t.Fatalf("conflicting container was not observed stopped: %s", status)
				}
				checkFiles()
				return
			}
			if result.Outcome != Ready || result.Launch == nil || result.Launch.Status != recoverydocker.Running {
				t.Fatalf("start: %+v", result)
			}
			request.Launch = &LaunchCommand{Action: "check", ManifestSHA256: manifestDigest, Service: "app", ContainerID: containerID, ImageID: image.ID, NetworkID: networkID}
			deadline := time.Now().Add(2 * time.Minute)
			for {
				result = Execute(request)
				if result.Outcome == Ready && result.Launch != nil && result.Launch.Ready {
					break
				}
				if result.Outcome == Unknown || time.Now().After(deadline) {
					t.Fatalf("Kuma readiness: %+v", result)
				}
				time.Sleep(time.Second)
			}
			checkFiles()
			t.Logf("seven files published and Kuma ready in %s; job=%s", time.Since(started), jobID)
		})
	}
}
