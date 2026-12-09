package recovery

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xirang/backend/internal/model"
	"xirang/backend/internal/secure"
	"xirang/backend/internal/settings"
	"xirang/backend/internal/sshutil"

	"golang.org/x/crypto/ssh"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func guidedCredentialDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATA_ENCRYPTION_KEY", "FAKE_GUIDED_CREDENTIAL_TEST_KEY")
	secure.ResetForTesting()
	t.Cleanup(secure.ResetForTesting)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "credentials.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Node{}, &model.SSHKey{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func guidedCredentialPrivateKey(t *testing.T) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func guidedCapture(t *testing.T, db *gorm.DB, nodeID uint) (guidedCredentialCandidate, error) {
	t.Helper()
	var candidate guidedCredentialCandidate
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		candidate, err = captureGuidedCredentialCandidateTx(context.Background(), tx, nodeID, TargetPurposePreflight, time.Now().UTC())
		return err
	})
	return candidate, err
}

func TestGuidedCredentialCandidateSupportsNormalNodeAuth(t *testing.T) {
	for _, mode := range []string{"password", "inline-key", "managed-key"} {
		t.Run(mode, func(t *testing.T) {
			db := guidedCredentialDB(t)
			secret := "FAKE_PASSWORD_GUIDED_CREDENTIAL_ONLY"
			node := model.Node{ID: 17, Name: "guided", Host: "target.invalid", Username: "user", BackupDir: "guided", Tags: "prod"}
			var keyID uint
			switch mode {
			case "password":
				node.AuthType, node.Password = "password", secret
			case "inline-key":
				secret = guidedCredentialPrivateKey(t)
				node.AuthType, node.PrivateKey = "key", secret
			case "managed-key":
				secret = guidedCredentialPrivateKey(t)
				key := model.SSHKey{ID: 31, Name: "guided-key", PrivateKey: secret, AllowedPurposes: guidedRequiredPurposes(), AllowedNodeIDs: "17,18", AllowedNodeTags: "prod"}
				if err := db.Create(&key).Error; err != nil {
					t.Fatal(err)
				}
				keyID = key.ID
				node.AuthType, node.SSHKeyID = "key", &keyID
			}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			candidate, err := guidedCapture(t, db, node.ID)
			if err != nil || len(candidate.auth) == 0 || candidate.revisions.NodeRevision == "" || candidate.revisions.CredentialRevision == "" {
				t.Fatalf("capture failed: %v", err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error { return candidate.revalidateTx(context.Background(), tx, time.Now().UTC()) }); err != nil {
				t.Fatalf("unchanged credential revalidation: %v", err)
			}
			encoded, err := json.Marshal(struct{ Candidate guidedCredentialCandidate }{Candidate: candidate})
			if err != nil || strings.Contains(string(encoded), secret) || strings.Contains(fmt.Sprint(candidate), secret) || strings.Contains(fmt.Sprintf("%#v", candidate), secret) || strings.Contains(candidate.revisions.CredentialRevision, secret) {
				t.Fatal("candidate exposed its credential")
			}
			if keyID != 0 {
				var key model.SSHKey
				if err := db.First(&key, keyID).Error; err != nil || key.LastUsedAt != nil {
					t.Fatalf("read-only capture changed last used: %v", err)
				}
			}
		})
	}
}

func TestGuidedCredentialSecretChangesInvalidateCandidate(t *testing.T) {
	for _, mode := range []string{"password", "inline-key", "managed-key"} {
		t.Run(mode, func(t *testing.T) {
			db := guidedCredentialDB(t)
			node := model.Node{ID: 17, Name: "guided", Host: "target.invalid", Username: "user", BackupDir: "guided"}
			var keyID uint
			switch mode {
			case "password":
				node.AuthType, node.Password = "password", "first-password"
			case "inline-key":
				node.AuthType, node.PrivateKey = "key", guidedCredentialPrivateKey(t)
			case "managed-key":
				key := model.SSHKey{ID: 31, Name: "guided-key", PrivateKey: guidedCredentialPrivateKey(t)}
				if err := db.Create(&key).Error; err != nil {
					t.Fatal(err)
				}
				keyID = key.ID
				node.AuthType, node.SSHKeyID = "key", &keyID
			}
			if err := db.Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			candidate, err := guidedCapture(t, db, node.ID)
			if err != nil {
				t.Fatal(err)
			}
			value := "second-password"
			if mode != "password" {
				value = guidedCredentialPrivateKey(t)
			}
			encrypted, err := secure.EncryptString(value)
			if err != nil {
				t.Fatal(err)
			}
			if keyID != 0 {
				err = db.Model(&model.SSHKey{}).Where("id = ?", keyID).UpdateColumn("private_key", encrypted).Error
			} else {
				column := "password"
				if mode == "inline-key" {
					column = "private_key"
				}
				err = db.Model(&model.Node{}).Where("id = ?", node.ID).UpdateColumn(column, encrypted).Error
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error { return candidate.revalidateTx(context.Background(), tx, time.Now().UTC()) }); !errors.Is(err, ErrRecoveryTargetChanged) {
				t.Fatalf("changed credential error: %v", err)
			}
		})
	}
}

func TestGuidedCredentialPersistedPlanRequiresExactProvenance(t *testing.T) {
	db := guidedCredentialDB(t)
	if err := db.AutoMigrate(&model.BackupAssetRecoveryPlan{}, &model.BackupAssetGuidedTarget{}); err != nil {
		t.Fatal(err)
	}
	node := model.Node{ID: 17, Name: "guided", Host: "target.invalid", Username: "user", AuthType: "password", Password: "secret", BackupDir: "guided"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	candidate, err := guidedCapture(t, db, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	planID := strings.Repeat("a", 32)
	rootID := "guided-" + strings.Repeat("b", 25)
	rootDigest, err := settings.RecoveryTargetRootLocatorDigest(node.ID, rootID, "/srv")
	if err != nil {
		t.Fatal(err)
	}
	plan := model.BackupAssetRecoveryPlan{
		ID: planID, Endpoint: GuidedPlanEndpoint, TargetMode: string(TargetModeIsolated),
		ConflictPolicy: string(ConflictFailOnConflict), TargetNodeID: node.ID, TargetRootID: rootID,
		EncryptedTargetRootLocator: "/srv", RootLocatorDigest: rootDigest,
		TargetBaseRevision: candidate.revisions.NodeRevision, CredentialScopeRevision: candidate.revisions.CredentialRevision,
		PreflightExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	target := model.BackupAssetGuidedTarget{PlanID: planID, TargetNodeID: node.ID, TargetRootID: rootID, EncryptedLeaf: "restored", ParentDevice: 1, ParentInode: 2, ParentMountID: 3, CreatedAt: time.Now().UTC()}
	if err := db.Create(&target).Error; err != nil {
		t.Fatal(err)
	}
	resolve := func(planID string, nodeID uint, purpose TargetPurpose) error {
		return db.Transaction(func(tx *gorm.DB) error {
			_, err := capturePersistedGuidedCredentialTx(context.Background(), tx, planID, nodeID, purpose, time.Now().UTC())
			return err
		})
	}
	if err := resolve(planID, node.ID, TargetPurposeWrite); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	if err := resolve(planID, node.ID+1, TargetPurposeWrite); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("other node accepted: %v", err)
	}
	if err := resolve(strings.Repeat("c", 32), node.ID, TargetPurposeWrite); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("other plan accepted: %v", err)
	}
	if err := db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", planID).UpdateColumn("endpoint", "generic").Error; err != nil {
		t.Fatal(err)
	}
	if err := resolve(planID, node.ID, TargetPurposeWrite); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("generic plan accepted: %v", err)
	}
	if err := db.Model(&model.BackupAssetRecoveryPlan{}).Where("id = ?", planID).UpdateColumn("endpoint", GuidedPlanEndpoint).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&target).Error; err != nil {
		t.Fatal(err)
	}
	if err := resolve(planID, node.ID, TargetPurposeWrite); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("missing scoped companion accepted: %v", err)
	}
}

