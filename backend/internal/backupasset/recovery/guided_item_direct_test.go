//go:build linux

package recovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuidedDirectCreateParentObservation(t *testing.T) {
	fixture := newRecoveryLocalSFTPTargetFixture(t)
	binding := fixture.binding
	binding.Direct = true
	binding.DirectLeaf = "restored"
	binding.ParentInode, binding.ParentMountID = 1, 1
	binding.bindingDigest = binding.digest()
	jobID := fixture.writePermit.permit.JobID
	locator := guidedWorkspaceLocatorDirectory + "/" + jobID + "/nested/deep/item"
	permit, request := recoveryItemWriteAuthorityForTest(t, fixture.now, binding, jobID, TargetModeIsolated, locator, RecoveryOperationCreate, ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}, nil)
	authority, err := recoveryTargetItemWriteAuthority(permit, request, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	sshClient := guidedHashSSHFixture(t)
	client, _ := guidedHashSFTPFixture(t, 0, sshClient)
	jobPath := filepath.Join(binding.RootLocator, guidedWorkspaceLocatorDirectory, jobID)
	if err := os.MkdirAll(jobPath, 0o700); err != nil {
		t.Fatal(err)
	}
	liveCalls := 0
	live := func() error { liveCalls++; return nil }
	prepared, err := prepareRecoveryCreateParents(client, binding, authority, request.Object, live)
	if err != nil || liveCalls != 4 {
		t.Fatalf("missing descendants: live calls=%d err=%v", liveCalls, err)
	}
	if err := revalidateRecoveryCreateParents(client, binding, authority, request.Object, prepared); err != nil {
		t.Fatalf("created parents do not revalidate: %v", err)
	}
	liveCalls = 0
	prepared, err = prepareRecoveryCreateParents(client, binding, authority, request.Object, live)
	if err != nil || liveCalls != 0 || len(prepared.parents) != 4 {
		t.Fatalf("existing parents: count=%d live calls=%d err=%v", len(prepared.parents), liveCalls, err)
	}
	for _, parent := range prepared.parents {
		if parent.mode != os.ModeDir|0o700 {
			t.Fatalf("wrong observed parent mode %s: %v", parent.path, parent.mode)
		}
	}
	deep := filepath.Join(jobPath, "nested", "deep")
	if err := os.Chmod(deep, os.ModeSetgid|0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRecoveryCreateParents(client, binding, authority, request.Object, live); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("adopted a private directory with changed group inheritance: %v", err)
	}
	if err := os.Chmod(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := revalidateRecoveryCreateParents(client, binding, authority, request.Object, prepared); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("mode drift accepted: %v", err)
	}
	if _, err := prepareRecoveryCreateParents(client, binding, authority, request.Object, live); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("wrong-mode parent accepted: %v", err)
	}
	if err := os.Remove(deep); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), deep); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRecoveryCreateParents(client, binding, authority, request.Object, live); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("symlink parent accepted: %v", err)
	}
}

