package recovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type recoveryStructuralLocalClient struct {
	*recoveryLocalSFTPClient
	symlink func(string, string) error
}

func (client *recoveryStructuralLocalClient) Symlink(target, name string) error {
	if client.symlink != nil {
		return client.symlink(target, name)
	}
	return os.Symlink(target, name)
}

func structuralTargetFixture(t *testing.T, name string, expectation TargetStructuralExpectation) (*recoveryLocalSFTPTargetFixture, *recoverySFTPTarget, TargetWritePermit, TargetVerifyPermit, TargetObjectRef) {
	t.Helper()
	fixture := newRecoveryLocalSFTPTargetFixture(t)
	fixture.create(t)
	fixture.target.now = func() time.Time { return fixture.now }
	jobID := fixture.writePermit.permit.JobID
	locator := recoveryWorkspaceLocatorDirectory + "/" + jobID + "/" + name
	regularPermit, request := recoveryItemWriteAuthorityForTest(t, fixture.now, fixture.binding, jobID,
		TargetModeIsolated, locator, RecoveryOperationCreate, ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}, nil)
	proof := *regularPermit.itemProof
	proof.structuralKind = expectation.Kind
	proof.structuralLinkTarget = expectation.LinkTarget
	proof.composed = true
	proof.expectedDigest = recoveryStructuralIdentityDigest(expectation.Kind, expectation.LinkTarget)
	proof.expectedBytes = 0
	permit := issueTargetItemWritePermit(regularPermit, proof)
	if permit.itemProof == nil {
		t.Fatal("structural permit not issued")
	}
	verify, object, _ := recoveryVerifyAuthorityForOperationForTest(t, fixture.now, fixture.binding, jobID,
		TargetModeIsolated, locator, proof.expectedDigest, 0, RecoveryOperationCreate,
		ExpectedTargetIdentity{Kind: ExpectedTargetAbsent})
	verify = issueTargetStructuralVerifyPermit(verify, expectation)
	if verify.permit.proof == nil || object != request.Object {
		t.Fatal("structural verification permit not issued")
	}
	client := &recoveryStructuralLocalClient{recoveryLocalSFTPClient: &recoveryLocalSFTPClient{}}
	target := fixture.targetWithClient(client)
	target.now = func() time.Time { return fixture.now }
	return fixture, target, permit, verify, object
}

func TestRecoveryStructuralTargetRoundTrip(t *testing.T) {
	ctx := context.Background()
	directory := TargetStructuralExpectation{Kind: TargetEntryDirectory}
	fixture, target, permit, verify, object := structuralTargetFixture(t, "tree", directory)
	result, err := target.CreateStructuralDirectory(ctx, permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o700})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := target.VerifyStructural(ctx, verify, object, directory)
	if err != nil || observed.Present == nil || result.IdentityDigest != observed.Present.IdentityDigest ||
		result.TargetRevision != observed.ObservedRevision || result.BytesWritten != 0 {
		t.Fatalf("directory result=%+v observation=%+v err=%v", result, observed, err)
	}
	_, jobPath, _ := fixture.paths()
	info, err := os.Lstat(filepath.Join(jobPath, "tree"))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory info=%v err=%v", info, err)
	}
	if _, err := target.CreateStructuralDirectory(ctx, permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o700}); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("existing directory: %v", err)
	}

	link := TargetStructuralExpectation{Kind: TargetEntrySymlink, LinkTarget: "tree"}
	jobID := fixture.writePermit.permit.JobID
	locator := recoveryWorkspaceLocatorDirectory + "/" + jobID + "/link"
	regular, request := recoveryItemWriteAuthorityForTest(t, fixture.now, fixture.binding, jobID,
		TargetModeIsolated, locator, RecoveryOperationCreate, ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}, nil)
	proof := *regular.itemProof
	proof.structuralKind, proof.structuralLinkTarget, proof.composed = link.Kind, link.LinkTarget, true
	proof.expectedDigest, proof.expectedBytes = recoveryStructuralIdentityDigest(link.Kind, link.LinkTarget), 0
	linkPermit := issueTargetItemWritePermit(regular, proof)
	linkVerify, _, _ := recoveryVerifyAuthorityForOperationForTest(t, fixture.now, fixture.binding, jobID,
		TargetModeIsolated, locator, proof.expectedDigest, 0, RecoveryOperationCreate,
		ExpectedTargetIdentity{Kind: ExpectedTargetAbsent})
	linkVerify = issueTargetStructuralVerifyPermit(linkVerify, link)
	result, err = target.CreateSymlink(ctx, linkPermit, CreateTargetSymlinkRequest{Object: request.Object, LinkTarget: link.LinkTarget})
	if err != nil {
		t.Fatal(err)
	}
	observed, err = target.VerifyStructural(ctx, linkVerify, request.Object, link)
	if err != nil || observed.Present == nil || observed.ObservedRevision != result.TargetRevision ||
		observed.Present.IdentityDigest != proof.expectedDigest {
		t.Fatalf("link result=%+v observation=%+v err=%v", result, observed, err)
	}
	text, err := os.Readlink(filepath.Join(jobPath, "link"))
	if err != nil || text != link.LinkTarget {
		t.Fatalf("link text=%q err=%v", text, err)
	}
	if _, err := target.VerifyStructural(ctx, linkVerify, request.Object, TargetStructuralExpectation{Kind: TargetEntrySymlink, LinkTarget: "elsewhere"}); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("mismatched verify input: %v", err)
	}
}

