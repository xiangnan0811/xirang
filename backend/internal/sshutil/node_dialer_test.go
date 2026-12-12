package sshutil

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"

	"golang.org/x/crypto/ssh"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var nodeDialerTestDBSequence atomic.Uint64

func TestNodeDialerLoadsManagedKeyFromDBAndAuditsRepositoryPurpose(t *testing.T) {
	db := setupNodeDialerDB(t)
	key := model.SSHKey{
		Name:            "provider-reader-key",
		PrivateKey:      nodeDialerTestPrivateKey(t),
		AllowedPurposes: PurposeRepositoryProbe,
		AllowedNodeIDs:  "7",
	}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{ID: 7, Host: "example.invalid", Port: 22, Username: "reader", AuthType: "key", SSHKeyID: &key.ID}
	dialer := NewNodeDialer(db)
	dialCalled := false
	dialer.hostKeyResolver = func() (ssh.HostKeyCallback, error) { return ssh.InsecureIgnoreHostKey(), nil }
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		dialCalled = true
		return nil, nil
	}
	_, err := dialer.Dial(context.Background(), node, PurposeRepositoryProbe, DialAuditContext{Action: "repository.probe", CorrelationID: "corr-1", UserID: 1, Username: "admin", Role: "admin"})
	if err != nil || !dialCalled {
		t.Fatalf("Dial err=%v called=%v", err, dialCalled)
	}
	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "repository.probe").First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if event.Purpose != PurposeRepositoryProbe || event.CredentialKind != "ssh_key" || event.CredentialSource == "" || !strings.Contains(event.Metadata, "corr-1") {
		t.Fatalf("unsafe or incomplete credential audit: %+v", event)
	}
}

func TestNodeDialerWrongPurposeStopsBeforeNetworkAndLastUsedMutation(t *testing.T) {
	db := setupNodeDialerDB(t)
	key := model.SSHKey{Name: "probe-only", PrivateKey: nodeDialerTestPrivateKey(t), AllowedPurposes: PurposeRepositoryProbe, AllowedNodeIDs: "9"}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{ID: 9, Host: "example.invalid", AuthType: "key", SSHKeyID: &key.ID}
	dialer := NewNodeDialer(db)
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		t.Fatal("network dial must not run")
		return nil, nil
	}
	if _, err := dialer.Dial(context.Background(), node, PurposeRepositoryRead, DialAuditContext{Action: "repository.read"}); err == nil {
		t.Fatal("wrong-purpose key accepted")
	}
	var persisted model.SSHKey
	if err := db.First(&persisted, key.ID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.LastUsedAt != nil {
		t.Fatalf("blocked key last_used_at mutated: %v", persisted.LastUsedAt)
	}
}

func TestNodeDialerSanitizesDependencyErrors(t *testing.T) {
	dialer := NewNodeDialer(nil)
	dialer.buildAuth = func(model.Node, *gorm.DB, string) ([]ssh.AuthMethod, ResolvedCredential, error) {
		return nil, ResolvedCredential{Kind: "password", Source: "node.password"}, errors.New("FAKE_PASSWORD_FOR_TEST_ONLY")
	}
	_, err := dialer.Dial(context.Background(), model.Node{ID: 1}, PurposeRepositoryList, DialAuditContext{Action: "repository.list"})
	if err == nil || strings.Contains(err.Error(), "FAKE_PASSWORD_FOR_TEST_ONLY") {
		t.Fatalf("dependency error leaked: %v", err)
	}
}

func TestPreparedDialObservesRawFailureBeforeRedaction(t *testing.T) {
	db := setupNodeDialerDB(t)
	dialer := NewNodeDialer(db)
	const canary = "private-network-diagnostic"
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		return nil, fmt.Errorf("%s: %w", canary, syscall.ECONNREFUSED)
	}
	observed := false
	_, err := dialer.DialWithPreparedAuthObserved(context.Background(), model.Node{ID: 7, Host: "example.invalid"}, PurposeRecoveryWrite,
		DialAuditContext{}, []ssh.AuthMethod{ssh.Password("fixture")}, ResolvedCredential{Kind: "password", Source: "node.password"}, ssh.InsecureIgnoreHostKey(),
		func(elapsed time.Duration, raw error) {
			observed = elapsed >= 0 && errors.Is(raw, syscall.ECONNREFUSED)
		})
	if !observed || err == nil || errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(err.Error(), canary) {
		t.Fatalf("observed=%v public error=%v", observed, err)
	}
	var event model.CredentialAuditEvent
	if err := db.Where("node_id = ?", 7).First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(event.ErrorMessage, canary) || strings.Contains(event.Metadata, canary) {
		t.Fatal("raw dial failure leaked to credential audit")
	}
}