func TestGuidedDirectMissingParentsRequireLiveAuthority(t *testing.T) {
	fixture := newRecoveryLocalSFTPTargetFixture(t)
	binding := fixture.binding
	binding.Direct = true
	binding.DirectLeaf = "restored"
	binding.ParentInode, binding.ParentMountID = 1, 1
	binding.bindingDigest = binding.digest()
	jobID := fixture.writePermit.permit.JobID
	locator := guidedWorkspaceLocatorDirectory + "/" + jobID + "/new/item"
	permit, request := recoveryItemWriteAuthorityForTest(t, fixture.now, binding, jobID, TargetModeIsolated, locator, RecoveryOperationCreate, ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}, nil)
	authority, err := recoveryTargetItemWriteAuthority(permit, request, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	jobPath := filepath.Join(binding.RootLocator, guidedWorkspaceLocatorDirectory, jobID)
	if err := os.MkdirAll(jobPath, 0o700); err != nil {
		t.Fatal(err)
	}
	sshClient := guidedHashSSHFixture(t)
	client, _ := guidedHashSFTPFixture(t, 0, sshClient)
	denied := errors.New("live authority expired")
	_, err = prepareRecoveryCreateParents(client, binding, authority, request.Object, func() error { return denied })
	if !errors.Is(err, denied) {
		t.Fatalf("live denial ignored: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(jobPath, "new")); !os.IsNotExist(err) {
		t.Fatalf("directory created after live denial: %v", err)
	}
}

func TestGuidedDirectFileObservationsRemainIndependent(t *testing.T) {
	fixture := newRecoveryLocalSFTPTargetFixture(t)
	binding := fixture.binding
	binding.Direct = true
	binding.DirectLeaf = "restored"
	binding.ParentInode, binding.ParentMountID = 1, 1
	binding.bindingDigest = binding.digest()
	jobID := fixture.writePermit.permit.JobID
	locator := guidedWorkspaceLocatorDirectory + "/" + jobID + "/payload"
	_, request := recoveryItemWriteAuthorityForTest(t, fixture.now, binding, jobID, TargetModeIsolated, locator, RecoveryOperationCreate, ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}, []byte("original"))
	name := filepath.Join(binding.RootLocator, filepath.FromSlash(locator))
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	expected := PresentExpectation{IdentityDigest: request.ExpectedDigest, Bytes: request.ExpectedBytes}
	sshClient := guidedHashSSHFixture(t)
	client, _ := guidedHashSFTPFixture(t, 0, sshClient)
	observed := guidedObserveReadClient(context.Background(), client)
	mode := os.FileMode(0o600)
	verify := func() (TargetVerifyObservation, error) {
		return verifyRecoveryPresentRegularFileMode(observed, binding, jobID, TargetModeIsolated, request.Object, expected, &mode)
	}
	for index := range 2 {
		result, err := verify()
		if err != nil || result.Present == nil || result.Present.IdentityDigest != expected.IdentityDigest || result.Present.Bytes != expected.Bytes {
			t.Fatalf("observation %d: result=%+v err=%v", index, result, err)
		}
	}
	if err := os.WriteFile(name, []byte("modified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verify(); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("third observation accepted changed content: %v", err)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := verify(); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("wrong file mode accepted: %v", err)
	}
}

func TestGuidedDirectParentObservationQuotesNames(t *testing.T) {
	root := t.TempDir()
	component := "dir ' ; $(exit 45)"
	if err := os.Mkdir(filepath.Join(root, component), 0o700); err != nil {
		t.Fatal(err)
	}
	sshClient := guidedHashSSHFixture(t)
	client, _ := guidedHashSFTPFixture(t, 0, sshClient)
	parents, handled, err := observeDirectCreateParents(client, root, []string{component}, true)
	if err != nil || !handled || len(parents) != 1 || parents[0].path != filepath.Join(root, component) {
		t.Fatalf("quoted path: parents=%v handled=%v err=%v", parents, handled, err)
	}
}

func TestGuidedDirectMarkerObservation(t *testing.T) {
	name := filepath.Join(t.TempDir(), "marker")
	contents := []byte("marker contents")
	if err := os.WriteFile(name, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	sshClient := guidedHashSSHFixture(t)
	client, _ := guidedHashSFTPFixture(t, 0, sshClient)
	got, snapshot, err := readRecoveryMarkerFile(client, name)
	if err != nil || string(got) != string(contents) || snapshot.size != int64(len(contents)) || snapshot.mode.Perm() != 0o600 {
		t.Fatalf("marker read: contents=%q snapshot=%+v err=%v", got, snapshot, err)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRecoveryMarkerFile(client, name); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("wrong marker mode accepted: %v", err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "other"), name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRecoveryMarkerFile(client, name); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("marker symlink accepted: %v", err)
	}
}

func TestGuidedDirectWorkspaceDirectoryObservation(t *testing.T) {
	root := t.TempDir()
	jobs := filepath.Join(root, guidedWorkspaceLocatorDirectory)
	job := filepath.Join(jobs, strings.Repeat("1", 32))
	if err := os.MkdirAll(job, 0o700); err != nil {
		t.Fatal(err)
	}
	sshClient := guidedHashSSHFixture(t)
	client, _ := guidedHashSFTPFixture(t, 0, sshClient)
	binding := recoveryTargetSessionBinding{Direct: true, RootLocator: root}
	if err := validateRecoveryWorkspaceDirectories(client, binding, jobs, job); err != nil {
		t.Fatalf("valid workspace: %v", err)
	}
	if err := os.Chmod(job, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateRecoveryWorkspaceDirectories(client, binding, jobs, job); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("wrong-mode workspace accepted: %v", err)
	}
	if err := os.Remove(job); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), job); err != nil {
		t.Fatal(err)
	}
	if err := validateRecoveryWorkspaceDirectories(client, binding, jobs, job); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("symlink workspace accepted: %v", err)
	}
}