func TestRecoveryStructuralTargetRejectsUntrustedAuthorityAndParents(t *testing.T) {
	ctx := context.Background()
	directory := TargetStructuralExpectation{Kind: TargetEntryDirectory}
	fixture, target, permit, verify, object := structuralTargetFixture(t, "missing/child", directory)
	_, jobPath, _ := fixture.paths()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(jobPath, "missing")); err != nil {
		t.Fatal(err)
	}
	if _, err := target.CreateStructuralDirectory(ctx, permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o700}); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("symlink parent: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "child")); !os.IsNotExist(err) {
		t.Fatalf("outside child exists: %v", err)
	}
	if _, err := target.CreateStructuralDirectory(ctx, permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o755}); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("non-private mode: %v", err)
	}
	regular, regularRequest := recoveryItemWriteAuthorityForTest(t, fixture.now, fixture.binding, fixture.writePermit.permit.JobID,
		TargetModeIsolated, object.PrivateRelativeLocator, RecoveryOperationCreate, ExpectedTargetIdentity{Kind: ExpectedTargetAbsent}, nil)
	if _, err := target.CreateStructuralDirectory(ctx, regular, CreateTargetDirectoryRequest{Object: object, Mode: 0o700}); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("regular permit used for directory: %v", err)
	}
	if _, err := target.WriteAtomic(ctx, permit, regularRequest); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("directory permit used for regular file: %v", err)
	}
	proof := *permit.itemProof
	proof.targetMode = TargetModeInPlace
	if issued := issueTargetItemWritePermit(permit, proof); issued.itemProof != nil {
		t.Fatal("issued in-place structural authority")
	}
	proof = *permit.itemProof
	proof.composed = false
	if issued := issueTargetItemWritePermit(permit, proof); issued.itemProof != nil {
		t.Fatal("issued legacy structural authority")
	}
	if _, err := target.Verify(ctx, verify, object, TargetVerifyExpectation{Kind: TargetPresencePresent, Present: &PresentExpectation{IdentityDigest: proof.expectedDigest, Bytes: 0}}); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("structural verify permit used for regular file: %v", err)
	}
}

func TestRecoveryStructuralTargetRejectsUnsafeLinksAndDrift(t *testing.T) {
	link := TargetStructuralExpectation{Kind: TargetEntrySymlink, LinkTarget: "sibling"}
	fixture, target, permit, verify, object := structuralTargetFixture(t, "link", link)
	ctx := context.Background()
	for _, value := range []string{"/etc/passwd", "../outside", "../../outside", "", "x\\y", "C:escape", "\x00"} {
		proof := *permit.itemProof
		proof.structuralLinkTarget = value
		proof.expectedDigest = recoveryStructuralIdentityDigest(TargetEntrySymlink, value)
		if issued := issueTargetItemWritePermit(permit, proof); issued.itemProof != nil {
			t.Fatalf("issued unsafe link %q", value)
		}
	}
	if _, err := target.CreateSymlink(ctx, permit, CreateTargetSymlinkRequest{Object: object, LinkTarget: "other"}); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("different link target: %v", err)
	}
	if _, err := target.CreateSymlink(ctx, permit, CreateTargetSymlinkRequest{Object: object, LinkTarget: link.LinkTarget}); err != nil {
		t.Fatal(err)
	}
	_, jobPath, _ := fixture.paths()
	linkPath := filepath.Join(jobPath, "link")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("different", linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := target.VerifyStructural(ctx, verify, object, link); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("changed link text: %v", err)
	}
	if strings.Contains((CreateTargetSymlinkRequest{Object: object, LinkTarget: link.LinkTarget}).String(), link.LinkTarget) {
		t.Fatal("link target exposed in request string")
	}
}

func TestRecoveryStructuralTargetInterruptedEffectRemainsInspectable(t *testing.T) {
	ctx := context.Background()
	expectation := TargetStructuralExpectation{Kind: TargetEntrySymlink, LinkTarget: "sibling"}
	fixture, _, permit, verify, object := structuralTargetFixture(t, "link", expectation)
	client := &recoveryStructuralLocalClient{recoveryLocalSFTPClient: &recoveryLocalSFTPClient{}}
	client.symlink = func(target, name string) error {
		if err := os.Symlink(target, name); err != nil {
			return err
		}
		return errors.New("connection lost after remote effect")
	}
	target := fixture.targetWithClient(client)
	target.now = func() time.Time { return fixture.now }
	request := CreateTargetSymlinkRequest{Object: object, LinkTarget: expectation.LinkTarget}
	if _, err := target.CreateSymlink(ctx, permit, request); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("interrupted effect: %v", err)
	}
	observation, err := target.VerifyStructural(ctx, verify, object, expectation)
	if err != nil || observation.Present == nil || observation.Present.IdentityDigest != recoveryStructuralIdentityDigest(expectation.Kind, expectation.LinkTarget) {
		t.Fatalf("inspect interrupted effect: %+v, %v", observation, err)
	}
	if _, err := target.CreateSymlink(ctx, permit, request); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("replay should require absence: %v", err)
	}
}

