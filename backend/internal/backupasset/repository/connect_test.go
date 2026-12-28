package repository

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/model"

	"gorm.io/gorm"
)

type typedAssetAuditWriterSpy struct {
	input backupasset.AuditEventInput
	err   error
}

type catalogWakeRequesterSpy struct {
	calls  atomic.Int64
	accept bool
}

func (spy *catalogWakeRequesterSpy) TryWake() bool {
	spy.calls.Add(1)
	return spy.accept
}

func TestSetCatalogWakeRejectsTypedNilRequester(t *testing.T) {
	service := &Service{}
	var requester *catalogWakeRequesterSpy

	if err := service.SetCatalogWake(requester); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("typed-nil Catalog wake error=%v, want invalid state", err)
	}
	if service.catalogWake != nil {
		t.Fatal("typed-nil Catalog wake requester was retained")
	}
}

func TestSetCatalogWakeRejectsDuplicateWiringAndKeepsOriginal(t *testing.T) {
	service := &Service{}
	first := &catalogWakeRequesterSpy{accept: true}
	second := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(first); err != nil {
		t.Fatal(err)
	}

	if err := service.SetCatalogWake(second); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("duplicate Catalog wake error=%v, want invalid state", err)
	}
	service.requestCatalogWake()
	if got := first.calls.Load(); got != 1 {
		t.Fatalf("original Catalog wake calls=%d want=1", got)
	}
	if got := second.calls.Load(); got != 0 {
		t.Fatalf("duplicate Catalog wake calls=%d want=0", got)
	}
}

func (spy *typedAssetAuditWriterSpy) Write(_ context.Context, input backupasset.AuditEventInput) (model.BackupAssetAuditEvent, error) {
	spy.input = input
	return model.BackupAssetAuditEvent{}, spy.err
}

func TestAssetAuditSinkAdaptsFoundationWriter(t *testing.T) {
	writer := &typedAssetAuditWriterSpy{}
	sink := NewAssetAuditSink(writer)
	input := backupasset.AuditEventInput{Action: backupasset.AuditActionRepositoryConnect, Outcome: backupasset.AuditOutcomeSuccess, RepositoryID: strings.Repeat("a", 32)}
	if err := sink.Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if writer.input.Action != input.Action || writer.input.RepositoryID != input.RepositoryID {
		t.Fatalf("writer input=%+v", writer.input)
	}
}

func TestConnectFeatureDisabledTouchesNoDependencies(t *testing.T) {
	service, err := NewService(Dependencies{Foundation: backupasset.NewFoundationService(repositorySettings{"backup_assets.enabled": "false"})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: 1}, RequestContext{}); !errors.Is(err, backupasset.ErrCapabilityUnavailable) {
		t.Fatalf("disabled connect error=%v", err)
	}
}

func TestManualConnectAdmissionBeforeProbeAndAtCommit(t *testing.T) {
	for _, test := range []struct {
		name        string
		denyBefore  bool
		denyOnProbe bool
		wantProbes  int
		wantRows    int64
	}{
		{name: "blocked before probe", denyBefore: true},
		{name: "blocked during probe", denyOnProbe: true, wantProbes: 1},
		{name: "pending compatible maintenance", wantProbes: 1, wantRows: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newRepositoryTestDB(t)
			task := seedTask(t, db, "rsync", t.TempDir(), "")
			prober := scopedObservationProber(backupasset.ProviderRsync)
			probe := prober.probe
			denied := test.denyBefore
			prober.probe = func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
				observation, err := probe(binding)
				denied = test.denyOnProbe
				return observation, err
			}
			service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
			service.SetBusinessAdmission(func() (bool, error) { return false, nil }, func(_ context.Context, tx *gorm.DB) error {
				if tx == nil {
					t.Fatal("admission did not receive transaction")
				}
				if denied {
					return backupasset.ErrConflict
				}
				return nil
			})
			_, err := service.Connect(context.Background(), ConnectRequest{TaskID: task.ID}, RequestContext{})
			if test.wantRows == 0 && !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("connect error=%v, want conflict", err)
			}
			if test.wantRows != 0 && err != nil {
				t.Fatalf("maintenance connect: %v", err)
			}
			if prober.calls != test.wantProbes {
				t.Fatalf("probe calls=%d want=%d", prober.calls, test.wantProbes)
			}
			for modelType := range map[any]struct{}{
				&model.BackupRepository{}: {}, &model.RepositoryAccessBinding{}: {}, &model.TaskRepositoryLink{}: {}, &model.RecoveryPoint{}: {},
			} {
				var count int64
				if err := db.Model(modelType).Count(&count).Error; err != nil || count != test.wantRows {
					t.Fatalf("%T count=%d want=%d err=%v", modelType, count, test.wantRows, err)
				}
			}
		})
	}
}

func TestAutoConnectUsesOwnAdmissionWhenBusinessIsUnavailable(t *testing.T) {
	db := autoLinkIntegrationDB(t)
	task := seedTask(t, db, "rsync", t.TempDir(), "")
	if err := db.Preload("Node").First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	run := model.TaskRun{TaskID: task.ID, NodeIDSnapshot: task.NodeID, Status: model.TaskRunStatusSuccess, BackupGenerationState: model.TaskRunGenerationStateVerified, BackupConfigFingerprint: model.TaskRunBackupConfigFingerprint(task)}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	autoLinkIntegrationGrant(t, db, task.ID, 1)
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service, _ := autoLinkIntegrationService(t, db, backupasset.ProviderRsync, prober)
	service.SetBusinessAdmission(func() (bool, error) { return false, nil }, func(context.Context, *gorm.DB) error { return backupasset.ErrForbidden })
	if err := service.AutoConnect(context.Background()); err != nil {
		t.Fatalf("automatic connection: %v", err)
	}
	var count int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", task.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("automatic links=%d err=%v", count, err)
	}
}

func TestConnectRejectsArchivedTaskBeforeProviderProbe(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	archivedAt := time.Date(2026, 7, 13, 8, 0, 0, 0, time.UTC)
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("archived_at", archivedAt).Error; err != nil {
		t.Fatal(err)
	}
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrNotFound) {
		t.Fatalf("archived Task connect error=%v", err)
	}
	if prober.calls != 0 {
		t.Fatalf("archived Task reached Provider probe %d time(s)", prober.calls)
	}
}

func TestConnectRejectsTaskArchivedDuringProbeWithoutMutation(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	archivedAt := time.Date(2026, 8, 17, 9, 5, 0, 0, time.UTC)
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("archived_at", archivedAt).Error; err != nil {
			return provider.RepositoryObservation{}, err
		}
		identity, err := provider.DeriveScopedIdentity(binding.IdentitySalt, provider.ScopedIdentityDocument{
			Provider: binding.Provider, TaskID: binding.TaskID, NodeID: binding.NodeID, EndpointFacts: binding.EndpointFacts,
		})
		if err != nil {
			return provider.RepositoryObservation{}, err
		}
		return testObservation(binding.Provider, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("Task archived during probe connect error=%v", err)
	}
	for modelType := range map[any]struct{}{
		&model.BackupRepository{}: {}, &model.RepositoryAccessBinding{}: {}, &model.TaskRepositoryLink{}: {}, &model.RecoveryPoint{}: {},
	} {
		var count int64
		if err := db.Model(modelType).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%T count=%d want=0 err=%v", modelType, count, err)
		}
	}
}

