package recovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xirang/backend/internal/backupasset/recoveryhelpertransport"
	"xirang/backend/internal/backupasset/recoverytarget"
)

type recheckTestTransport struct {
	opens, stages, roots, starts, reuseChecks int
	stageErr                                  error
	rootErrAt                                 int
	response                                  []byte
	trustCheck                                func() error
	failRun                                   bool
	unsafe                                    bool
}

func (transport *recheckTestTransport) Open(context.Context) error {
	transport.opens++
	return nil
}
func (transport *recheckTestTransport) RevalidateConnection(context.Context) error {
	transport.reuseChecks++
	return nil
}
func (transport *recheckTestTransport) VerifyTrust() error {
	if transport.trustCheck != nil {
		return transport.trustCheck()
	}
	return nil
}
func (transport *recheckTestTransport) PhysicalRoot(context.Context) error {
	transport.roots++
	if transport.roots == transport.rootErrAt {
		return ErrRecoveryAPIConflict
	}
	return nil
}
func (transport *recheckTestTransport) Stage(context.Context, recoveryhelpertransport.Frame) error {
	transport.stages++
	return transport.stageErr
}
func (transport *recheckTestTransport) Run(ctx context.Context, _ recoveryhelpertransport.Frame, beforeStart func(context.Context) error) ([]byte, error) {
	if transport.unsafe {
		return nil, recoveryhelpertransport.ErrNotStarted
	}
	if err := beforeStart(ctx); err != nil {
		return nil, err
	}
	transport.starts++
	if transport.failRun {
		transport.unsafe = true
		return nil, recoveryhelpertransport.ErrUnknown
	}
	if transport.response != nil {
		return transport.response, nil
	}
	return []byte(`{"schema_version":1,"outcome":"ready"}`), nil
}
func (transport *recheckTestTransport) Invalidate() { transport.unsafe = true }
func (transport *recheckTestTransport) Close()      {}

func recheckTestWire(service string) recoverytarget.Request {
	id := recoverytarget.Identity{Device: 1, Inode: 2, MountID: 3}
	return recoverytarget.Request{
		Version: recoverytarget.SchemaVersion, Operation: "recheck", JobID: strings.Repeat("1", 32),
		Root: "/recovery", Name: "published", Expected: &recoverytarget.IdentitySet{Root: id, Parent: id},
		ExpectedPublishedIdentity: &id,
		Launch: &recoverytarget.LaunchCommand{Action: "recheck", ManifestSHA256: strings.Repeat("2", 64),
			Service: service, ImageID: "sha256:" + strings.Repeat("3", 64),
			NetworkID: strings.Repeat("4", 64), ContainerID: strings.Repeat("5", 64)},
	}
}

func TestGuidedRecheckSharesTransportAndRevalidatesEachService(t *testing.T) {
	transport := &recheckTestTransport{}
	observer := guidedWireObserver{transport: transport}
	validations := 0
	revalidate := func(context.Context) error { validations++; return nil }
	for _, service := range []string{"web", "worker"} {
		response, err := observer.observe(context.Background(), recheckTestWire(service), revalidate)
		if err != nil || response.Outcome != recoverytarget.Ready {
			t.Fatalf("%s: response=%+v error=%v", service, response, err)
		}
	}
	if transport.opens != 1 || transport.stages != 1 || transport.starts != 2 || transport.roots != 4 || transport.reuseChecks != 1 || validations != 8 {
		t.Fatalf("opens=%d stages=%d starts=%d roots=%d reuse checks=%d revalidations=%d", transport.opens, transport.stages, transport.starts, transport.roots, transport.reuseChecks, validations)
	}
}

func TestGuidedRecheckDoesNotRestageAfterFailure(t *testing.T) {
	transport := &recheckTestTransport{stageErr: errors.New("stage failed")}
	observer := guidedWireObserver{transport: transport}
	for _, service := range []string{"web", "worker"} {
		if _, err := observer.observe(context.Background(), recheckTestWire(service), func(context.Context) error { return nil }); err == nil {
			t.Fatalf("%s accepted failed stage", service)
		}
	}
	if transport.opens != 1 || transport.stages != 1 || transport.starts != 0 {
		t.Fatalf("opens=%d stages=%d starts=%d", transport.opens, transport.stages, transport.starts)
	}
}

func TestGuidedRecheckStopsDispatchAfterUnknown(t *testing.T) {
	transport := &recheckTestTransport{failRun: true}
	observer := guidedWireObserver{transport: transport}
	for _, service := range []string{"web", "worker"} {
		if _, err := observer.observe(context.Background(), recheckTestWire(service), func(context.Context) error { return nil }); err == nil {
			t.Fatalf("%s accepted unknown observation", service)
		}
	}
	if transport.stages != 1 || transport.starts != 1 {
		t.Fatalf("stages=%d starts=%d", transport.stages, transport.starts)
	}
}