func TestGuidedCredentialCandidateRejectsScopeAndDrift(t *testing.T) {
	db := guidedCredentialDB(t)
	secret := guidedCredentialPrivateKey(t)
	key := model.SSHKey{ID: 31, Name: "guided-key", PrivateKey: secret, AllowedPurposes: guidedRequiredPurposes(), AllowedNodeIDs: "17", AllowedNodeTags: "prod"}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{ID: 17, Name: "guided", Host: "target.invalid", Username: "user", AuthType: "key", SSHKeyID: &key.ID, Tags: "prod", BackupDir: "guided"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	candidate, err := guidedCapture(t, db, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, column string
		value        any
	}{
		{"purpose", "allowed_purposes", sshutil.PurposeRecoveryWrite},
		{"node", "allowed_node_ids", "18"},
		{"tag", "allowed_node_tags", "other"},
		{"disabled", "disabled", true},
		{"expired", "expires_at", time.Now().Add(-time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.Model(&model.SSHKey{}).Where("id = ?", key.ID).UpdateColumn(tc.column, tc.value).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := guidedCapture(t, db, node.ID); !errors.Is(err, ErrRecoveryTargetUnavailable) {
				t.Fatalf("scope accepted: %v", err)
			}
			if err := db.Transaction(func(tx *gorm.DB) error { return candidate.revalidateTx(context.Background(), tx, time.Now().UTC()) }); err == nil {
				t.Fatal("changed scope revalidated")
			}
			original := map[string]any{"allowed_purposes": guidedRequiredPurposes(), "allowed_node_ids": "17", "allowed_node_tags": "prod", "disabled": false, "expires_at": nil}
			if err := db.Model(&model.SSHKey{}).Where("id = ?", key.ID).Updates(original).Error; err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := db.Model(&model.Node{}).Where("id = ?", node.ID).UpdateColumn("username", "different-user").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return candidate.revalidateTx(context.Background(), tx, time.Now().UTC()) }); !errors.Is(err, ErrRecoveryTargetChanged) {
		t.Fatalf("username drift error: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		_, err := captureGuidedCredentialCandidateTx(context.Background(), tx, node.ID, TargetPurposeWrite, time.Now().UTC())
		return err
	}); !errors.Is(err, ErrRecoveryTargetUnavailable) {
		t.Fatalf("create candidate allowed write purpose: %v", err)
	}
}

func guidedRequiredPurposes() string {
	return strings.Join([]string{sshutil.PurposeRecoveryPreflight, sshutil.PurposeRecoveryWrite, sshutil.PurposeRecoveryVerify, sshutil.PurposeRecoveryCleanup}, ",")
}

func TestGuidedCredentialRequiresEveryWorkerPurpose(t *testing.T) {
	db := guidedCredentialDB(t)
	key := model.SSHKey{ID: 31, Name: "guided-key", PrivateKey: guidedCredentialPrivateKey(t), AllowedNodeIDs: "17", AllowedNodeTags: "prod"}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{ID: 17, Name: "guided", Host: "target.invalid", Username: "user", AuthType: "key", SSHKeyID: &key.ID, Tags: "prod"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	purposes := strings.Split(guidedRequiredPurposes(), ",")
	for i, missing := range purposes {
		t.Run(missing, func(t *testing.T) {
			allowed := append([]string{}, purposes[:i]...)
			allowed = append(allowed, purposes[i+1:]...)
			if err := db.Model(&model.SSHKey{}).Where("id = ?", key.ID).UpdateColumn("allowed_purposes", strings.Join(allowed, ",")).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := guidedCapture(t, db, node.ID); !errors.Is(err, ErrRecoveryTargetUnavailable) {
				t.Fatalf("missing %s accepted: %v", missing, err)
			}
		})
	}
	if err := db.Model(&model.SSHKey{}).Where("id = ?", key.ID).UpdateColumn("allowed_purposes", guidedRequiredPurposes()).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := guidedCapture(t, db, node.ID); err != nil {
		t.Fatalf("all worker purposes rejected: %v", err)
	}
}

func TestGuidedCredentialDialAccountsAfterSnapshotTransaction(t *testing.T) {
	db := guidedCredentialDB(t)
	if err := db.AutoMigrate(&model.CredentialAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	addr := listener.Addr().(*net.TCPAddr)
	previousUse := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	privateKey := guidedCredentialPrivateKey(t)
	key := model.SSHKey{ID: 31, Name: "guided-key", PrivateKey: privateKey, AllowedPurposes: guidedRequiredPurposes(), LastUsedAt: &previousUse}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{ID: 17, Name: "guided", Host: "127.0.0.1", Port: addr.Port, Username: "user", AuthType: "key", SSHKeyID: &key.ID}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	candidate, err := guidedCapture(t, db, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dialGuidedCredential(context.Background(), candidate, ssh.InsecureIgnoreHostKey()); err == nil {
		t.Fatal("closed SSH connection succeeded")
	}
	var persisted model.SSHKey
	if err := db.First(&persisted, key.ID).Error; err != nil || persisted.LastUsedAt == nil || !persisted.LastUsedAt.Equal(previousUse) {
		t.Fatalf("failed dial changed last_used_at: key=%+v error=%v", persisted.LastUsedAt, err)
	}
	var event model.CredentialAuditEvent
	if err := db.Where("action = ?", "recovery_preflight").First(&event).Error; err != nil || event.Outcome != "failure" || event.SSHKeyID == nil || *event.SSHKeyID != key.ID {
		t.Fatalf("post-transaction audit failed: %v", err)
	}
	clientSigner, err := ssh.ParsePrivateKey([]byte(privateKey))
	if err != nil {
		t.Fatal(err)
	}
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, publicKey ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() != "user" || !bytes.Equal(publicKey.Marshal(), clientSigner.PublicKey().Marshal()) {
			return nil, errors.New("unexpected SSH credential")
		}
		return nil, nil
	}}
	serverConfig.AddHostKey(hostSigner)
	serverResult := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		server, channels, requests, err := ssh.NewServerConn(conn, serverConfig)
		serverResult <- err
		if err != nil {
			return
		}
		defer func() { _ = server.Close() }()
		go ssh.DiscardRequests(requests)
		for channel := range channels {
			_ = channel.Reject(ssh.Prohibited, "credential test does not open channels")
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now().UTC()
	client, err := dialGuidedCredential(ctx, candidate, ssh.InsecureIgnoreHostKey())
	if err != nil || client == nil {
		t.Fatalf("authenticated dial failed: %v", err)
	}
	defer func() { _ = client.Close() }()
	if err := <-serverResult; err != nil {
		t.Fatalf("SSH server handshake: %v", err)
	}
	if err := db.First(&persisted, key.ID).Error; err != nil || persisted.LastUsedAt == nil || persisted.LastUsedAt.Before(started) {
		t.Fatalf("successful dial did not record usage: key=%+v error=%v", persisted.LastUsedAt, err)
	}
	if !persisted.UpdatedAt.Equal(key.UpdatedAt) {
		t.Fatalf("accounting changed key revision timestamp: before=%v after=%v", key.UpdatedAt, persisted.UpdatedAt)
	}
	event = model.CredentialAuditEvent{}
	if err := db.Where("action = ? AND outcome = ?", "recovery_preflight", "success").First(&event).Error; err != nil || event.SSHKeyID == nil || *event.SSHKeyID != key.ID {
		t.Fatalf("successful dial audit failed: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return candidate.revalidateTx(context.Background(), tx, time.Now().UTC()) }); err != nil {
		t.Fatalf("accounting changed credential revision: %v", err)
	}
}
