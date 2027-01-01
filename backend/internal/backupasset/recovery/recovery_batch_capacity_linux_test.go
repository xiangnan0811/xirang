//go:build linux

package recovery

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pkgSFTP "github.com/pkg/sftp"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/testutil"
)

func TestRecoveryBatchFilesystemObservations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// The in-process test SFTP server reports Fsid=0. Use the isolated
	// loopback OpenSSH subsystem that supplies the real filesystem identity.
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Skip("requires local sshd")
	}
	node := testutil.StartRsyncSSHServer(t, sshd)
	t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(t.TempDir(), "known_hosts"))
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	client, _, err := sshutil.NewNodeDialer(nil).DialAttempt(ctx, node, sshutil.PurposeTaskBackup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); !expectedSplitSSHClose(err) {
			t.Errorf("close SSH client: %v", err)
		}
	}()
	subsystem, err := pkgSFTP.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	sftp := &recoverySFTPClient{client: subsystem}
	defer func() {
		if err := sftp.Close(); !expectedSplitSSHClose(err) {
			t.Errorf("close SFTP client: %v", err)
		}
	}()
	root := filepath.Join(t.TempDir(), "registered")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	st, err := sftp.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	uid, gid, ok := recoverySFTPFileOwner(st)
	if !ok {
		t.Fatal("owner")
	}
	stats, err := sftp.StatVFS(root)
	if err != nil || stats.Fsid == 0 {
		t.Fatal("no filesystem identity", err)
	}
	snapshot := guidedObservationSnapshot{}
	snapshot.binding = recoveryTargetSessionBinding{NodeID: 8, RootID: "registered", RootLocator: root, RootLocatorDigest: strings.Repeat("a", 64)}
	bound := recoveryTargetPreflightSessionBinding{nodeID: 8, rootID: snapshot.binding.RootID, rootLocator: root, rootLocatorDigest: snapshot.binding.RootLocatorDigest}
	snapshot.plan.RootRevision, err = recoverySFTPRootObservationRevision(bound, st.Mode(), uid, gid, stats.Fsid)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.plan.FilesystemRevision, err = recoverySFTPFilesystemObservationRevision(stats)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.root.Policy.ReserveBytes = 4096
	var preview GuidedLaunchPreview
	raw, err := preview.observeRegisteredCapacity(ctx, &recoveryTargetSession{client: sftp}, snapshot)
	if err != nil || raw < 4096 || preview.BatchAvailable != raw-4096 {
		t.Fatal("registered reserve was not deducted once", err)
	}
	parent, _, fsid, _, _, err := observeGuidedDirectPhysical(ctx, client, sftp.StatVFS, root, "db", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := splitEndpoint{Parent: parent, Filesystem: fsid}
	if preview.BatchFilesystem == "" || preview.BatchFilesystem != splitFilesystem(endpoint) {
		t.Fatal("same filesystem split into independent budgets")
	}
	endpoint.Parent.MountID++
	if preview.BatchFilesystem != splitFilesystem(endpoint) {
		t.Fatal("mount alias granted additional space")
	}
	snapshot.plan.FilesystemRevision = "stale"
	if _, err := preview.observeRegisteredCapacity(ctx, &recoveryTargetSession{client: sftp}, snapshot); err == nil {
		t.Fatal("group key replaced revision validation")
	}
}

func TestRecoveryBatchCapacityMinimum(t *testing.T) {
	var p GuidedLaunchPreview
	if err := p.observeBatchCapacity(12, 13, 3); err != nil {
		t.Fatal(err)
	}
	if err := p.observeBatchCapacity(12, 15, 3); err != nil || p.BatchAvailable != 10 {
		t.Fatal("first low sample lost", err)
	}
	s := splitTarget{X: splitEndpoint{Filesystem: 12}, Y: splitEndpoint{Filesystem: 27}}
	if err := p.observeSplitCapacity(t.Context(), nil, &s, 8, 7); err != nil || p.BatchAvailable != 8 || p.DatabaseAvailable != 7 || p.DatabaseFilesystem != splitFilesystem(s.Y) {
		t.Fatal("second effective sample discarded", err)
	}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "12") || strings.Contains(string(data), "27") || strings.Contains(string(data), "7") || strings.Contains(string(data), "8") {
		t.Fatal("private capacity leaked")
	}
	if p.observeBatchCapacity(99, 1, 0) == nil {
		t.Fatal("changed filesystem accepted")
	}
	var exhausted GuidedLaunchPreview
	if err := exhausted.observeBatchCapacity(1, 2, 4); err != nil || exhausted.BatchAvailable != 0 {
		t.Fatal("reserve underflow")
	}
	if err := exhausted.observeBatchCapacity(1, 10, 0); err != nil || exhausted.BatchAvailable != 0 {
		t.Fatal("zero treated as unseen")
	}
}