func TestRecoveryStructuralTargetRevokedWritePermit(t *testing.T) {
	expectation := TargetStructuralExpectation{Kind: TargetEntryDirectory}
	fixture, target, permit, _, object := structuralTargetFixture(t, "tree", expectation)
	permit.permit.proof.validateAt = func(time.Time) error { return errors.New("revoked") }
	if _, err := target.CreateStructuralDirectory(context.Background(), permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o700}); !errors.Is(err, ErrInvalidTargetPermit) {
		t.Fatalf("revoked authority: %v", err)
	}
	_, jobPath, _ := fixture.paths()
	if _, err := os.Lstat(filepath.Join(jobPath, "tree")); !os.IsNotExist(err) {
		t.Fatalf("revoked authority created target: %v", err)
	}
}

func TestRecoveryStructuralVerificationRejectsParentPermissionDrift(t *testing.T) {
	expectation := TargetStructuralExpectation{Kind: TargetEntryDirectory}
	fixture, target, permit, verify, object := structuralTargetFixture(t, "parent/child", expectation)
	_, jobPath, _ := fixture.paths()
	parent := filepath.Join(jobPath, "parent")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := target.CreateStructuralDirectory(context.Background(), permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o700}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := target.VerifyStructural(context.Background(), verify, object, expectation); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("parent permission drift: %v", err)
	}
}

func TestRecoveryStructuralTargetCreatesMissingParents(t *testing.T) {
	expectation := TargetStructuralExpectation{Kind: TargetEntryDirectory}
	fixture, target, permit, verify, object := structuralTargetFixture(t, "output/nested", expectation)
	_, err := target.CreateStructuralDirectory(context.Background(), permit, CreateTargetDirectoryRequest{Object: object, Mode: 0o700})
	if err != nil {
		t.Fatal(err)
	}
	_, jobPath, _ := fixture.paths()
	for _, relative := range []string{"output", "output/nested"} {
		info, err := os.Lstat(filepath.Join(jobPath, relative))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("directory %q info=%v err=%v", relative, info, err)
		}
	}
	if _, err := target.VerifyStructural(context.Background(), verify, object, expectation); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryStructuralTargetAdoptionRequiresExactCheckpointFacts(t *testing.T) {
	expectation := TargetStructuralExpectation{Kind: TargetEntrySymlink, LinkTarget: "sibling"}
	_, target, write, typedVerify, object := structuralTargetFixture(t, "link", expectation)
	if _, err := target.CreateSymlink(context.Background(), write, CreateTargetSymlinkRequest{Object: object, LinkTarget: expectation.LinkTarget}); err != nil {
		t.Fatal(err)
	}
	parent := *typedVerify.permit.proof
	parent.structuralKind = ""
	parent.structuralLinkTarget = ""
	parent.adoption = &targetAdoptionVerifyProof{
		durableDigest: strings.Repeat("a", 64), jobItemID: strings.Repeat("6", 32),
		operationDigest: strings.Repeat("b", 64), object: object,
		expectationKind: TargetPresencePresent, expectedDigest: recoveryStructuralIdentityDigest(expectation.Kind, expectation.LinkTarget),
		expectedBytes: 0, expectedPriorBytes: -1,
	}
	base := typedVerify
	parent.bindingDigest = targetVerifyPermitProofDigest(base.permit, &parent)
	base.permit.proof = &parent
	adoption := issueTargetStructuralVerifyPermit(base, expectation)
	if adoption.permit.proof == nil {
		t.Fatal("valid structural adoption was rejected")
	}
	if _, err := target.VerifyStructural(context.Background(), adoption, object, expectation); err != nil {
		t.Fatalf("verify adopted link: %v", err)
	}
	wrong := *parent.adoption
	wrong.expectedDigest = recoveryStructuralIdentityDigest(TargetEntrySymlink, "other")
	changedParent := parent
	changedParent.adoption = &wrong
	changedParent.bindingDigest = targetVerifyPermitProofDigest(base.permit, &changedParent)
	changed := base
	changed.permit.proof = &changedParent
	if issued := issueTargetStructuralVerifyPermit(changed, expectation); issued.permit.proof != nil {
		t.Fatal("issued adoption for different structural identity")
	}
	wrong = *parent.adoption
	wrong.durableDigest = "invalid"
	changedParent.adoption = &wrong
	changedParent.bindingDigest = targetVerifyPermitProofDigest(base.permit, &changedParent)
	if issued := issueTargetStructuralVerifyPermit(changed, expectation); issued.permit.proof != nil {
		t.Fatal("issued adoption for invalid durable evidence")
	}
}