func TestNodeDialerAttemptSupportsTaskPurposeForCompatibilityCallers(t *testing.T) {
	dialer := NewNodeDialer(nil)
	wantClient := &ssh.Client{}
	dialer.buildAuth = func(_ model.Node, db *gorm.DB, purpose string) ([]ssh.AuthMethod, ResolvedCredential, error) {
		if db != nil || purpose != PurposeTaskCommand {
			t.Fatalf("unexpected shared dial inputs: db=%v purpose=%q", db, purpose)
		}
		return []ssh.AuthMethod{ssh.Password("FAKE_PASSWORD_FOR_TEST_ONLY")}, ResolvedCredential{Kind: "password", Source: "node.password"}, nil
	}
	dialer.hostKeyResolver = func() (ssh.HostKeyCallback, error) { return ssh.InsecureIgnoreHostKey(), nil }
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		return wantClient, nil
	}

	client, attempt, err := dialer.DialAttempt(context.Background(), model.Node{ID: 7, AuthType: "password"}, PurposeTaskCommand)
	if err != nil || client != wantClient {
		t.Fatalf("DialAttempt client=%p err=%v", client, err)
	}
	if attempt.Stage != NodeDialStageDial || attempt.Credential.Kind != "password" || attempt.Credential.Source != "node.password" {
		t.Fatalf("DialAttempt metadata=%+v", attempt)
	}
}

func TestNodeDialerAuditsTaskBackupWithTaskRunID(t *testing.T) {
	db := setupNodeDialerDB(t)
	key := model.SSHKey{
		Name:            "task-backup-key",
		PrivateKey:      nodeDialerTestPrivateKey(t),
		AllowedPurposes: PurposeTaskBackup,
		AllowedNodeIDs:  "11",
	}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	taskID := uint(51)
	taskRunID := uint(52)
	dialer := NewNodeDialer(db)
	dialer.hostKeyResolver = func() (ssh.HostKeyCallback, error) { return ssh.InsecureIgnoreHostKey(), nil }
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		return nil, nil
	}
	_, err := dialer.Dial(context.Background(), model.Node{ID: 11, Host: "example.invalid", AuthType: "key", SSHKeyID: &key.ID}, PurposeTaskBackup, DialAuditContext{
		Action: "task.credential.use", CorrelationID: "corr.publication-52", UserID: 7, Username: "operator", Role: "operator", TaskID: &taskID, TaskRunID: &taskRunID,
	})
	if err != nil {
		t.Fatalf("dial task backup: %v", err)
	}
	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "task.credential.use").First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if event.Purpose != PurposeTaskBackup || event.TaskID == nil || *event.TaskID != taskID || event.TaskRunID == nil || *event.TaskRunID != taskRunID || !strings.Contains(event.Metadata, "corr.publication-52") {
		t.Fatalf("task backup credential audit=%+v", event)
	}
}

func TestNodeDialerAuditsPurposeExactRecoverySessions(t *testing.T) {
	tests := []struct {
		name    string
		purpose string
		action  string
	}{
		{name: "preflight", purpose: PurposeRecoveryPreflight, action: "recovery_preflight"},
		{name: "write", purpose: PurposeRecoveryWrite, action: "recovery_execute"},
		{name: "verify", purpose: PurposeRecoveryVerify, action: "recovery_verify"},
		{name: "result read", purpose: PurposeRecoveryResultRead, action: "recovery_result_download"},
		{name: "cleanup", purpose: PurposeRecoveryCleanup, action: "recovery_cleanup"},
		{name: "reconcile", purpose: PurposeRecoveryReconcile, action: "recovery_reconcile"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			db := setupNodeDialerDB(t)
			dialer := NewNodeDialer(db)
			dialer.buildAuth = func(_ model.Node, gotDB *gorm.DB, purpose string) ([]ssh.AuthMethod, ResolvedCredential, error) {
				if gotDB != db || purpose != testCase.purpose {
					t.Fatalf("build auth inputs db=%p purpose=%q, want db=%p purpose=%q", gotDB, purpose, db, testCase.purpose)
				}
				return []ssh.AuthMethod{ssh.Password("FAKE_PASSWORD_FOR_TEST_ONLY")}, ResolvedCredential{
					Kind: "password", Source: "node.password",
				}, nil
			}
			dialer.hostKeyResolver = func() (ssh.HostKeyCallback, error) { return ssh.InsecureIgnoreHostKey(), nil }
			dialCalled := false
			dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
				dialCalled = true
				return nil, nil
			}
			jobID := strings.Repeat("a", 32)
			_, err := dialer.Dial(context.Background(), model.Node{ID: 17, Host: "example.invalid"}, testCase.purpose, DialAuditContext{
				Action: testCase.action, CorrelationID: jobID, UserID: 7, Username: "admin", Role: "admin",
			})
			if err != nil || !dialCalled {
				t.Fatalf("Dial() error = %v, dial called = %t", err, dialCalled)
			}
			var event model.CredentialAuditEvent
			if err := db.Where("action = ?", testCase.action).First(&event).Error; err != nil {
				t.Fatalf("load recovery credential audit: %v", err)
			}
			if event.Purpose != testCase.purpose || event.NodeID == nil || *event.NodeID != 17 ||
				!strings.Contains(event.Metadata, jobID) {
				t.Fatalf("recovery credential audit = %+v", event)
			}
		})
	}
}