func TestGuidedRecheckRejectsHostTrustChangeBetweenServices(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "registered"
		if direct {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			knownHosts := filepath.Join(t.TempDir(), "known_hosts")
			if err := os.WriteFile(knownHosts, []byte("trusted key\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SSH_KNOWN_HOSTS_PATH", knownHosts)
			if direct {
				// Direct trust remains strict even when ordinary SSH is permissive.
				t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
			} else {
				t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
			}
			trust, err := captureGuidedObservationTrust(direct)
			if err != nil {
				t.Fatal(err)
			}
			ssh := &guidedObservationSSH{snapshot: guidedObservationSnapshot{binding: recoveryTargetSessionBinding{Direct: direct}}, trust: trust}
			transport := &recheckTestTransport{trustCheck: ssh.VerifyTrust}
			observer := guidedWireObserver{transport: transport}
			revalidate := func(context.Context) error { return nil }
			if _, err := observer.observe(context.Background(), recheckTestWire("web"), revalidate); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(knownHosts, []byte("revoked key\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := observer.observe(context.Background(), recheckTestWire("worker"), revalidate); !errors.Is(err, ErrRecoveryAPIConflict) {
				t.Fatalf("changed host trust accepted: %v", err)
			}
			if !transport.unsafe || transport.starts != 1 || transport.stages != 1 {
				t.Fatalf("unsafe=%v starts=%d stages=%d", transport.unsafe, transport.starts, transport.stages)
			}
		})
	}
}

func TestGuidedRecheckRejectsTrustChangeAtBeforeStart(t *testing.T) {
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("trusted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_KNOWN_HOSTS_PATH", knownHosts)
	trust, err := captureGuidedObservationTrust(true)
	if err != nil {
		t.Fatal(err)
	}
	ssh := &guidedObservationSSH{snapshot: guidedObservationSnapshot{binding: recoveryTargetSessionBinding{Direct: true}}, trust: trust}
	transport := &recheckTestTransport{trustCheck: ssh.VerifyTrust}
	observer := guidedWireObserver{transport: transport}
	validations := 0
	revalidate := func(context.Context) error {
		validations++
		if validations == 7 {
			return os.WriteFile(knownHosts, []byte("revoked\n"), 0600)
		}
		return nil
	}
	if _, err := observer.observe(context.Background(), recheckTestWire("web"), revalidate); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.observe(context.Background(), recheckTestWire("worker"), revalidate); !errors.Is(err, ErrRecoveryAPIConflict) {
		t.Fatalf("changed host trust accepted before dispatch: %v", err)
	}
	if !transport.unsafe || transport.starts != 1 {
		t.Fatalf("unsafe=%v starts=%d", transport.unsafe, transport.starts)
	}
}

func TestGuidedRecheckAutoAcceptUsesSeparateRegisteredConnections(t *testing.T) {
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	if !guidedObservationSeparateConnections(false) {
		t.Fatal("registered target with auto-accept must use individual connections")
	}
	if guidedObservationSeparateConnections(true) {
		t.Fatal("direct target must retain strict shared connection")
	}
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	if guidedObservationSeparateConnections(false) {
		t.Fatal("permissive target should not require separate connections")
	}
}

func TestGuidedRecheckRegisteredPermissiveModeDoesNotRequireKnownHosts(t *testing.T) {
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "false")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", filepath.Join(t.TempDir(), "absent"))
	trust, err := captureGuidedObservationTrust(false)
	if err != nil || trust.strict {
		t.Fatalf("permissive registered target: trust=%+v error=%v", trust, err)
	}
}

func TestGuidedRecheckRejectsChangedRootAfterObservation(t *testing.T) {
	transport := &recheckTestTransport{rootErrAt: 2}
	observer := guidedWireObserver{transport: transport}
	_, err := observer.observe(context.Background(), recheckTestWire("web"), func(context.Context) error { return nil })
	if !errors.Is(err, ErrRecoveryAPIConflict) || transport.starts != 1 {
		t.Fatalf("post-observation root change: starts=%d error=%v", transport.starts, err)
	}
}

func TestGuidedRecheckInvalidatesMalformedResponse(t *testing.T) {
	transport := &recheckTestTransport{response: []byte(`{"schema_version":1,"unexpected":true}`)}
	observer := guidedWireObserver{transport: transport}
	for _, service := range []string{"web", "worker"} {
		if _, err := observer.observe(context.Background(), recheckTestWire(service), func(context.Context) error { return nil }); err == nil {
			t.Fatalf("%s accepted malformed response", service)
		}
	}
	if !transport.unsafe || transport.stages != 1 || transport.starts != 1 {
		t.Fatalf("unsafe=%v stages=%d starts=%d", transport.unsafe, transport.stages, transport.starts)
	}
}

func TestGuidedRecheckRevalidatesImmediatelyBeforeEachStart(t *testing.T) {
	transport := &recheckTestTransport{}
	observer := guidedWireObserver{transport: transport}
	validations := 0
	revalidate := func(context.Context) error {
		validations++
		if validations == 7 { // Second service, immediately before dispatch.
			return ErrRecoveryAPIConflict
		}
		return nil
	}
	if _, err := observer.observe(context.Background(), recheckTestWire("web"), revalidate); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.observe(context.Background(), recheckTestWire("worker"), revalidate); err == nil {
		t.Fatal("dispatched after authorization changed")
	}
	if transport.stages != 1 || transport.starts != 1 {
		t.Fatalf("stages=%d starts=%d", transport.stages, transport.starts)
	}
}