func TestConnectRejectsTaskLinkDriftDuringProbeWithoutMutation(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	probeCalls := 0
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		probeCalls++
		if probeCalls == 2 {
			unlinkedAt := time.Date(2026, 8, 17, 9, 7, 0, 0, time.UTC)
			if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", taskEntity.ID).Updates(map[string]any{
				"unlinked_at": unlinkedAt,
				"updated_at":  unlinkedAt,
			}).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
		}
		identity, err := provider.DeriveScopedIdentity(binding.IdentitySalt, provider.ScopedIdentityDocument{
			Provider: binding.Provider, TaskID: binding.TaskID, NodeID: binding.NodeID, EndpointFacts: binding.EndpointFacts,
		})
		if err != nil {
			return provider.RepositoryObservation{}, err
		}
		return testObservation(binding.Provider, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("Task link changed during probe connect error=%v", err)
	}
	for modelType, want := range map[any]int64{
		&model.BackupRepository{}: 1, &model.RepositoryAccessBinding{}: 1, &model.TaskRepositoryLink{}: 1, &model.RecoveryPoint{}: 1,
	} {
		var count int64
		if err := db.Model(modelType).Count(&count).Error; err != nil || count != want {
			t.Fatalf("%T count=%d want=%d err=%v", modelType, count, want, err)
		}
	}
	var activeLinks int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("task_id = ? AND unlinked_at IS NULL", taskEntity.ID).Count(&activeLinks).Error; err != nil || activeLinks != 0 {
		t.Fatalf("active Task links=%d want=0 err=%v", activeLinks, err)
	}
}

func TestConnectRejectsProviderAndNodeDriftDuringProbeWithoutMutation(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(*gorm.DB, model.Task) error
	}{
		{
			name: "Task Provider",
			mutate: func(db *gorm.DB, taskEntity model.Task) error {
				return db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", "rclone").Error
			},
		},
		{
			name: "Node access lineage",
			mutate: func(db *gorm.DB, taskEntity model.Task) error {
				return db.Model(&model.Node{}).Where("id = ?", taskEntity.NodeID).Update("host", "drifted.example.invalid").Error
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db := newRepositoryTestDB(t)
			taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
			prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
				if err := testCase.mutate(db, taskEntity); err != nil {
					return provider.RepositoryObservation{}, err
				}
				identity, err := provider.DeriveScopedIdentity(binding.IdentitySalt, provider.ScopedIdentityDocument{
					Provider: binding.Provider, TaskID: binding.TaskID, NodeID: binding.NodeID, EndpointFacts: binding.EndpointFacts,
				})
				if err != nil {
					return provider.RepositoryObservation{}, err
				}
				return testObservation(binding.Provider, identity), nil
			}}
			service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)

			if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
				t.Fatalf("lineage drift connect error=%v", err)
			}
			for modelType := range map[any]struct{}{
				&model.BackupRepository{}: {}, &model.RepositoryAccessBinding{}: {}, &model.TaskRepositoryLink{}: {}, &model.RecoveryPoint{}: {},
			} {
				var count int64
				if err := db.Model(modelType).Count(&count).Error; err != nil || count != 0 {
					t.Fatalf("%T count=%d want=0 err=%v", modelType, count, err)
				}
			}
		})
	}
}