func TestNodeDialerRejectsRecoveryReconcileAuditActionMismatchBeforeNetwork(t *testing.T) {
	dialer := NewNodeDialer(nil)
	dialer.buildAuth = func(model.Node, *gorm.DB, string) ([]ssh.AuthMethod, ResolvedCredential, error) {
		t.Fatal("reconcile audit action mismatch must stop before auth")
		return nil, ResolvedCredential{}, nil
	}
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		t.Fatal("reconcile audit action mismatch must stop before network")
		return nil, nil
	}
	_, err := dialer.Dial(context.Background(), model.Node{ID: 1}, PurposeRecoveryReconcile, DialAuditContext{Action: PurposeRecoveryCleanup})
	if err == nil {
		t.Fatal("mismatched reconcile audit action unexpectedly accepted")
	}
}

func TestNodeDialerRejectsRecoveryPurposeAuditActionMismatchBeforeNetwork(t *testing.T) {
	dialer := NewNodeDialer(nil)
	dialer.buildAuth = func(model.Node, *gorm.DB, string) ([]ssh.AuthMethod, ResolvedCredential, error) {
		t.Fatal("audit action mismatch must stop before auth")
		return nil, ResolvedCredential{}, nil
	}
	dialer.dial = func(context.Context, string, string, []ssh.AuthMethod, ssh.HostKeyCallback) (*ssh.Client, error) {
		t.Fatal("audit action mismatch must stop before network")
		return nil, nil
	}
	_, err := dialer.Dial(context.Background(), model.Node{ID: 1}, PurposeRecoveryWrite, DialAuditContext{Action: "recovery_cleanup"})
	if err == nil {
		t.Fatal("mismatched recovery audit action unexpectedly accepted")
	}
}

func TestNilNodeDialerFailsClosedWithoutPanic(t *testing.T) {
	var dialer *NodeDialer
	_, err := dialer.Dial(context.Background(), model.Node{ID: 1}, PurposeRepositoryProbe, DialAuditContext{Action: "repository.probe"})
	if err == nil {
		t.Fatal("nil NodeDialer unexpectedly succeeded")
	}
}

func TestNodeDialerPreparedAuthAuditsCapturedCredential(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fail       bool
		withClient bool
		outcome    string
	}{
		{name: "success", withClient: true, outcome: "success"},
		{name: "failure", fail: true, outcome: "failure"},
		{name: "missing client", outcome: "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupNodeDialerDB(t)
			key := model.SSHKey{Name: "captured-key", PrivateKey: nodeDialerTestPrivateKey(t)}
			if err := db.Create(&key).Error; err != nil {
				t.Fatal(err)
			}
			credential := ResolvedCredential{Kind: "ssh_key", Source: "ssh_key_id=" + strconv.FormatUint(uint64(key.ID), 10), KeyID: &key.ID}
			dialer := NewNodeDialer(db)
			dialer.buildAuth = func(model.Node, *gorm.DB, string) ([]ssh.AuthMethod, ResolvedCredential, error) {
				t.Fatal("prepared credential was resolved again")
				return nil, ResolvedCredential{}, nil
			}
			dialer.dial = func(_ context.Context, address, user string, auth []ssh.AuthMethod, callback ssh.HostKeyCallback) (*ssh.Client, error) {
				if address != "example.invalid:22" || user != "reader" || len(auth) != 1 || callback == nil {
					t.Fatalf("unexpected prepared dial: %q %q", address, user)
				}
				if tc.fail {
					return nil, errors.New("FAKE_SECRET_REMOTE_ERROR")
				}
				if tc.withClient {
					return &ssh.Client{}, nil
				}
				return nil, nil
			}
			_, err := dialer.DialWithPreparedAuth(context.Background(), model.Node{ID: 17, Host: "example.invalid", Username: "reader"}, PurposeRecoveryPreflight, DialAuditContext{}, []ssh.AuthMethod{ssh.Password("FAKE_SECRET_AUTH")}, credential, ssh.InsecureIgnoreHostKey())
			if (err != nil) != tc.fail || (err != nil && strings.Contains(err.Error(), "FAKE_SECRET")) {
				t.Fatalf("unsanitized or unexpected error: %v", err)
			}
			var event model.CredentialAuditEvent
			if err := db.Where("action = ?", "recovery_preflight").First(&event).Error; err != nil {
				t.Fatal(err)
			}
			if event.Outcome != tc.outcome || event.Purpose != PurposeRecoveryPreflight || event.SSHKeyID == nil || *event.SSHKeyID != key.ID || strings.Contains(fmt.Sprintf("%+v", event), "FAKE_SECRET") {
				t.Fatalf("unexpected audit: %+v", event)
			}
			var persisted model.SSHKey
			if err := db.First(&persisted, key.ID).Error; err != nil {
				t.Fatal(err)
			}
			if (persisted.LastUsedAt != nil) != tc.withClient {
				t.Fatalf("unexpected captured key accounting: %v", persisted.LastUsedAt)
			}
		})
	}
}

func setupNodeDialerDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_DATA_ENCRYPTION_KEY_FOR_TEST_ONLY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "-" + strconv.FormatUint(nodeDialerTestDBSequence.Add(1), 10) + "?mode=memory&cache=shared&_loc=UTC"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SSHKey{}, &model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func nodeDialerTestPrivateKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}
