//go:build linux

package recoverytarget

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"xirang/backend/internal/backupasset/recoverydocker"
)

const launchManifest = `services:
  app:
    image: louislam/uptime-kuma:1
    environment:
      TOKEN: a-private-value
    ports:
      - "127.0.0.1:3100:3001"
    volumes:
      - "./data:/app/data"
`

var (
	launchImageID     = "sha256:" + strings.Repeat("a", 64)
	launchNetworkID   = strings.Repeat("b", 64)
	launchContainerID = strings.Repeat("c", 64)
)

type launchFake struct {
	calls         []string
	image         string
	networkName   string
	containerSpec recoverydocker.ContainerSpec
	container     recoverydocker.ContainerID
	checkImage    recoverydocker.ImageID
	checkNetwork  recoverydocker.NetworkID
	probePort     recoverydocker.Port
	inspect       []recoverydocker.Status
	probe         recoverydocker.Status
	open          func()
}

func (f *launchFake) ResolveImage(_ context.Context, image string) (recoverydocker.ImageID, recoverydocker.Status) {
	f.calls = append(f.calls, "resolve")
	f.image = image
	return recoverydocker.ImageID(launchImageID), recoverydocker.OK
}
func (f *launchFake) CreateNetwork(_ context.Context, name string) (recoverydocker.NetworkID, recoverydocker.Status) {
	f.calls = append(f.calls, "network")
	f.networkName = name
	return recoverydocker.NetworkID(launchNetworkID), recoverydocker.OK
}
func (f *launchFake) CreateContainer(_ context.Context, spec recoverydocker.ContainerSpec) (recoverydocker.ContainerID, recoverydocker.Status) {
	f.calls = append(f.calls, "create")
	f.containerSpec = spec
	return recoverydocker.ContainerID(launchContainerID), recoverydocker.OK
}
func (f *launchFake) Start(_ context.Context, id recoverydocker.ContainerID) recoverydocker.Status {
	f.calls = append(f.calls, "start")
	f.container = id
	return recoverydocker.Running
}
func (f *launchFake) InspectContainerExpected(_ context.Context, id recoverydocker.ContainerID, image recoverydocker.ImageID, network recoverydocker.NetworkID) recoverydocker.Status {
	f.calls = append(f.calls, "inspect")
	f.container, f.checkImage, f.checkNetwork = id, image, network
	if len(f.inspect) == 0 {
		return recoverydocker.Running
	}
	status := f.inspect[0]
	f.inspect = f.inspect[1:]
	return status
}
func (f *launchFake) ProbeContainerHTTP(_ context.Context, id recoverydocker.ContainerID, port recoverydocker.Port) recoverydocker.Status {
	f.calls = append(f.calls, "probe")
	f.container, f.probePort = id, port
	return f.probe
}
func (f *launchFake) execute(req Request) Response {
	return execute(req, operations{openEngine: func() (launchEngine, recoverydocker.Status) {
		if f.open != nil {
			f.open()
		}
		return f, recoverydocker.OK
	}})
}