// These tests exercise an existing shared repository: the second task becomes
// eligible only after the first protected link has already been established.
func connectFirstBeforeFixtureTask(t *testing.T, service *Service, first, second model.Task, requestContext RequestContext) (ConnectResult, error) {
	t.Helper()
	if err := service.db.Model(&model.Task{}).Where("id = ?", second.ID).Update("archived_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	result, err := service.Connect(context.Background(), ConnectRequest{TaskID: first.ID}, requestContext)
	if restoreErr := service.db.Model(&model.Task{}).Where("id = ?", second.ID).Update("archived_at", nil).Error; restoreErr != nil {
		t.Fatal(restoreErr)
	}
	return result, err
}

func TestConnectResticRetainedReconnectUsesRequestedTaskAfterOwnerArchived(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstSecret := "FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"
	secondSecret := "FAKE_SECOND_RESTIC_PASSWORD_FOR_TEST_ONLY"
	firstHost, firstPort, firstUsername := "first-restic.example.invalid", 2201, "first-restic-reader"
	secondHost, secondPort, secondUsername := "second-restic.example.invalid", 2202, "second-restic-reader"
	firstPrivateKey := "FAKE_FIRST_RESTIC_SSH_PRIVATE_KEY_FOR_TEST_ONLY"
	secondPrivateKey := "FAKE_SECOND_RESTIC_SSH_PRIVATE_KEY_FOR_TEST_ONLY"
	firstTask := seedTask(t, db, "restic", "sftp:first@example.invalid:/repo-a", `{"repository_password":"`+firstSecret+`"}`)
	secondTask := seedTask(t, db, "restic", "sftp:second@example.invalid:/repo-b", `{"repository_password":"`+secondSecret+`"}`)
	firstKey := model.SSHKey{
		Name: "retained-reconnect-first-key", Username: firstUsername, KeyType: "auto",
		PrivateKey: firstPrivateKey, Fingerprint: "SHA256:retained-reconnect-first",
	}
	secondKey := model.SSHKey{
		Name: "retained-reconnect-second-key", Username: secondUsername, KeyType: "auto",
		PrivateKey: secondPrivateKey, Fingerprint: "SHA256:retained-reconnect-second",
	}
	for _, key := range []*model.SSHKey{&firstKey, &secondKey} {
		if err := db.Create(key).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.Node{}).Where("id = ?", firstTask.NodeID).Updates(map[string]any{
		"host": firstHost, "port": firstPort, "username": firstUsername,
		"auth_type": "key", "password": "", "private_key": "", "ssh_key_id": firstKey.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", secondTask.NodeID).Updates(map[string]any{
		"host": secondHost, "port": secondPort, "username": secondUsername,
		"auth_type": "key", "password": "", "private_key": "", "ssh_key_id": secondKey.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if firstTask.NodeID == secondTask.NodeID || firstTask.RsyncTarget == secondTask.RsyncTarget || firstSecret == secondSecret ||
		firstHost == secondHost || firstPort == secondPort || firstUsername == secondUsername ||
		firstKey.ID == secondKey.ID || firstPrivateKey == secondPrivateKey {
		t.Fatal("shared Restic reconnect fixture must use distinct Nodes, locators, secrets, hosts, ports, users, and managed keys")
	}
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("9", 64)
	mismatchIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("8", 64)
	var probed []provider.AccessBinding
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		probed = append(probed, binding)
		switch len(probed) {
		case 3:
			archivedAt := time.Date(2026, 8, 17, 9, 15, 0, 0, time.UTC)
			if err := db.Model(&model.Task{}).Where("id = ?", firstTask.ID).Update("archived_at", archivedAt).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
		case 4:
			return testObservation(backupasset.ProviderRestic, mismatchIdentity), nil
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)

	first, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{CorrelationID: "connect-restic-first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{CorrelationID: "connect-restic-second"})
	if err != nil || first.Repository.ID != second.Repository.ID {
		t.Fatalf("first=%+v second=%+v err=%v", first, second, err)
	}

	var beforeBinding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", first.Repository.ID, bindingStatusActive).First(&beforeBinding).Error; err != nil {
		t.Fatal(err)
	}
	beforeDocument, err := decodeBindingDocument(beforeBinding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if beforeDocument.TaskID != firstTask.ID || beforeDocument.NodeID != firstTask.NodeID || beforeDocument.Locator != firstTask.RsyncTarget || beforeDocument.Secret != firstSecret {
		t.Fatalf("active binding before requested reconnect=%+v", beforeDocument)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{CorrelationID: "connect-restic-retry"}); err != nil {
		t.Fatalf("requested Restic reconnect: %v", err)
	}
	if len(probed) != 3 {
		t.Fatalf("probe calls before identity mismatch=%d want=3", len(probed))
	}
	thirdProbe := probed[2]
	if thirdProbe.TaskID != secondTask.ID || thirdProbe.NodeID != secondTask.NodeID ||
		thirdProbe.Locator != secondTask.RsyncTarget || string(thirdProbe.Secret) != secondSecret {
		t.Fatalf("third probe access=%+v want requested Task access", thirdProbe)
	}
	runtimeAccess, ok := thirdProbe.AdapterData.(provider.ResticRuntimeAccess)
	if !ok || runtimeAccess.Command == nil {
		t.Fatalf("third probe runtime access=%+v", thirdProbe.AdapterData)
	}
	remoteNode := runtimeAccess.Command.Node
	if remoteNode.ID != secondTask.NodeID || remoteNode.Host != secondHost || remoteNode.Port != secondPort ||
		remoteNode.Username != secondUsername || remoteNode.AuthType != "key" ||
		remoteNode.Password != "" || remoteNode.PrivateKey != "" ||
		remoteNode.SSHKeyID == nil || *remoteNode.SSHKeyID != secondKey.ID ||
		remoteNode.SSHKey == nil || remoteNode.SSHKey.ID != secondKey.ID ||
		remoteNode.SSHKey.Username != secondUsername || remoteNode.SSHKey.PrivateKey != secondPrivateKey {
		t.Fatalf("third probe remote command node=%+v want second Task credentials", remoteNode)
	}
	if runtimeAccess.Command.Audit.TaskID == nil || *runtimeAccess.Command.Audit.TaskID != secondTask.ID {
		t.Fatalf("third probe audit=%+v want TaskID=%d", runtimeAccess.Command.Audit, secondTask.ID)
	}

	var afterBinding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", first.Repository.ID, bindingStatusActive).First(&afterBinding).Error; err != nil {
		t.Fatal(err)
	}
	afterDocument, err := decodeBindingDocument(afterBinding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if afterBinding.ID != beforeBinding.ID || afterDocument.TaskID != secondTask.ID || afterDocument.NodeID != secondTask.NodeID ||
		afterDocument.Locator != secondTask.RsyncTarget || afterDocument.Secret != secondSecret ||
		afterDocument.IdentitySalt != beforeDocument.IdentitySalt || afterDocument.NativeRepositoryID != strings.Repeat("9", 64) {
		t.Fatalf("active binding after requested reconnect=%+v", afterDocument)
	}
	var repositories, bindings, links int64
	if err := db.Model(&model.BackupRepository{}).Count(&repositories).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RepositoryAccessBinding{}).Count(&bindings).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.TaskRepositoryLink{}).Count(&links).Error; err != nil {
		t.Fatal(err)
	}
	if repositories != 1 || bindings != 1 || links != 2 {
		t.Fatalf("repositories=%d bindings=%d links=%d", repositories, bindings, links)
	}
	var repository model.BackupRepository
	if err := db.First(&repository, "id = ?", first.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	if repository.RepositoryIdentity == nil || *repository.RepositoryIdentity != identity {
		t.Fatalf("shared Restic repository identity=%v want=%q", repository.RepositoryIdentity, identity)
	}
	var beforeMismatchRepository model.BackupRepository
	if err := db.First(&beforeMismatchRepository, "id = ?", first.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	beforeMismatchBinding := afterBinding

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{CorrelationID: "connect-restic-mismatch"}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("mismatched native identity reconnect error=%v", err)
	}
	var afterMismatchRepository model.BackupRepository
	if err := db.First(&afterMismatchRepository, "id = ?", first.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	var afterMismatchBinding model.RepositoryAccessBinding
	if err := db.First(&afterMismatchBinding, "id = ?", beforeMismatchBinding.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterMismatchRepository, beforeMismatchRepository) || !reflect.DeepEqual(afterMismatchBinding, beforeMismatchBinding) {
		t.Fatalf("identity mismatch changed active repository/binding: repository before=%+v after=%+v binding before=%+v after=%+v", beforeMismatchRepository, afterMismatchRepository, beforeMismatchBinding, afterMismatchBinding)
	}
}

func TestConnectResticRetainedReconnectIgnoresOwnerAccessDrift(t *testing.T) {
	for _, driftKind := range []string{"node_access", "ssh_private_key"} {
		t.Run(driftKind, func(t *testing.T) {
			db := newRepositoryTestDB(t)
			firstTask := seedTask(t, db, "restic", "sftp:first@example.invalid:/repo-a", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
			secondTask := seedTask(t, db, "restic", "sftp:second@example.invalid:/repo-b", `{"repository_password":"FAKE_SECOND_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
			var keyID uint
			if driftKind == "ssh_private_key" {
				key := model.SSHKey{
					Name: "retained-probe-owner-key", Username: "reader", KeyType: "auto",
					PrivateKey: "FAKE_RETAINED_PROBE_PRIVATE_KEY_FOR_TEST_ONLY", Fingerprint: "SHA256:retained-probe-owner",
				}
				if err := db.Create(&key).Error; err != nil {
					t.Fatal(err)
				}
				keyID = key.ID
				if err := db.Model(&model.Node{}).Where("id = ?", firstTask.NodeID).Updates(map[string]any{
					"auth_type": "key", "ssh_key_id": key.ID,
				}).Error; err != nil {
					t.Fatal(err)
				}
			}

			identity := provider.NativeResticIdentityPrefix + strings.Repeat("8", 64)
			probeCalls := 0
			prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
				probeCalls++
				if probeCalls == 3 {
					switch driftKind {
					case "node_access":
						if err := db.Model(&model.Node{}).Where("id = ?", firstTask.NodeID).Update("host", "drifted-retained-node.example.invalid").Error; err != nil {
							return provider.RepositoryObservation{}, err
						}
					case "ssh_private_key":
						var key model.SSHKey
						if err := db.First(&key, keyID).Error; err != nil {
							return provider.RepositoryObservation{}, err
						}
						key.PrivateKey = "FAKE_DRIFTED_RETAINED_PRIVATE_KEY_FOR_TEST_ONLY"
						if err := db.Save(&key).Error; err != nil {
							return provider.RepositoryObservation{}, err
						}
					}
				}
				return testObservation(backupasset.ProviderRestic, identity), nil
			}}
			service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
			first, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); err != nil {
				t.Fatal(err)
			}

			if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); err != nil {
				t.Fatalf("retained probe-owner %s drift blocked requested reconnect: %v", driftKind, err)
			}
			var binding model.RepositoryAccessBinding
			if err := db.Where("repository_id = ? AND status = ?", first.Repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
				t.Fatal(err)
			}
			document, err := decodeBindingDocument(binding.EncryptedConfig)
			if err != nil {
				t.Fatal(err)
			}
			if document.TaskID != secondTask.ID || document.NodeID != secondTask.NodeID || document.Locator != secondTask.RsyncTarget {
				t.Fatalf("active binding after %s drift=%+v", driftKind, document)
			}
			var repositories, bindings, links int64
			if err := db.Model(&model.BackupRepository{}).Count(&repositories).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.RepositoryAccessBinding{}).Count(&bindings).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&model.TaskRepositoryLink{}).Count(&links).Error; err != nil {
				t.Fatal(err)
			}
			if repositories != 1 || bindings != 1 || links != 2 {
				t.Fatalf("after %s drift repositories=%d bindings=%d links=%d", driftKind, repositories, bindings, links)
			}
		})
	}
}

func TestConnectRetainedProbeOwnerAllowsSSHUsageMetadataAdvance(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"FAKE_SECOND_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	key := model.SSHKey{
		Name: "retained-probe-usage-key", Username: "reader", KeyType: "auto",
		PrivateKey: "FAKE_RETAINED_USAGE_PRIVATE_KEY_FOR_TEST_ONLY", Fingerprint: "SHA256:retained-probe-usage",
	}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Node{}).Where("id = ?", firstTask.NodeID).Updates(map[string]any{
		"auth_type": "key", "ssh_key_id": key.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	usedAt := time.Date(2026, 8, 17, 9, 28, 0, 0, time.UTC)
	probeCalls := 0
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("6", 64)
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		probeCalls++
		if probeCalls == 3 {
			if err := db.Model(&model.SSHKey{}).Where("id = ?", key.ID).Update("last_used_at", usedAt).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	if _, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); err != nil {
		t.Fatalf("SSH usage metadata advance blocked retained reconnect: %v", err)
	}
	var persisted model.SSHKey
	if err := db.First(&persisted, key.ID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.LastUsedAt == nil || !persisted.LastUsedAt.Equal(usedAt) {
		t.Fatalf("SSH usage metadata=%v want=%v", persisted.LastUsedAt, usedAt)
	}
}

func TestConnectRejectsActiveBindingReplacementDuringRetainedProbeWithoutMutation(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"FAKE_REPLACEMENT_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("4", 64)
	replacementService := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{
		observation: testObservation(backupasset.ProviderRestic, identity),
	})
	probeCalls := 0
	repositoryID := ""
	var replacementRepository model.BackupRepository
	var replacementBindings []model.RepositoryAccessBinding
	var replacementLinks []model.TaskRepositoryLink
	var replacementPoints []model.RecoveryPoint
	prober := &scriptedProber{probe: func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		probeCalls++
		if probeCalls == 3 {
			if _, err := replacementService.Connect(context.Background(), ConnectRequest{
				TaskID: secondTask.ID, RepositoryID: repositoryID, ReplaceAccess: true,
			}, RequestContext{}); err != nil {
				return provider.RepositoryObservation{}, err
			}
			if err := db.First(&replacementRepository, "id = ?", repositoryID).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
			if err := db.Order("id").Find(&replacementBindings).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
			if err := db.Order("id").Find(&replacementLinks).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
			if err := db.Order("id").Find(&replacementPoints).Error; err != nil {
				return provider.RepositoryObservation{}, err
			}
		}
		return testObservation(backupasset.ProviderRestic, identity), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	first, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	repositoryID = first.Repository.ID
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("active binding replaced during retained probe connect error=%v", err)
	}
	var afterRepository model.BackupRepository
	if err := db.First(&afterRepository, "id = ?", repositoryID).Error; err != nil {
		t.Fatal(err)
	}
	var afterBindings []model.RepositoryAccessBinding
	if err := db.Order("id").Find(&afterBindings).Error; err != nil {
		t.Fatal(err)
	}
	var afterLinks []model.TaskRepositoryLink
	if err := db.Order("id").Find(&afterLinks).Error; err != nil {
		t.Fatal(err)
	}
	var afterPoints []model.RecoveryPoint
	if err := db.Order("id").Find(&afterPoints).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterRepository, replacementRepository) || !reflect.DeepEqual(afterBindings, replacementBindings) ||
		!reflect.DeepEqual(afterLinks, replacementLinks) || !reflect.DeepEqual(afterPoints, replacementPoints) {
		t.Fatal("stale retained reconnect changed independently committed replacement facts")
	}
	var active model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", repositoryID, bindingStatusActive).First(&active).Error; err != nil {
		t.Fatal(err)
	}
	document, err := decodeBindingDocument(active.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if document.TaskID != secondTask.ID {
		t.Fatal("independently committed replacement binding was not preserved")
	}
}

func TestReviewedRsyncConnectRefusesChangedTaskBeforeProbe(t *testing.T) {
	db := newRepositoryTestDB(t)
	task := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	req := ConnectRequest{TaskID: task.ID, ExpectedRevision: uint64(task.UpdatedAt.UnixNano())}
	if err := db.Model(&task).Updates(map[string]any{"rsync_target": t.TempDir(), "updated_at": task.UpdatedAt.Add(time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), req, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) || prober.calls != 0 {
		t.Fatalf("changed target was not rejected before probe: calls=%d err=%v", prober.calls, err)
	}
	req.ExpectedRevision = uint64(task.UpdatedAt.UnixNano())
	if _, err := service.Connect(context.Background(), req, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), req, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) || prober.calls != 1 {
		t.Fatalf("first connection repeated: calls=%d err=%v", prober.calls, err)
	}
}

func TestConnectRsyncIsProbeFirstIdempotentAndEncryptedAtRest(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	wake := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}
	first, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID, DisplayName: "backup"}, RequestContext{CorrelationID: "corr-1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID, DisplayName: "ignored"}, RequestContext{CorrelationID: "corr-2"})
	if err != nil || second.Repository.ID != first.Repository.ID || second.MutablePoint == nil || first.MutablePoint == nil || second.MutablePoint.ID != first.MutablePoint.ID {
		t.Fatalf("first=%+v second=%+v err=%v", first, second, err)
	}
	if prober.calls != 2 {
		t.Fatalf("probe calls=%d", prober.calls)
	}
	if got := wake.calls.Load(); got != 2 {
		t.Fatalf("Catalog wake calls=%d want=2 for two committed mutable connects", got)
	}
	for modelType, want := range map[any]int64{&model.BackupRepository{}: 1, &model.RepositoryAccessBinding{}: 1, &model.TaskRepositoryLink{}: 1, &model.RecoveryPoint{}: 1} {
		var count int64
		if err := db.Model(modelType).Count(&count).Error; err != nil || count != want {
			t.Fatalf("%T count=%d want=%d err=%v", modelType, count, want, err)
		}
	}
	var encrypted string
	if err := db.Raw("SELECT encrypted_config FROM repository_access_bindings LIMIT 1").Scan(&encrypted).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encrypted, "enc:v2:") || strings.Contains(encrypted, taskEntity.RsyncTarget) {
		t.Fatalf("binding not encrypted at rest: %q", encrypted)
	}
}

func TestLifecycleReconnectRetiredHeadDoesNotReactivate(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	settings := completeRepositoryFoundationSettings(true)
	settings["backup_assets.retention_reconcile_interval"] = "5m"
	settings["backup_assets.retention_batch_size"] = "100"
	settings["backup_assets.retention_drain_timeout"] = "30s"
	service.foundation = backupasset.NewFoundationService(settings)
	connected, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil || connected.MutablePoint == nil {
		t.Fatalf("connected=%+v err=%v", connected, err)
	}
	if _, err := service.Disconnect(context.Background(), connected.Repository.ID, RequestContext{}); err != nil {
		t.Fatal(err)
	}

	retiredAt := time.Date(2026, 8, 17, 2, 0, 0, 0, time.UTC)
	retirementReason := backupasset.RetirementWithdrawn
	if err := db.Model(&model.RecoveryPoint{}).Where("id = ?", connected.MutablePoint.ID).Updates(map[string]any{
		"state":             backupasset.RecoveryPointRetired,
		"retired_at":        retiredAt,
		"retirement_reason": retirementReason,
	}).Error; err != nil {
		t.Fatal(err)
	}
	var before model.RecoveryPoint
	if err := db.First(&before, "id = ?", connected.MutablePoint.ID).Error; err != nil {
		t.Fatal(err)
	}
	wake := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}

	reconnected, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatalf("reconnect retired head: %v", err)
	}
	if reconnected.Repository.Status != backupasset.RepositoryOnline || reconnected.MutablePoint != nil {
		t.Fatalf("reconnected=%+v", reconnected)
	}
	if got := wake.calls.Load(); got != 0 {
		t.Fatalf("retired mutable point requested %d Catalog wakes", got)
	}
	var after model.RecoveryPoint
	if err := db.First(&after, "id = ?", connected.MutablePoint.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.State != string(backupasset.RecoveryPointRetired) || after.RetiredAt == nil || !after.RetiredAt.Equal(retiredAt) ||
		after.RetirementReason == nil || *after.RetirementReason != string(retirementReason) || after.SourceFingerprint != before.SourceFingerprint ||
		after.ObservedAt == nil || before.ObservedAt == nil || !after.ObservedAt.Equal(*before.ObservedAt) ||
		after.EncryptedProviderLocator != before.EncryptedProviderLocator {
		t.Fatalf("retired point before=%+v after=%+v", before, after)
	}
	var pointCount int64
	if err := db.Model(&model.RecoveryPoint{}).Where("repository_id = ?", connected.Repository.ID).Count(&pointCount).Error; err != nil || pointCount != 1 {
		t.Fatalf("recovery point count=%d err=%v", pointCount, err)
	}
}

func TestConnectPersistsNativeSnapshotModeForRestic(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "restic", "/backup/repository", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("a", 64))}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	wake := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatalf("connect Restic repository: %v", err)
	}
	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", taskEntity.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationNativeSnapshot) {
		t.Fatalf("publication mode = %q", link.PublicationMode)
	}
	if got := wake.calls.Load(); got != 0 {
		t.Fatalf("native snapshot connect requested %d mutable Catalog wakes", got)
	}
}

func TestConnectIgnoresRejectedCatalogWakeAfterCommittedMutablePoint(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	wake := &catalogWakeRequesterSpy{accept: false}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}
	result, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil || result.MutablePoint == nil {
		t.Fatalf("committed connect result=%+v err=%v", result, err)
	}
	if got := wake.calls.Load(); got != 1 {
		t.Fatalf("rejected Catalog wake calls=%d want=1", got)
	}
}

func TestConnectWithoutReplacementProbesAndRefreshesRetainedBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	oldSecret := "FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"
	newSecret := "FAKE_NEW_RESTIC_PASSWORD_FOR_TEST_ONLY"
	taskEntity := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"`+oldSecret+`"}`)
	nativeIdentity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	revision := "restic-reader:v1"
	var probedSecrets []string
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		probedSecrets = append(probedSecrets, string(binding.Secret))
		observation := testObservation(backupasset.ProviderRestic, nativeIdentity)
		observation.AdapterRevision = revision
		return observation, nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	first, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_config", `{"repository_password":"`+newSecret+`"}`).Error; err != nil {
		t.Fatal(err)
	}
	revision = "restic-reader:v2"
	second, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Repository.CapabilityRevision != first.Repository.CapabilityRevision+1 {
		t.Fatalf("adapter revision did not advance capability revision: first=%d second=%d", first.Repository.CapabilityRevision, second.Repository.CapabilityRevision)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", first.Repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	document, err := decodeBindingDocument(binding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(probedSecrets) != 2 || probedSecrets[0] != oldSecret || probedSecrets[1] != newSecret {
		t.Fatalf("Restic access secrets=%v want initial/current Task secrets", probedSecrets)
	}
	if document.Secret != newSecret || document.AdapterRevision != revision {
		t.Fatalf("retained binding was not refreshed from current Task or observation metadata stayed stale: %+v", document)
	}
}

func TestConnectProbeFailureWritesNothing(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := &scriptedProber{err: errors.New("provider unavailable")}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	wake := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err == nil {
		t.Fatal("probe failure accepted")
	}
	var count int64
	if err := db.Model(&model.BackupRepository{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("repository count=%d err=%v", count, err)
	}
	if got := wake.calls.Load(); got != 0 {
		t.Fatalf("failed probe requested %d Catalog wakes", got)
	}
}

func TestConnectRejectsScopedIdentityThatDoesNotMatchBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRsync, provider.ScopedIdentityPrefix(backupasset.ProviderRsync)+strings.Repeat("d", 64))}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrInvalidState) {
		t.Fatalf("mismatched scoped identity error=%v", err)
	}
	var count int64
	if err := db.Model(&model.BackupRepository{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("repository count=%d err=%v", count, err)
	}
}

func TestConnectSameTaskDifferentIdentityConflictsWithoutMutation(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	first, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	newTarget := t.TempDir()
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("rsync_target", newTarget).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("identity conflict error=%v", err)
	}
	var repository model.BackupRepository
	if err := db.First(&repository, "id = ?", first.Repository.ID).Error; err != nil {
		t.Fatal(err)
	}
	if repository.RepositoryIdentity == nil || !strings.HasPrefix(*repository.RepositoryIdentity, provider.ScopedIdentityPrefix(backupasset.ProviderRsync)) {
		t.Fatalf("identity changed: %+v", repository)
	}
}

func TestConnectRequiresDedicatedActivationForManagedRsyncBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	connected, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}

	var link model.TaskRepositoryLink
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", taskEntity.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	document := managedRsyncBindingDocumentV2{
		Version:                   managedRsyncBindingDocumentVersion,
		Provider:                  backupasset.ProviderRsync,
		IdentityClass:             provider.IdentityXirangManagedRepository,
		TaskID:                    taskEntity.ID,
		NodeID:                    taskEntity.NodeID,
		RepositoryID:              connected.Repository.ID,
		TaskRepositoryLinkID:      link.ID,
		LayoutRevision:            managedRsyncLayoutRevisionV1,
		ManagedRootLocator:        t.TempDir(),
		RootMarkerDigest:          strings.Repeat("a", 64),
		ManagedRootIdentityDigest: strings.Repeat("b", 64),
		PublicationMode:           backupasset.PublicationVersionedFullCopy,
		PreflightID:               strings.Repeat("c", 32),
		PreflightDigest:           strings.Repeat("d", 64),
		IdentitySalt:              strings.Repeat("42", provider.IdentitySaltBytes),
	}
	payload, err := encodeManagedRsyncBindingDocumentV2(document)
	if err != nil {
		t.Fatal(err)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", connected.Repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	binding.EncryptedConfig = payload
	if err := db.Save(&binding).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("normal connect with managed binding error=%v, want conflict", err)
	}
	if err := db.Where("task_id = ? AND unlinked_at IS NULL", taskEntity.ID).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.PublicationMode != string(backupasset.PublicationLegacyMutable) || link.EncryptedLegacyLocator != taskEntity.RsyncTarget {
		t.Fatalf("normal connect mutated legacy link: %+v", link)
	}
}

func TestConnectSharedResticIdentityReusesRepositoryWithoutLineageExpansion(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-a", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-b", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := "restic-native:v1:" + strings.Repeat("c", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	first, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{})
	if err != nil || first.Repository.ID != second.Repository.ID || first.MutablePoint != nil || second.MutablePoint != nil {
		t.Fatalf("first=%+v second=%+v err=%v", first, second, err)
	}
	var repositories, bindings, links, points int64
	db.Model(&model.BackupRepository{}).Count(&repositories)
	db.Model(&model.RepositoryAccessBinding{}).Count(&bindings)
	db.Model(&model.TaskRepositoryLink{}).Count(&links)
	db.Model(&model.RecoveryPoint{}).Count(&points)
	if repositories != 1 || bindings != 1 || links != 2 || points != 0 {
		t.Fatalf("repositories=%d bindings=%d links=%d points=%d", repositories, bindings, links, points)
	}
	var binding model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", first.Repository.ID, bindingStatusActive).First(&binding).Error; err != nil {
		t.Fatal(err)
	}
	document, err := decodeBindingDocument(binding.EncryptedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if document.AdapterRevision != "test-reader:v1" || document.NativeRepositoryID != strings.Repeat("c", 64) {
		t.Fatalf("Restic binding facts=%+v", document)
	}
}

func TestConnectSharedResticRejectsArchivedRetainedBindingWithoutReplacement(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-a", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-b", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("8", 64)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	connected, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	archivedAt := time.Date(2026, 7, 13, 15, 0, 0, 0, time.UTC)
	if err := db.Model(&model.Task{}).Where("id = ?", firstTask.ID).Update("archived_at", archivedAt).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("connect with archived retained binding error=%v", err)
	}
	var links int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("repository_id = ?", connected.Repository.ID).Count(&links).Error; err != nil || links != 1 {
		t.Fatalf("links=%d err=%v", links, err)
	}
}

