package repository

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/testutil"
)

// This opt-in fixture exercises the real provider and SSH transport against a
// disposable local Restic repository. It does not exercise lifecycle selection.
func TestAutomationResticExactDeletionPreservesUnprovenSnapshot(t *testing.T) {
	binary := os.Getenv("RESTIC_TEST_BINARY")
	if binary == "" {
		t.Skip("set RESTIC_TEST_BINARY to a local Restic executable")
	}
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("sshd is unavailable")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(source, "data.txt")
	password := "disposable-restic-test-password"
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(binary, append([]string{"--no-cache", "-r", repo}, args...)...)
		cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("restic %v: %v: %s", args, err, out)
		}
		return out
	}
	run("init")
	if err := os.WriteFile(file, []byte("legacy content"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("backup", "--time", "2020-01-01 00:00:00", source)
	if err := os.WriteFile(file, []byte("managed content"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("backup", "--time", "2021-01-01 00:00:00", "--tag", "managed-test", source)
	var points []struct {
		ID   string   `json:"id"`
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(run("snapshots", "--json"), &points); err != nil || len(points) != 2 {
		t.Fatalf("snapshot fixture: %v, count=%d", err, len(points))
	}
	var oldID, managedID string
	for _, point := range points {
		if len(point.Tags) == 1 && point.Tags[0] == "managed-test" {
			managedID = point.ID
		} else if len(point.Tags) == 0 {
			oldID = point.ID
		}
	}
	if oldID == "" || managedID == "" {
		t.Fatal("failed to identify legacy and managed snapshots")
	}
	var config struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(run("cat", "config"), &config); err != nil {
		t.Fatal(err)
	}
	node := testutil.StartRsyncSSHServer(t, sshd)
	node.ID = 1
	transport, err := provider.NewSSHCommandTransport(sshutil.NewNodeDialer(nil), 1, provider.ToolBinaries{Restic: binary})
	if err != nil {
		t.Fatal(err)
	}
	limits, err := provider.NewMetadataOperationLimits(time.Minute, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	deleter, err := provider.NewResticPointDeleter(transport, transport, func() (provider.OperationLimits, error) { return limits, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := provider.NativeRepositoryIdentity(backupasset.ProviderRestic, config.ID)
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.Repeat("f", 64)
	snapshot := provider.ReadSnapshot{
		RepositoryID: strings.Repeat("1", 32), CapabilityRevision: 1,
		SourceRevision: revision, RepositoryIdentity: identity,
		Access: provider.AccessBinding{
			Provider: backupasset.ProviderRestic, RepositoryID: strings.Repeat("1", 32), Locator: repo, Secret: []byte(password),
			AdapterData: provider.ResticRuntimeAccess{NativeRepositoryID: config.ID, Command: &provider.RemoteCommandAccess{Node: node}},
		},
	}
	result, err := deleter.DeletePoint(context.Background(), provider.DeletePointRequest{
		Snapshot: snapshot, Point: provider.PointLocator{Native: managedID},
		ExpectedSourceRevision: revision, OperationID: strings.Repeat("e", 32),
	})
	if err != nil || result.Outcome != provider.DeletePointDeleted {
		t.Fatalf("exact deletion outcome=%s err=%v", result.Outcome, err)
	}
	var remaining []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(run("snapshots", "--json"), &remaining); err != nil || len(remaining) != 1 || remaining[0].ID != oldID {
		t.Fatalf("legacy snapshot not preserved: remaining=%v err=%v", remaining, err)
	}
	if got := string(run("dump", oldID, file)); got != "legacy content" {
		t.Fatalf("legacy snapshot content=%q", got)
	}
}