func launchFixture(t *testing.T, nested bool) (Request, string) {
	t.Helper()
	root := t.TempDir()
	parent := filepath.Join(root, "destination")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	inspect := Request{Version: SchemaVersion, Operation: "inspect", JobID: job, Root: root, Parent: "destination", Name: "restored"}
	seen := Execute(inspect)
	if seen.Outcome != Ready || seen.Identity == nil {
		t.Fatalf("inspect: %+v", seen)
	}
	published := filepath.Join(parent, "restored")
	project := published
	items := []Item{{Path: "", Type: "directory"}}
	if nested {
		project = filepath.Join(published, "files")
		items = append(items, Item{Path: "files", Type: "directory"})
	}
	if err := os.MkdirAll(filepath.Join(project, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "docker-compose.yml"), []byte(launchManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "data", "live"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	prefix := ""
	if nested {
		prefix = "files/"
	}
	manifestHash := sha256.Sum256([]byte(launchManifest))
	dataHash := sha256.Sum256([]byte("original"))
	items = append(items,
		Item{Path: prefix + "docker-compose.yml", Type: "regular", Size: uint64(len(launchManifest)), SHA256: hex.EncodeToString(manifestHash[:])},
		Item{Path: prefix + "data", Type: "directory"},
		Item{Path: prefix + "data/live", Type: "regular", Size: 8, SHA256: hex.EncodeToString(dataHash[:])},
	)
	fd, err := openRoot(published)
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity(fd)
	_ = unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	req := inspect
	requestHash := hex.EncodeToString(manifestHash[:])
	req.Operation, req.Expected, req.ExpectedPublishedIdentity, req.Items = "launch", seen.Identity, &id, items
	req.Launch = &LaunchCommand{Action: "create_container", ManifestSHA256: requestHash, Service: "app", ImageID: launchImageID, NetworkID: launchNetworkID}
	return req, project
}

func TestLaunchOneEffectAndNestedProject(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "nested"}[nested], func(t *testing.T) {
			req, project := launchFixture(t, nested)
			// Application data is mutable after publication; only the source's
			// type and identity, not its contents, authorize the bind.
			if err := os.WriteFile(filepath.Join(project, "data", "live"), []byte("updated by app"), 0o600); err != nil {
				t.Fatal(err)
			}
			f := &launchFake{}
			res := f.execute(req)
			if res.Outcome != Ready || res.Launch == nil || res.Launch.Status != recoverydocker.OK || res.Launch.ObjectID != launchContainerID || res.Launch.Ready {
				t.Fatalf("create result: %+v", res)
			}
			if !reflect.DeepEqual(f.calls, []string{"create"}) {
				t.Fatalf("effects: %v", f.calls)
			}
			s := f.containerSpec
			if s.Name != "xirang-"+job+"-"+hashText("app") || s.Image != recoverydocker.ImageID(launchImageID) || s.Network != recoverydocker.NetworkID(launchNetworkID) || s.Alias != "app" || s.ProjectRoot != project {
				t.Fatal("container was not bound to the recorded IDs and pinned project")
			}
			if !reflect.DeepEqual(s.Mounts, []recoverydocker.Bind{{Source: "data", Kind: recoverydocker.BindDirectory, Target: "/app/data"}}) ||
				!reflect.DeepEqual(s.Environment, []recoverydocker.Environment{{Name: "TOKEN", Value: "a-private-value"}}) {
				t.Fatal("private manifest settings were not mapped correctly")
			}
			encoded, err := json.Marshal(res)
			if err != nil || bytes.Contains(encoded, []byte("a-private-value")) {
				t.Fatal("response disclosed private manifest settings")
			}
			if res.Launch.ServiceMetadata == nil || res.Launch.ServiceMetadata.Image != "louislam/uptime-kuma:1" || len(res.Launch.ServiceMetadata.Mounts) != 1 || res.Launch.ServiceMetadata.Mounts[0].Source != "data" {
				t.Fatal("response did not retain authenticated service metadata")
			}
		})
	}
}

func hashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestLaunchActionsAndReadiness(t *testing.T) {
	req, _ := launchFixture(t, false)
	cmd := req.Launch
	f := &launchFake{probe: recoverydocker.Running}
	cmd.Action, cmd.Service, cmd.ImageID, cmd.NetworkID = "describe", "", "", ""
	result := f.execute(req)
	if result.Outcome != Ready || result.Launch == nil || result.Launch.Status != recoverydocker.OK || !reflect.DeepEqual(result.Launch.Services, []string{"app"}) || len(f.calls) != 0 {
		t.Fatalf("describe result: %+v", result)
	}
	cmd.Action, cmd.Service, cmd.ImageID, cmd.NetworkID = "create_network", "", "", ""
	result = f.execute(req)
	if result.Launch == nil || result.Launch.ObjectID != launchNetworkID || f.networkName != "xirang-"+job || !reflect.DeepEqual(f.calls, []string{"network"}) {
		t.Fatalf("network result: %+v", result)
	}
	f.calls = nil
	cmd.Action, cmd.Service = "resolve_image", "app"
	result = f.execute(req)
	if result.Launch == nil || result.Launch.ObjectID != launchImageID || f.image != "louislam/uptime-kuma:1" || !reflect.DeepEqual(f.calls, []string{"resolve"}) {
		t.Fatalf("image result: %+v", result)
	}
	f.calls = nil
	cmd.Action, cmd.ImageID, cmd.NetworkID = "create_container", launchImageID, launchNetworkID
	created := f.execute(req)
	if created.Launch == nil || created.Launch.BindIdentities == nil {
		t.Fatalf("missing bind receipt: %+v", created)
	}
	cmd.BindIdentities = created.Launch.BindIdentities
	cmd.ImageID, cmd.NetworkID = "", ""
	f.calls = nil
	cmd.Action, cmd.ContainerID = "start", launchContainerID
	result = f.execute(req)
	if result.Launch == nil || result.Launch.ObjectID != launchContainerID || result.Launch.Ready || f.container != recoverydocker.ContainerID(launchContainerID) || !reflect.DeepEqual(f.calls, []string{"start"}) {
		t.Fatalf("start result: %+v", result)
	}
	f.calls = nil
	cmd.BindIdentities = nil
	cmd.Action, cmd.ImageID, cmd.NetworkID = "check", launchImageID, launchNetworkID
	result = f.execute(req)
	if result.Launch == nil || !result.Launch.Ready || result.Launch.ObjectID != launchContainerID ||
		f.container != recoverydocker.ContainerID(launchContainerID) || f.checkImage != recoverydocker.ImageID(launchImageID) || f.checkNetwork != recoverydocker.NetworkID(launchNetworkID) ||
		f.probePort != (recoverydocker.Port{HostIP: "127.0.0.1", HostPort: 3100, ContainerPort: 3001, Protocol: "tcp"}) ||
		!reflect.DeepEqual(f.calls, []string{"inspect", "probe", "inspect"}) {
		t.Fatalf("check result: %+v", result)
	}
	f.calls = nil
	f.inspect = []recoverydocker.Status{recoverydocker.Running, recoverydocker.Unknown}
	result = f.execute(req)
	if result.Outcome != Unknown || result.Launch == nil || result.Launch.Ready {
		t.Fatalf("identity changed after probe: %+v", result)
	}
	f.calls = nil
	f.probe = recoverydocker.Unavailable
	result = f.execute(req)
	if result.Launch == nil || result.Launch.Ready || result.Launch.Status != recoverydocker.Unavailable {
		t.Fatalf("unavailable probe: %+v", result)
	}
}

func TestLaunchRejectsDriftBeforeEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Request, string, *launchFake)
	}{
		{"manifest content", func(t *testing.T, _ *Request, project string, _ *launchFake) {
			if err := os.WriteFile(filepath.Join(project, "docker-compose.yml"), []byte(strings.Repeat("x", len(launchManifest))), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"project symlink", func(t *testing.T, _ *Request, project string, _ *launchFake) {
			if err := os.Rename(project, project+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("files.old", project); err != nil {
				t.Fatal(err)
			}
		}},
		{"manifest symlink", func(t *testing.T, _ *Request, project string, _ *launchFake) {
			manifest := filepath.Join(project, "docker-compose.yml")
			if err := os.Rename(manifest, manifest+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("docker-compose.yml.old", manifest); err != nil {
				t.Fatal(err)
			}
		}},
		{"bind symlink", func(t *testing.T, _ *Request, project string, _ *launchFake) {
			data := filepath.Join(project, "data")
			if err := os.Rename(data, data+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("data.old", data); err != nil {
				t.Fatal(err)
			}
		}},
		{"published inode", func(_ *testing.T, req *Request, _ string, _ *launchFake) {
			id := *req.ExpectedPublishedIdentity
			id.Inode++
			req.ExpectedPublishedIdentity = &id
		}},
		{"ambiguous selected digest", func(_ *testing.T, req *Request, _ string, _ *launchFake) {
			other := req.Items[2]
			other.Path = "files/compose.yaml"
			req.Items = append(req.Items, other)
		}},
		{"bind replacement before effect", func(t *testing.T, _ *Request, project string, f *launchFake) {
			f.open = func() {
				data := filepath.Join(project, "data")
				if err := os.Rename(data, data+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(data, 0o700); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, project := launchFixture(t, true)
			f := &launchFake{}
			tc.change(t, &req, project, f)
			result := f.execute(req)
			if result.Outcome != SourceDrift || len(f.calls) != 0 {
				t.Fatalf("drift reached engine: %+v calls=%v", result, f.calls)
			}
		})
	}
}

func TestStartRejectsBindSourceSwitchedAfterCreate(t *testing.T) {
	req, project := launchFixture(t, false)
	f := &launchFake{}
	created := f.execute(req)
	if created.Launch == nil || created.Launch.BindIdentities == nil || len(*created.Launch.BindIdentities) != 1 {
		t.Fatalf("missing create receipt: %+v", created)
	}
	data := filepath.Join(project, "data")
	if err := os.Rename(data, data+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	req.Launch = &LaunchCommand{Action: "start", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ContainerID: launchContainerID, BindIdentities: created.Launch.BindIdentities}
	f.calls = nil
	result := f.execute(req)
	if result.Outcome != SourceDrift || len(f.calls) != 0 {
		t.Fatalf("switched bind reached engine: %+v calls=%v", result, f.calls)
	}
}

func TestStartRejectsBindReplacementWhileOpeningEngine(t *testing.T) {
	req, project := launchFixture(t, false)
	f := &launchFake{}
	created := f.execute(req)
	if created.Launch == nil || created.Launch.BindIdentities == nil {
		t.Fatalf("missing create receipt: %+v", created)
	}
	req.Launch = &LaunchCommand{Action: "start", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ContainerID: launchContainerID, BindIdentities: created.Launch.BindIdentities}
	f.calls = nil
	f.open = func() {
		data := filepath.Join(project, "data")
		if err := os.Rename(data, data+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	result := f.execute(req)
	if result.Outcome != SourceDrift || len(f.calls) != 0 {
		t.Fatalf("replacement reached engine: %+v calls=%v", result, f.calls)
	}
}

func TestStartEmptyBindReceiptWire(t *testing.T) {
	req, project := launchFixture(t, false)
	manifest := "services:\n  app:\n    image: example/app\n"
	replaceLaunchManifest(t, &req, project, manifest)
	f := &launchFake{}
	created := f.execute(req)
	if created.Launch == nil || created.Launch.BindIdentities == nil || len(*created.Launch.BindIdentities) != 0 {
		t.Fatalf("missing empty receipt: %+v", created)
	}
	encoded, err := json.Marshal(created)
	if err != nil || !bytes.Contains(encoded, []byte(`"bind_identities":[]`)) {
		t.Fatalf("empty receipt encoding: %s %v", encoded, err)
	}
	req.Launch = &LaunchCommand{Action: "start", ManifestSHA256: req.Launch.ManifestSHA256, Service: "app", ContainerID: launchContainerID, BindIdentities: created.Launch.BindIdentities}
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	decoded, ok := decodeRequest(frame)
	if !ok || !ValidateRequest(decoded) {
		t.Fatalf("empty bind receipt rejected: %s", frame)
	}
	for _, badBinds := range []string{"null", `[{"device":1,"inode":2}]`, `[{"device":1,"inode":2,"mount_id":3,"extra":4}]`} {
		var raw map[string]json.RawMessage
		var command map[string]json.RawMessage
		if json.Unmarshal(frame, &raw) != nil || json.Unmarshal(raw["launch"], &command) != nil {
			t.Fatal("cannot decode fixture")
		}
		command["bind_identities"] = json.RawMessage(badBinds)
		raw["launch"], err = json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		badFrame, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := decodeRequest(badFrame); ok {
			t.Fatalf("accepted malformed bind identities: %s", badBinds)
		}
	}
	f.calls = nil
	if result := f.execute(decoded); result.Launch == nil || result.Launch.Status != recoverydocker.Running || !reflect.DeepEqual(f.calls, []string{"start"}) {
		t.Fatalf("empty bind start: %+v calls=%v", result, f.calls)
	}
}

func TestLaunchStrictFramesAndTypedValidation(t *testing.T) {
	req, _ := launchFixture(t, true)
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decodeRequest(frame); !ok || !ValidateRequest(req) {
		t.Fatal("valid launch rejected")
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]json.RawMessage)
	}{
		{"missing publication identity", func(m map[string]json.RawMessage) { delete(m, "expected_published_identity") }},
		{"unexpected top-level field", func(m map[string]json.RawMessage) { m["expected_payload_identity"] = json.RawMessage(`{}`) }},
		{"unknown command field", func(m map[string]json.RawMessage) {
			m["launch"] = json.RawMessage(`{"action":"create_network","manifest_sha256":"` + req.Launch.ManifestSHA256 + `","service":"app"}`)
		}},
		{"missing network ID", func(m map[string]json.RawMessage) {
			m["launch"] = json.RawMessage(`{"action":"create_container","manifest_sha256":"` + req.Launch.ManifestSHA256 + `","service":"app","image_id":"` + launchImageID + `"}`)
		}},
		{"case folded command field", func(m map[string]json.RawMessage) {
			m["launch"] = json.RawMessage(`{"Action":"create_network","manifest_sha256":"` + req.Launch.ManifestSHA256 + `"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(frame, &raw); err != nil {
				t.Fatal(err)
			}
			tc.mutate(raw)
			bad, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := decodeRequest(bad); ok {
				t.Fatal("malformed launch accepted")
			}
		})
	}
	bad := *req.Launch
	bad.ImageID = "sha256:abc"
	req.Launch = &bad
	if ValidateRequest(req) {
		t.Fatal("abbreviated image ID accepted")
	}
}

func replaceLaunchManifest(t *testing.T, req *Request, project, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(project, "docker-compose.yml"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := hashText(contents)
	req.Launch.ManifestSHA256 = digest
	for i := range req.Items {
		if strings.HasSuffix(req.Items[i].Path, "docker-compose.yml") {
			req.Items[i].SHA256 = digest
			req.Items[i].Size = uint64(len(contents))
		}
	}
}

func TestDescribeFindsSortedServicesWithoutDocker(t *testing.T) {
	req, project := launchFixture(t, true)
	replaceLaunchManifest(t, &req, project, "services:\n  zeta:\n    image: example/zeta\n  alpha:\n    image: example/alpha\n")
	req.Launch = &LaunchCommand{Action: "describe", ManifestSHA256: req.Launch.ManifestSHA256}
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	decoded, ok := decodeRequest(frame)
	if !ok {
		t.Fatal("describe frame rejected")
	}
	result := execute(decoded, operations{})
	if result.Outcome != Ready || result.Launch == nil || result.Launch.Status != recoverydocker.OK ||
		result.Launch.Ready || result.Launch.ObjectID != "" || !reflect.DeepEqual(result.Launch.Services, []string{"alpha", "zeta"}) {
		t.Fatalf("describe: %+v", result)
	}
}

func TestOtherImageReadinessAndExplicitName(t *testing.T) {
	req, project := launchFixture(t, false)
	replaceLaunchManifest(t, &req, project, "services:\n  app:\n    image: example/app:1\n    container_name: fixed-name\n")
	f := &launchFake{}
	result := f.execute(req)
	if result.Launch == nil || result.Launch.Status != recoverydocker.OK || f.containerSpec.Name != "fixed-name" {
		t.Fatalf("create: %+v", result)
	}
	f.calls = nil
	req.Launch.Action, req.Launch.ContainerID = "check", launchContainerID
	result = f.execute(req)
	if result.Launch == nil || !result.Launch.Ready || result.Launch.ObjectID != launchContainerID || !reflect.DeepEqual(f.calls, []string{"inspect"}) {
		t.Fatalf("check: %+v", result)
	}
}