func TestConnectRejectsRetainedBindingAfterTaskProviderDrift(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("9", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", taskEntity.ID).Update("executor_type", "rclone").Error; err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("connect after Task Provider drift error=%v", err)
	}
	if prober.calls != 1 {
		t.Fatalf("Provider drift reached retained probe: calls=%d", prober.calls)
	}
}

func TestConnectSharedResticRejectsProviderDriftedRetainedBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-a", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-b", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("7", 64)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	connected, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", firstTask.ID).Update("executor_type", "rclone").Error; err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("shared connect with Provider-drifted retained binding error=%v", err)
	}
	var links int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("repository_id = ?", connected.Repository.ID).Count(&links).Error; err != nil || links != 1 {
		t.Fatalf("links=%d err=%v", links, err)
	}
}

func TestConnectSharedResticRejectsNodeDriftedRetainedBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-a", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo-b", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("5", 64)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)})
	connected, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", firstTask.ID).Update("node_id", secondTask.NodeID).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); !errors.Is(err, backupasset.ErrConflict) {
		t.Fatalf("shared connect with Node-drifted retained binding error=%v", err)
	}
	var links int64
	if err := db.Model(&model.TaskRepositoryLink{}).Where("repository_id = ?", connected.Repository.ID).Count(&links).Error; err != nil || links != 1 {
		t.Fatalf("links=%d err=%v", links, err)
	}
}

func TestConnectPropagatesCorrelationIntoRemoteCredentialAuditContext(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "restic", "sftp:user@example.invalid:/repo", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	prober := &scriptedProber{probe: func(binding provider.AccessBinding) (provider.RepositoryObservation, error) {
		runtimeAccess, ok := binding.AdapterData.(provider.ResticRuntimeAccess)
		if !ok || runtimeAccess.Command == nil {
			t.Fatalf("missing remote command runtime: %+v", binding.AdapterData)
		}
		audit := runtimeAccess.Command.Audit
		if audit.CorrelationID != "corr-remote" || audit.UserID != 42 || audit.Username != "admin-user" || audit.Role != "admin" || audit.TaskID == nil || *audit.TaskID != taskEntity.ID || audit.Action != "" {
			t.Fatalf("remote audit context=%+v", audit)
		}
		return testObservation(backupasset.ProviderRestic, provider.NativeResticIdentityPrefix+strings.Repeat("7", 64)), nil
	}}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	_, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{
		CorrelationID: "corr-remote", Actor: backupasset.AuditActor{UserID: 42, Username: "admin-user", Role: "admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

type concurrentTaskScopedProber struct {
	calls   atomic.Int32
	ready   chan uint
	release map[uint]chan struct{}

	mu      sync.RWMutex
	sources map[uint]string
}

func (prober *concurrentTaskScopedProber) Probe(_ context.Context, binding provider.AccessBinding, _ provider.OperationLimits) (provider.RepositoryObservation, error) {
	if prober.calls.Add(1) <= 2 {
		prober.ready <- binding.TaskID
		<-prober.release[binding.TaskID]
	}
	facts := append([]string(nil), binding.EndpointFacts...)
	identity, err := provider.DeriveScopedIdentity(binding.IdentitySalt, provider.ScopedIdentityDocument{
		Provider: binding.Provider, TaskID: binding.TaskID, NodeID: binding.NodeID, EndpointFacts: facts,
	})
	if err != nil {
		return provider.RepositoryObservation{}, err
	}
	prober.mu.RLock()
	sourceRevision := prober.sources[binding.TaskID]
	prober.mu.RUnlock()
	observation := testObservation(binding.Provider, identity)
	observation.SourceRevision = sourceRevision
	return observation, nil
}

func (prober *concurrentTaskScopedProber) setSource(taskID uint, sourceRevision string) {
	prober.mu.Lock()
	prober.sources[taskID] = sourceRevision
	prober.mu.Unlock()
}

func TestConnectConcurrentMutableTaskSourcesRemainIsolated(t *testing.T) {
	db := newRepositoryTestDB(t)
	target := t.TempDir()
	firstTask := seedTask(t, db, "rsync", target, "")
	secondTask := seedTask(t, db, "rsync", target, "")
	firstSource := strings.Repeat("c", 64)
	secondSource := strings.Repeat("d", 64)
	prober := &concurrentTaskScopedProber{
		ready: make(chan uint, 2),
		release: map[uint]chan struct{}{
			firstTask.ID:  make(chan struct{}),
			secondTask.ID: make(chan struct{}),
		},
		sources: map[uint]string{
			firstTask.ID:  firstSource,
			secondTask.ID: secondSource,
		},
	}
	registry := provider.NewRegistry()
	if err := registry.Register(backupasset.ProviderRsync, provider.Registration{Prober: prober}); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(Dependencies{DB: db, Foundation: enabledFoundation(), Registry: registry, Now: func() time.Time {
		return time.Date(2026, 7, 13, 9, 0, 0, 0, time.UTC)
	}})
	if err != nil {
		t.Fatal(err)
	}

	type connectOutcome struct {
		taskID uint
		result ConnectResult
		err    error
	}
	outcomes := make(chan connectOutcome, 2)
	go func() {
		result, err := service.Connect(context.Background(), ConnectRequest{TaskID: firstTask.ID}, RequestContext{})
		outcomes <- connectOutcome{taskID: firstTask.ID, result: result, err: err}
	}()
	go func() {
		result, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{})
		outcomes <- connectOutcome{taskID: secondTask.ID, result: result, err: err}
	}()

	seen := map[uint]bool{}
	for range 2 {
		select {
		case taskID := <-prober.ready:
			seen[taskID] = true
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for concurrent provider probes")
		}
	}
	if len(seen) != 2 || !seen[firstTask.ID] || !seen[secondTask.ID] {
		t.Fatalf("provider probes were not isolated by task: seen=%v", seen)
	}

	close(prober.release[firstTask.ID])
	var firstOutcome connectOutcome
	select {
	case firstOutcome = <-outcomes:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first connect")
	}
	if firstOutcome.taskID != firstTask.ID || firstOutcome.err != nil {
		t.Fatalf("first connect outcome=%+v", firstOutcome)
	}

	close(prober.release[secondTask.ID])
	var secondOutcome connectOutcome
	select {
	case secondOutcome = <-outcomes:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second connect")
	}
	if secondOutcome.taskID != secondTask.ID || secondOutcome.err != nil {
		t.Fatalf("second connect outcome=%+v", secondOutcome)
	}
	first := firstOutcome.result
	second := secondOutcome.result
	if first.Repository.ID == second.Repository.ID ||
		first.MutablePoint == nil || second.MutablePoint == nil ||
		first.MutablePoint.ID == second.MutablePoint.ID {
		t.Fatalf("mutable task sources merged: first=%+v second=%+v", first, second)
	}

	var firstPoint, secondPoint model.RecoveryPoint
	if err := db.First(&firstPoint, "id = ?", first.MutablePoint.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&secondPoint, "id = ?", second.MutablePoint.ID).Error; err != nil {
		t.Fatal(err)
	}
	if firstPoint.SourceFingerprint != firstSource || secondPoint.SourceFingerprint != secondSource {
		t.Fatalf("connected source fingerprints=%q/%q want=%q/%q", firstPoint.SourceFingerprint, secondPoint.SourceFingerprint, firstSource, secondSource)
	}

	prober.setSource(firstTask.ID, strings.Repeat("e", 64))
	if _, err := service.Reconcile(context.Background(), first.Repository.ID, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var secondPointAfter model.RecoveryPoint
	if err := db.First(&secondPointAfter, "id = ?", second.MutablePoint.ID).Error; err != nil {
		t.Fatal(err)
	}
	if secondPointAfter.SourceFingerprint != secondSource || secondPointAfter.ID != secondPoint.ID {
		t.Fatalf("reconciling first task changed second source point=%+v", secondPointAfter)
	}
	var firstPointAfter model.RecoveryPoint
	if err := db.First(&firstPointAfter, "id = ?", first.MutablePoint.ID).Error; err != nil {
		t.Fatal(err)
	}
	if firstPointAfter.SourceFingerprint != strings.Repeat("e", 64) {
		t.Fatalf("first source was not repaired: %q", firstPointAfter.SourceFingerprint)
	}
}

func TestConnectMutableTasksNeverMergeEvenWithMatchingEndpoint(t *testing.T) {
	db := newRepositoryTestDB(t)
	target := t.TempDir()
	firstTask := seedTask(t, db, "rsync", target, "")
	secondTask := seedTask(t, db, "rsync", target, "")
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	first, err := service.Connect(context.Background(), ConnectRequest{TaskID: firstTask.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Connect(context.Background(), ConnectRequest{TaskID: secondTask.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Repository.ID == second.Repository.ID || first.MutablePoint == nil || second.MutablePoint == nil || first.MutablePoint.ID == second.MutablePoint.ID {
		t.Fatalf("mutable Tasks merged: first=%+v second=%+v", first, second)
	}
	var repositories, points int64
	if err := db.Model(&model.BackupRepository{}).Count(&repositories).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.RecoveryPoint{}).Count(&points).Error; err != nil {
		t.Fatal(err)
	}
	if repositories != 2 || points != 2 {
		t.Fatalf("repositories=%d points=%d", repositories, points)
	}
}

func TestConnectReplacesOnlyExplicitlyTargetedAccessBinding(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	first, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil {
		t.Fatal(err)
	}
	var original model.RepositoryAccessBinding
	if err := db.Where("repository_id = ? AND status = ?", first.Repository.ID, bindingStatusActive).First(&original).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID, RepositoryID: first.Repository.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var beforeReplace int64
	if err := db.Model(&model.RepositoryAccessBinding{}).Where("repository_id = ?", first.Repository.ID).Count(&beforeReplace).Error; err != nil || beforeReplace != 1 {
		t.Fatalf("bindings before replace=%d err=%v", beforeReplace, err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID, RepositoryID: first.Repository.ID, ReplaceAccess: true}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	var bindings []model.RepositoryAccessBinding
	if err := db.Where("repository_id = ?", first.Repository.ID).Order("created_at ASC").Find(&bindings).Error; err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 2 || bindings[0].ID != original.ID || bindings[0].Status != bindingStatusRevoked || bindings[0].RevokedAt == nil || bindings[1].Status != bindingStatusActive || bindings[1].ID == original.ID {
		t.Fatalf("bindings after replace=%+v", bindings)
	}
}

func TestConnectRollsBackEveryRowWhenLinkInsertFails(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	injected := errors.New("injected link insert failure")
	if err := db.Callback().Create().Before("gorm:create").Register("test:fail_repository_link", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == (model.TaskRepositoryLink{}).TableName() {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, scopedObservationProber(backupasset.ProviderRsync))
	wake := &catalogWakeRequesterSpy{accept: true}
	if err := service.SetCatalogWake(wake); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); !errors.Is(err, injected) {
		t.Fatalf("connect error=%v", err)
	}
	for modelType := range map[any]struct{}{
		&model.BackupRepository{}: {}, &model.RepositoryAccessBinding{}: {}, &model.TaskRepositoryLink{}: {}, &model.RecoveryPoint{}: {},
	} {
		var count int64
		if err := db.Model(modelType).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%T count=%d err=%v", modelType, count, err)
		}
	}
	if got := wake.calls.Load(); got != 0 {
		t.Fatalf("rolled-back connect requested %d Catalog wakes", got)
	}
}

func TestConnectRetriesKnownUniquenessRaceWithoutReprobing(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	var injected atomic.Bool
	if err := db.Callback().Create().Before("gorm:create").Register("test:inject_repository_identity_race", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == (model.BackupRepository{}).TableName() && injected.CompareAndSwap(false, true) {
			_ = tx.AddError(errors.New("UNIQUE constraint failed: backup_repositories.provider_kind, backup_repositories.repository_identity"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	result, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if err != nil || result.Repository.ID == "" || result.MutablePoint == nil {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if prober.calls != 1 {
		t.Fatalf("probe calls=%d want=1", prober.calls)
	}
}

func TestConnectConstraintClassifierIsIndexScoped(t *testing.T) {
	for _, message := range []string{
		"UNIQUE constraint failed: backup_repositories.provider_kind, backup_repositories.repository_identity",
		`duplicate key value violates unique constraint "idx_backup_repositories_provider_identity" (SQLSTATE 23505)`,
		"UNIQUE constraint failed: repository_access_bindings.repository_id",
		`duplicate key value violates unique constraint "idx_repository_access_bindings_active" (SQLSTATE 23505)`,
		"UNIQUE constraint failed: task_repository_links.task_id",
		`duplicate key value violates unique constraint "idx_task_repository_links_active_task" (SQLSTATE 23505)`,
		"UNIQUE constraint failed: recovery_points.repository_id",
		`duplicate key value violates unique constraint "idx_recovery_points_mutable_head" (SQLSTATE 23505)`,
	} {
		if !isConnectConstraintConflict(errors.New(message)) {
			t.Fatalf("known connect constraint not classified: %s", message)
		}
	}
	for _, message := range []string{
		"UNIQUE constraint failed: users.email",
		"FOREIGN KEY constraint failed",
		`duplicate key value violates unique constraint "unrelated_index" (SQLSTATE 23505)`,
	} {
		if isConnectConstraintConflict(errors.New(message)) {
			t.Fatalf("unrelated constraint classified: %s", message)
		}
	}
}

func TestConnectClampsRecordLimitToValidMetadataCeiling(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "rsync", t.TempDir(), "")
	prober := scopedObservationProber(backupasset.ProviderRsync)
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRsync, prober)
	service.foundation = backupasset.NewFoundationService(repositorySettings{
		"backup_assets.enabled":                          "true",
		"backup_assets.provider_operation_timeout":       "5s",
		"backup_assets.provider_max_concurrency":         "1",
		"backup_assets.provider_metadata_limit_bytes":    "65536",
		"backup_assets.content_provider_max_concurrency": "1",
	})
	if _, err := service.Connect(context.Background(), ConnectRequest{TaskID: taskEntity.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if err := prober.limits.Validate(); err != nil || prober.limits.MaxRecordBytes != 65536 {
		t.Fatalf("probe limits=%+v err=%v", prober.limits, err)
	}
}

func TestConnectResticExistingRepositoryLocksRepositoryBeforeTaskLineage(t *testing.T) {
	db := newRepositoryTestDB(t)
	firstTask := seedTask(t, db, "restic", "sftp:first@example.invalid:/repository", `{"repository_password":"FAKE_FIRST_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	secondTask := seedTask(t, db, "restic", "sftp:second@example.invalid:/repository", `{"repository_password":"FAKE_SECOND_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("a", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)
	if _, err := connectFirstBeforeFixtureTask(t, service, firstTask, secondTask, RequestContext{}); err != nil {
		t.Fatal(err)
	}

	type lockOrderContextKey struct{}
	marker := &struct{}{}
	ctx := context.WithValue(context.Background(), lockOrderContextKey{}, marker)
	recording := false
	prober.probe = func(provider.AccessBinding) (provider.RepositoryObservation, error) {
		recording = true
		return testObservation(backupasset.ProviderRestic, identity), nil
	}
	var events []string
	callbackName := "test:connect_restic_lock_order_" + strings.ReplaceAll(t.Name(), "/", "_")
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Schema == nil ||
			tx.Statement.Context.Value(lockOrderContextKey{}) != marker || !recording {
			return
		}
		if _, locked := tx.Statement.Clauses["FOR"]; !locked {
			return
		}
		switch tx.Statement.Schema.Table {
		case (model.BackupRepository{}).TableName(), "tasks", "nodes",
			"ssh_keys", (model.TaskRepositoryLink{}).TableName():
			events = append(events, tx.Statement.Schema.Table)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	if _, err := service.Connect(ctx, ConnectRequest{TaskID: secondTask.ID}, RequestContext{}); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[0] != (model.BackupRepository{}).TableName() {
		t.Fatalf("Restic Connect lock sequence=%v, want Repository first", events)
	}
	repositoryIndex, taskIndex, repositoryLocks := -1, -1, 0
	for index, table := range events {
		switch table {
		case (model.BackupRepository{}).TableName():
			repositoryLocks++
			if taskIndex < 0 {
				repositoryIndex = index
			}
		case "tasks":
			if taskIndex < 0 {
				taskIndex = index
			}
		}
	}
	if repositoryLocks != 1 {
		t.Fatalf("Restic Connect Repository lock count=%d sequence=%v, want one prelock", repositoryLocks, events)
	}
	if repositoryIndex < 0 || taskIndex < 0 || repositoryIndex > taskIndex {
		t.Fatalf("Restic Connect Repository/Task lock sequence=%v", events)
	}
}

func TestConnectResticRetriesPostTaskRepositoryRaceWithoutReprobing(t *testing.T) {
	db := newRepositoryTestDB(t)
	taskEntity := seedTask(t, db, "restic", "sftp:user@example.invalid:/repository", `{"repository_password":"FAKE_RESTIC_PASSWORD_FOR_TEST_ONLY"}`)
	identity := provider.NativeResticIdentityPrefix + strings.Repeat("b", 64)
	prober := &scriptedProber{observation: testObservation(backupasset.ProviderRestic, identity)}
	service := newRepositoryServiceForTest(t, db, backupasset.ProviderRestic, prober)

	raceRepositoryID := strings.Repeat("c", 32)
	raceRepository := model.BackupRepository{
		ID: raceRepositoryID, ProviderKind: string(backupasset.ProviderRestic), RepositoryIdentity: &identity,
		DisplayName: "race winner", VersionMode: string(backupasset.VersionNativeSnapshot),
		Status: string(backupasset.RepositoryOnline), CapabilityRevision: 1, CapabilitiesJSON: `{}`,
		ImmutabilityLevel: string(backupasset.ImmutabilityBackendVersioned),
		CreatedAt:         time.Date(2026, 9, 2, 9, 0, 0, 0, time.UTC),
		UpdatedAt:         time.Date(2026, 9, 2, 9, 0, 0, 0, time.UTC),
	}
	type raceContextKey struct{}
	marker := &struct{}{}
	ctx := context.WithValue(context.Background(), raceContextKey{}, marker)
	var lockedRepositoryLookups atomic.Int32
	var injected atomic.Bool
	var injectionErr error
	callbackName := "test:connect_restic_post_task_race_" + strings.ReplaceAll(t.Name(), "/", "_")
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Schema == nil ||
			tx.Statement.Context.Value(raceContextKey{}) != marker || tx.Statement.Schema.Table != (model.BackupRepository{}).TableName() {
			return
		}
		if _, locked := tx.Statement.Clauses["FOR"]; !locked || lockedRepositoryLookups.Add(1) != 2 ||
			!injected.CompareAndSwap(false, true) {
			return
		}
		// The query callback DB carries gorm.ErrRecordNotFound; use its transaction
		// connection directly so the injected write reports only its own result.
		_, injectionErr = tx.Statement.ConnPool.ExecContext(tx.Statement.Context, `INSERT INTO backup_repositories
			(id, provider_kind, repository_identity, display_name, description, version_mode, status,
			 capability_revision, capabilities_json, immutability_level, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			raceRepository.ID, raceRepository.ProviderKind, identity, raceRepository.DisplayName, "",
			raceRepository.VersionMode, raceRepository.Status, raceRepository.CapabilityRevision,
			raceRepository.CapabilitiesJSON, raceRepository.ImmutabilityLevel, raceRepository.CreatedAt,
			raceRepository.UpdatedAt)
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	result, err := service.Connect(ctx, ConnectRequest{TaskID: taskEntity.ID}, RequestContext{})
	if injectionErr != nil {
		t.Fatalf("inject post-prelock repository: %v", injectionErr)
	}
	if err != nil || result.Repository.ID == "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if !injected.Load() {
		t.Fatal("post-prelock repository race was not injected")
	}
	if prober.calls != 1 {
		t.Fatalf("probe calls=%d want=1", prober.calls)
	}
	var repositories []model.BackupRepository
	if err := db.Find(&repositories).Error; err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 || repositories[0].ID == raceRepositoryID {
		t.Fatalf("repositories after retry=%+v", repositories)
	}
}
