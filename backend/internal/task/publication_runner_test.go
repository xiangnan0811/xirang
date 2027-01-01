package task

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/executor"
)

func TestComposedWriterCleanupMessages(t *testing.T) {
	writer := &executor.RemoteExecutionUnknownError{Err: executor.ErrWriterRestorationUnknown}
	database := &executor.RemoteExecutionUnknownError{Err: errors.New("database cleanup unconfirmed")}
	for _, tc := range []struct {
		name, prefix     string
		err              error
		writer, database bool
	}{
		{"files", "任务执行失败", writer, true, false},
		{"both", "任务执行失败", errors.Join(database, writer), true, true},
		{"cancel", "任务已取消", errors.Join(context.Canceled, writer), true, false},
		{"timeout", "任务执行超时", errors.Join(context.DeadlineExceeded, database, writer), true, true},
		{"database only", "任务执行失败", database, false, true},
		{"released", "任务已取消", context.Canceled, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := providerResultFromExecutor(-1, tc.err)
			msg := composedCleanupMessage(tc.prefix, result.Err)
			if result.SuppressRetry != (tc.writer || tc.database) || !strings.HasPrefix(msg, tc.prefix) || strings.Contains(msg, "所选容器") != tc.writer || strings.Contains(msg, "数据库") != tc.database {
				t.Fatalf("wrong cleanup diagnostic: %q", msg)
			}
		})
	}
}
func TestProviderRunnerEvidenceUsesExactTaskRunAttempt(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	commit := provider.NewResticProviderCommit(provider.ResticCommitV1{
		Provider: backupasset.ProviderRestic, RepositoryIdentity: "restic:v1:test", NativePointID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CaptureStartedAt: time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC), CaptureFinishedAt: time.Date(2026, 7, 14, 12, 0, 1, 0, time.UTC),
	})
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt}
	coordinator := &publicationCoordinatorFake{execution: session}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, ProviderCommit: &commit}}
	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: coordinator}
	taskEntity := model.Task{ID: 7, ExecutorType: "restic", RsyncSource: "/source"}

	result := manager.executeProvider(context.Background(), taskEntity, 9, "manual", "", nil, nil, nil)
	if result.Err != nil || result.ExitCode != 0 || !result.Managed || result.SuppressRetry {
		t.Fatalf("provider result=%+v", result)
	}
	if coordinator.run.TaskRunID != 9 || coordinator.run.Task.ID != taskEntity.ID || evidence.request.TaskRunID != 9 ||
		evidence.request.Attempt.Restic == nil || evidence.request.Attempt.Restic.TaskID != attempt.Restic.TaskID || evidence.request.Attempt.Restic.TaskRunID != attempt.Restic.TaskRunID || evidence.request.Attempt.Restic.RecoveryPointID != attempt.Restic.RecoveryPointID {
		t.Fatalf("coordinator run=%+v evidence request=%+v", coordinator.run, evidence.request)
	}
	if session.commit == nil || *session.commit != commit || session.deferCall != nil || session.failCode != "" || session.rejectCode != "" {
		t.Fatalf("publication session=%+v", session)
	}
}

func TestTaskRunSuccessAndPublicationFailureRemainIndependentFacts(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	commit := provider.NewResticProviderCommit(provider.ResticCommitV1{
		Provider: backupasset.ProviderRestic, RepositoryIdentity: "restic:v1:test", NativePointID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CaptureStartedAt: time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC), CaptureFinishedAt: time.Date(2026, 7, 14, 12, 0, 1, 0, time.UTC),
	})
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt, recordErr: errors.New("FAKE_PUBLICATION_DURABILITY_FAILURE_FOR_TEST_ONLY")}
	manager := &Manager{
		executorFactory:        executorFactoryFake{executor: &evidenceExecutorFake{result: executor.PublicationExecutionResult{ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, ProviderCommit: &commit}}},
		publicationCoordinator: &publicationCoordinatorFake{execution: session},
	}

	result := manager.executeProvider(context.Background(), model.Task{ID: attempt.Restic.TaskID, ExecutorType: "restic", RsyncSource: "/source"}, attempt.Restic.TaskRunID, "manual", "", nil, nil, nil)
	if result.ExitCode != 0 || result.Err != nil || !result.Managed || result.WarningCode != backupasset.FailurePublicationSessionAbandoned {
		t.Fatalf("successful provider transfer was changed by publication failure: %+v", result)
	}
	if session.abandonCalls != 1 {
		t.Fatalf("durability failure left publication session open: abandons=%d", session.abandonCalls)
	}
}

func TestProviderRunnerRoutesManagedRsyncThroughBoundPublicationInput(t *testing.T) {
	attempt := publicationRsyncAttempt(7, 9)
	commit := provider.NewRsyncTreeProviderCommit(provider.RsyncTreeCommitV1{
		LayoutVersion: 1, RepositoryID: attempt.RsyncTree.RepositoryID, TaskRepositoryLinkID: attempt.RsyncTree.TaskRepositoryLinkID,
		RecoveryPointID: attempt.RsyncTree.RecoveryPointID, AttemptID: attempt.RsyncTree.AttemptID, PublicationMode: attempt.RsyncTree.PublicationMode,
		ManifestDigestAlgorithm: "sha256", ManifestDigest: strings.Repeat("a", 64), ManifestEntryCount: 1, LogicalBytes: 1,
		FidelityDigest: strings.Repeat("b", 64), SourceFingerprint: strings.Repeat("c", 64), ProviderCommittedAt: time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC),
		CommitMarkerDigest: strings.Repeat("d", 64), ChildFenceDigest: strings.Repeat("e", 64), PointDeadlineAt: attempt.RsyncTree.PointDeadlineAt,
		RenameVerified: true, DirectoryFsyncVerified: true,
	})
	input := provider.RsyncTreePublicationInput{
		ManagedRoot: "/managed-root", MarkerKey: []byte("FAKE_RSYNC_MARKER_KEY_FOR_RUNNER_TEST"), SourceFingerprint: strings.Repeat("c", 64), ChildFenceDigest: strings.Repeat("e", 64),
		ManifestLimits: provider.ManifestLimits{Timeout: time.Minute, MaxBytes: 1 << 20, MaxEntries: 10, MaxRecordBytes: 1024, MaxDepth: 8}, MaxCommandOutputBytes: 1 << 20,
	}
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt, rsyncInput: &input}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, ProviderCommit: &commit}}
	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}
	taskEntity := model.Task{ID: 7, ExecutorType: "rsync", RsyncSource: "/source", RsyncTarget: "/legacy-target"}

	result := manager.executeProvider(context.Background(), taskEntity, 9, "manual", "", nil, nil, nil)
	if result.Err != nil || result.ExitCode != 0 || !result.Managed || result.WarningCode != "" {
		t.Fatalf("managed Rsync provider result=%+v", result)
	}
	if evidence.request.RsyncTreeInput == nil || evidence.request.RsyncTreeInput.ManagedRoot != input.ManagedRoot ||
		evidence.request.Attempt.RsyncTree == nil || evidence.request.Attempt.RsyncTree.RecoveryPointID != attempt.RsyncTree.RecoveryPointID ||
		session.commit == nil || *session.commit != commit {
		t.Fatalf("managed Rsync request=%+v session=%+v", evidence.request, session)
	}
}

func TestProviderRunnerRoutesManagedRcloneThroughBoundPublicationInput(t *testing.T) {
	attempt := publicationRcloneAttempt(7, 9)
	commit := provider.NewRcloneProviderCommit(provider.RcloneCommitV1{})
	input := provider.RclonePublicationInput{
		ManifestLimits:  provider.ManifestLimits{Timeout: time.Minute, MaxBytes: 1 << 20, MaxEntries: 10, MaxRecordBytes: 1024, MaxDepth: 8},
		PortableRequest: &provider.RclonePortablePublicationRequest{Attempt: *attempt.Rclone},
	}
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt, rcloneInput: &input}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{
		ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, ProviderCommit: &commit,
	}}
	manager := &Manager{
		executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session},
	}
	taskEntity := model.Task{ID: 7, ExecutorType: "rclone", RsyncSource: "/source"}

	result := manager.executeProvider(context.Background(), taskEntity, 9, "manual", "", nil, nil, nil)
	if result.Err != nil || result.ExitCode != 0 || !result.Managed || result.WarningCode != "" {
		t.Fatalf("managed Rclone provider result=%+v", result)
	}
	if evidence.request.RcloneInput == nil || evidence.request.RcloneInput.PortableRequest == nil ||
		evidence.request.Attempt.Rclone == nil || evidence.request.Attempt.Rclone.RecoveryPointID != attempt.Rclone.RecoveryPointID ||
		session.commit == nil || *session.commit != commit {
		t.Fatalf("managed Rclone request=%+v session=%+v", evidence.request, session)
	}
}

func TestProviderRunnerPrepareFailureDoesNotArmGeneration(t *testing.T) {
	prepareErr := errors.New("FAKE_PUBLICATION_PREPARE_FAILURE_FOR_TEST_ONLY")
	armCalls := 0
	manager := &Manager{
		executorFactory:        executorFactoryFake{executor: &evidenceExecutorFake{}},
		publicationCoordinator: &publicationCoordinatorFake{err: prepareErr},
	}
	result := manager.executeProvider(
		context.Background(),
		model.Task{ID: 7, ExecutorType: "rclone", RsyncSource: "/source", RsyncTarget: "remote:bucket"},
		9,
		"manual",
		"",
		func() error {
			armCalls++
			return nil
		},
		nil,
		nil,
	)
	if !errors.Is(result.Err, prepareErr) || !result.ExecutorNotInvoked || armCalls != 0 {
		t.Fatalf("publication prepare failure result=%+v armCalls=%d", result, armCalls)
	}
}

func TestProviderRunnerPreChildCancellationReturnsTypedNoStart(t *testing.T) {
	executorFake := &preChildExecutorFake{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	armCalls := 0
	manager := &Manager{executorFactory: executorFactoryFake{executor: executorFake}}
	result := manager.executeProvider(
		ctx,
		model.Task{ID: 7, ExecutorType: "rclone", RsyncSource: "/source", RsyncTarget: "remote:bucket"},
		9,
		"manual",
		"",
		func() error {
			armCalls++
			return nil
		},
		nil,
		nil,
	)
	var noStartErr *executor.NoProcessStartError
	if !errors.As(result.Err, &noStartErr) || !result.ExecutorNotInvoked ||
		armCalls != 0 || executorFake.calls.Load() != 0 {
		t.Fatalf("pre-child cancellation result=%+v armCalls=%d executorCalls=%d", result, armCalls, executorFake.calls.Load())
	}
}

func TestManagedProviderResultBypassesLegacyVerifier(t *testing.T) {
	policy := &model.Policy{VerifyEnabled: true}
	if shouldRunLegacyVerification(providerRunResult{Managed: true}, policy) {
		t.Fatal("managed provider result enabled mutable legacy verifier")
	}
	if !shouldRunLegacyVerification(providerRunResult{}, policy) {
		t.Fatal("legacy provider result unexpectedly bypassed verifier")
	}
	if shouldRunLegacyVerification(providerRunResult{}, nil) {
		t.Fatal("missing policy enabled verifier")
	}
}
func TestProviderRunnerCreatesFreshCleanupBudgetAfterProviderReturns(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt, requireLiveFinalizationContext: true}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{
		ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, EvidenceCode: backupasset.FailureEvidenceMissingSummary,
	}}
	providerReturnedAt := make(chan time.Time, 1)
	evidence.run = func(_ context.Context, _ executor.PublicationExecutionRequest) (executor.PublicationExecutionResult, error) {
		time.Sleep(sshutil.CommandExecutionJoinTimeout + 50*time.Millisecond)
		providerReturnedAt <- time.Now()
		return evidence.result, nil
	}
	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}

	result := manager.executeProvider(context.Background(), model.Task{ID: attempt.Restic.TaskID, ExecutorType: "restic", RsyncSource: "/source"}, attempt.Restic.TaskRunID, "manual", "", nil, nil, nil)
	if result.Err != nil || result.WarningCode != backupasset.FailureEvidenceMissingSummary {
		t.Fatalf("provider result=%+v", result)
	}
	returnedAt := <-providerReturnedAt
	deadline, ok := session.deferContext.Deadline()
	if !ok {
		t.Fatal("publication cleanup context has no deadline")
	}
	if deadline.Before(returnedAt.Add(sshutil.CommandExecutionJoinTimeout - 25*time.Millisecond)) {
		t.Fatalf("cleanup budget started before provider returned: returned=%s deadline=%s", returnedAt, deadline)
	}
}

func TestProviderRunnerDefersMissingEvidenceWithoutClaimingCommit(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{
		ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, EvidenceCode: backupasset.FailureEvidenceMissingSummary,
	}}
	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}

	result := manager.executeProvider(context.Background(), model.Task{ID: attempt.Restic.TaskID, ExecutorType: "restic", RsyncSource: "/source"}, attempt.Restic.TaskRunID, "manual", "", nil, nil, nil)
	if result.Err != nil || result.ExitCode != 0 || !result.Managed || result.WarningCode != backupasset.FailureEvidenceMissingSummary {
		t.Fatalf("provider result=%+v", result)
	}
	if session.deferCall == nil || session.deferCall.Completion != backupasset.CompletionKnownExitZero || session.deferCall.Code != backupasset.FailureEvidenceMissingSummary {
		t.Fatalf("publication deferral=%+v", session.deferCall)
	}
	if session.commit != nil || session.abandonCalls != 0 {
		t.Fatalf("missing evidence finalized incorrectly: commit=%+v abandons=%d", session.commit, session.abandonCalls)
	}
}

func TestProviderRunnerUncertainWritesNeverRejectOrReplay(t *testing.T) {
	writeErr := errors.New("FAKE_PRIVATE_WRITE_ERROR")
	deferErr := errors.New("FAKE_PRIVATE_DEFERRAL_ERROR")
	for _, tc := range []struct {
		name     string
		result   executor.PublicationExecutionResult
		runErr   error
		deferErr error
	}{
		{"empty", executor.PublicationExecutionResult{}, nil, nil},
		{"lost outcome", executor.PublicationExecutionResult{}, writeErr, nil},
		{"malformed", executor.PublicationExecutionResult{Completion: "invalid"}, writeErr, nil},
		{"conflicting commit", executor.PublicationExecutionResult{ExitCode: 23, Completion: backupasset.CompletionKnownNonzero, ProviderCommit: &provider.ProviderCommit{}}, writeErr, nil},
		{"failed deferral", executor.PublicationExecutionResult{ExitCode: -1, Completion: backupasset.CompletionOutcomeUnknown}, writeErr, deferErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: publicationRsyncAttempt(7, 9), rsyncInput: &provider.RsyncTreePublicationInput{ManagedRoot: t.TempDir()}, deferErr: tc.deferErr}
			manager := &Manager{executorFactory: executorFactoryFake{executor: &evidenceExecutorFake{result: tc.result, err: tc.runErr}}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}
			result := manager.executeProvider(context.Background(), model.Task{ID: 7, ExecutorType: "rsync", RsyncSource: "/source"}, 9, "manual", "", nil, nil, nil)
			if result.Err == nil || !result.SuppressRetry || result.ExecutorNotInvoked || result.PreparationFailed || strings.Contains(result.Err.Error(), "FAKE_PRIVATE") {
				t.Fatalf("unsafe outcome: %+v", result)
			}
			if session.deferCall == nil || session.deferCall.Completion != backupasset.CompletionOutcomeUnknown || session.rejectCode != "" || session.failCode != "" || session.commit != nil {
				t.Fatal("uncertain write was terminalized")
			}
			if tc.runErr != nil && !errors.Is(result.Err, tc.runErr) || tc.deferErr != nil && (!errors.Is(result.Err, tc.deferErr) || session.abandonCalls != 1) {
				t.Fatal("lost original error or failed to abandon")
			}
		})
	}
}

func TestProviderRunnerSuppressedWritePreservesNextCronRetry(t *testing.T) {
	db := openManagerTestDB(t)
	entity := configureLegacyRclonePolicy(t, db, seedTaskForManagerTest(t, db), 1)
	if err := db.Model(&entity).Updates(map[string]any{
		"executor_config": `{"version":1,"publication_mode":"versioned_hardlink"}`,
		"enabled":         true,
		"cron_spec":       "0 3 * * *",
		"next_run_at":     time.Now().UTC().Add(time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	worker := &evidenceExecutorFake{err: errors.New("unconfirmed write")}
	manager := NewManager(db, executorFactoryFake{executor: worker}, nil, nil, nil, nil, 8, 90)
	shutdownManagerOnCleanup(t, manager)
	for i, trigger := range []string{"manual", "cron"} {
		runID := createTestTaskRun(t, db, entity.ID, trigger)
		session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: publicationRsyncAttempt(entity.ID, runID), rsyncInput: &provider.RsyncTreePublicationInput{ManagedRoot: t.TempDir()}}
		manager.publicationCoordinator = &publicationCoordinatorFake{execution: session}
		if trigger == "cron" {
			worker.result = executor.PublicationExecutionResult{Completion: backupasset.CompletionKnownNonzero, ExitCode: 23}
			worker.err = errors.New("copy failed")
		}
		manager.runTask(entity.ID, runID, trigger, generateChainRunID())
		stored, run := loadSourceCompletionState(t, db, entity.ID, runID)
		var retries int64
		if err := db.Model(&model.TaskRunEffect{}).Where("task_run_id = ? AND effect_type = ?", runID, model.TaskRunEffectTypeRetry).Count(&retries).Error; err != nil {
			t.Fatal(err)
		}
		if run.Status != "failed" || stored.RetryCount != i || retries != int64(i) {
			t.Fatalf("%s: status=%s retries=%d dispatched=%d reason=%s", trigger, run.Status, stored.RetryCount, retries, run.LastError)
		}
		if trigger == "manual" {
			diagnostic := model.DecodeTaskRunDiagnostic(run.DiagnosticJSON)
			if session.deferCall == nil || diagnostic == nil || diagnostic.Reason != "publication_unconfirmed" {
				t.Fatalf("missing unknown outcome: %+v", diagnostic)
			}
		} else if session.failCode != backupasset.FailureProviderNonzeroExit {
			t.Fatal("next cron run did not reach the provider")
		}
	}
}

func TestProviderRunnerRejectedPreparationRetainsFailure(t *testing.T) {
	strategy, err := provider.NewLocalRsyncTreePublicationStrategy(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	rejectErr := errors.New("FAKE_PRIVATE_REJECTION")
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: publicationRsyncAttempt(7, 9), rsyncInput: &provider.RsyncTreePublicationInput{ManagedRoot: t.TempDir()}, rejectErr: rejectErr}
	manager := &Manager{executorFactory: executor.NewFactoryWithPublicationStrategies("rsync", nil, strategy), publicationCoordinator: &publicationCoordinatorFake{execution: session}}
	result := manager.executeProvider(context.Background(), model.Task{ID: 7, ExecutorType: "rsync", RsyncSource: "/source"}, 9, "manual", "", nil, nil, nil)
	if !result.PreparationFailed || !result.SuppressRetry || result.ExecutorNotInvoked || !errors.Is(result.Err, backupasset.ErrInvalidState) || !errors.Is(result.Err, rejectErr) || strings.Contains(result.Err.Error(), "FAKE_PRIVATE") {
		t.Fatalf("lost preparation or rejection evidence: %+v", result)
	}
	if session.rejectCode != backupasset.FailurePublicationPreconditionMissing || session.abandonCalls != 1 || session.deferCall != nil || session.commit != nil {
		t.Fatal("unexpected preparation cleanup")
	}
}

func TestProviderRunnerUnknownCancellationDefersWithoutRetry(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{
		ExitCode: provider.UnknownProviderExitCode, Completion: backupasset.CompletionOutcomeUnknown,
	}, err: context.Canceled}
	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}

	result := manager.executeProvider(context.Background(), model.Task{ID: attempt.Restic.TaskID, ExecutorType: "restic", RsyncSource: "/source"}, attempt.Restic.TaskRunID, "manual", "", nil, nil, nil)
	if !errors.Is(result.Err, context.Canceled) || !result.SuppressRetry || result.WarningCode != backupasset.FailureProviderCanceled {
		t.Fatalf("unknown cancellation result=%+v", result)
	}
	if session.deferCall == nil || session.deferCall.Completion != backupasset.CompletionOutcomeUnknown || session.deferCall.Code != backupasset.FailureProviderCanceled {
		t.Fatalf("unknown cancellation deferral=%+v", session.deferCall)
	}
	if session.commit != nil || session.abandonCalls != 0 {
		t.Fatalf("unknown cancellation retried or abandoned: commit=%+v abandons=%d", session.commit, session.abandonCalls)
	}
}

func TestProviderRunnerDeferFailureAbandonsWithoutClaimingSuccess(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	deferErr := errors.New("FAKE_PUBLICATION_DEFER_DB_FAILURE_FOR_TEST_ONLY")
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt, deferErr: deferErr}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{
		ExitCode: 0, Completion: backupasset.CompletionKnownExitZero, EvidenceCode: backupasset.FailureEvidenceMissingSummary,
	}}

	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}

	result := manager.executeProvider(context.Background(), model.Task{ID: attempt.Restic.TaskID, ExecutorType: "restic", RsyncSource: "/source"}, attempt.Restic.TaskRunID, "manual", "", nil, nil, nil)
	if !errors.Is(result.Err, deferErr) || result.ExitCode != 0 || !result.Managed || result.WarningCode != backupasset.FailurePublicationSessionAbandoned {
		t.Fatalf("defer failure result=%+v", result)
	}
	if session.abandonCalls != 1 || session.deferCall == nil {
		t.Fatalf("defer failure cleanup abandons=%d deferral=%+v", session.abandonCalls, session.deferCall)
	}
}

func TestProviderRunnerFailFailureAbandonsWithoutClaimingSuccess(t *testing.T) {
	attempt := publicationResticAttempt(7, 9)
	providerErr := errors.New("FAKE_PROVIDER_NONZERO_FOR_TEST_ONLY")
	failErr := errors.New("FAKE_PUBLICATION_FAIL_DB_FAILURE_FOR_TEST_ONLY")
	session := &publicationExecutionFake{mode: publication.ModeEvidence, attempt: attempt, failErr: failErr}
	evidence := &evidenceExecutorFake{result: executor.PublicationExecutionResult{
		ExitCode: 23, Completion: backupasset.CompletionKnownNonzero,
	}, err: providerErr}
	manager := &Manager{executorFactory: executorFactoryFake{executor: evidence}, publicationCoordinator: &publicationCoordinatorFake{execution: session}}

	result := manager.executeProvider(context.Background(), model.Task{ID: attempt.Restic.TaskID, ExecutorType: "restic", RsyncSource: "/source"}, attempt.Restic.TaskRunID, "manual", "", nil, nil, nil)
	if !errors.Is(result.Err, providerErr) || !errors.Is(result.Err, failErr) || result.ExitCode != 23 || !result.Managed {
		t.Fatalf("fail failure result=%+v", result)
	}
	if session.failCode != backupasset.FailureProviderNonzeroExit || session.abandonCalls != 1 {
		t.Fatalf("fail failure cleanup code=%q abandons=%d", session.failCode, session.abandonCalls)
	}
}

type executorFactoryFake struct{ executor executor.Executor }

func (factory executorFactoryFake) Resolve(string) executor.Executor { return factory.executor }

type evidenceExecutorFake struct {
	request executor.PublicationExecutionRequest
	result  executor.PublicationExecutionResult
	err     error
	run     func(context.Context, executor.PublicationExecutionRequest) (executor.PublicationExecutionResult, error)
}

func (fake *evidenceExecutorFake) Run(context.Context, model.Task, executor.LogFunc, executor.ProgressFunc) (int, error) {
	return -1, nil
}

func (fake *evidenceExecutorFake) RunWithPublication(ctx context.Context, request executor.PublicationExecutionRequest, _ executor.LogFunc, _ executor.ProgressFunc) (executor.PublicationExecutionResult, error) {
	fake.request = request
	if fake.run != nil {
		return fake.run(ctx, request)
	}
	return fake.result, fake.err
}

type preChildExecutorFake struct {
	calls atomic.Int32
}

func (fake *preChildExecutorFake) Run(context.Context, model.Task, executor.LogFunc, executor.ProgressFunc) (int, error) {
	fake.calls.Add(1)
	return -1, &executor.NoProcessStartError{Err: context.Canceled}
}

type publicationCoordinatorFake struct {
	run       publication.Run
	execution publication.Execution
	err       error
}

func (fake *publicationCoordinatorFake) Prepare(_ context.Context, run publication.Run) (publication.Execution, error) {
	fake.run = run
	return fake.execution, fake.err
}

type publicationExecutionFake struct {
	mode                           publication.ExecutionMode
	attempt                        provider.TaggedPublicationAttempt
	commit                         *provider.ProviderCommit
	deferCall                      *publication.Deferral
	deferContext                   context.Context
	requireLiveFinalizationContext bool
	deferErr                       error
	failCode                       backupasset.PublicationFailureCode
	failContext                    context.Context
	failErr                        error
	rejectCode                     backupasset.PublicationFailureCode
	rejectContext                  context.Context
	rejectErr                      error
	recordErr                      error
	abandonErr                     error
	abandonCause                   error
	abandonCalls                   int
	rsyncInput                     *provider.RsyncTreePublicationInput
	rcloneInput                    *provider.RclonePublicationInput
}

func (fake *publicationExecutionFake) Mode() publication.ExecutionMode { return fake.mode }
func (fake *publicationExecutionFake) Attempt() *provider.TaggedPublicationAttempt {
	copy := fake.attempt
	return &copy
}
func (*publicationExecutionFake) Context() context.Context { return context.Background() }
func (*publicationExecutionFake) Cancel(error) error       { return nil }
func (fake *publicationExecutionFake) Abandon(cause error) error {
	fake.abandonCalls++
	fake.abandonCause = cause
	return fake.abandonErr
}
func (fake *publicationExecutionFake) CompleteCompatibility(context.Context) error {
	return nil
}
func (fake *publicationExecutionFake) RsyncTreePublicationInput() (provider.RsyncTreePublicationInput, error) {
	if fake.rsyncInput == nil {
		return provider.RsyncTreePublicationInput{}, errors.New("FAKE_RSYNC_PUBLICATION_INPUT_NOT_CONFIGURED")
	}
	copy := *fake.rsyncInput
	copy.MarkerKey = append([]byte(nil), copy.MarkerKey...)
	return copy, nil
}
func (fake *publicationExecutionFake) RclonePublicationInput() (provider.RclonePublicationInput, error) {
	if fake.rcloneInput == nil {
		return provider.RclonePublicationInput{}, errors.New("FAKE_RCLONE_PUBLICATION_INPUT_NOT_CONFIGURED")
	}
	copy := *fake.rcloneInput
	return copy, nil
}
func (fake *publicationExecutionFake) RecordProviderCommit(ctx context.Context, commit provider.ProviderCommit) (publication.Outcome, error) {
	copy := commit
	fake.commit = &copy
	if fake.recordErr != nil {
		return publication.Outcome{}, fake.recordErr
	}
	pointID := ""
	if fake.attempt.Restic != nil {
		pointID = fake.attempt.Restic.RecoveryPointID
	} else if fake.attempt.RsyncTree != nil {
		pointID = fake.attempt.RsyncTree.RecoveryPointID
	} else if fake.attempt.Rclone != nil {
		pointID = fake.attempt.Rclone.RecoveryPointID
	}
	_ = ctx
	return publication.Outcome{RecoveryPointID: pointID, State: backupasset.RecoveryPointVerifying, ProviderCommitRecorded: true}, nil
}
func (fake *publicationExecutionFake) Defer(ctx context.Context, deferral publication.Deferral) error {
	copy := deferral
	fake.deferCall = &copy
	fake.deferContext = ctx
	if fake.requireLiveFinalizationContext {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return fake.deferErr
}
func (fake *publicationExecutionFake) Reject(ctx context.Context, code backupasset.PublicationFailureCode) error {
	fake.rejectCode = code
	fake.rejectContext = ctx
	return fake.rejectErr
}
func (fake *publicationExecutionFake) Fail(ctx context.Context, code backupasset.PublicationFailureCode) error {
	fake.failCode = code
	fake.failContext = ctx
	return fake.failErr
}

var _ publication.Coordinator = (*publicationCoordinatorFake)(nil)
var _ publication.Execution = (*publicationExecutionFake)(nil)
var _ executor.PublicationExecutor = (*evidenceExecutorFake)(nil)

func publicationResticAttempt(taskID, taskRunID uint) provider.TaggedPublicationAttempt {
	return provider.NewResticPublicationAttempt(provider.ResticAttemptV1{
		Provider:             backupasset.ProviderRestic,
		RepositoryID:         strings.Repeat("a", 32),
		RepositoryIdentity:   provider.NativeResticIdentityPrefix + strings.Repeat("f", 64),
		TaskRepositoryLinkID: strings.Repeat("b", 32),
		RecoveryPointID:      strings.Repeat("c", 32),
		TaskID:               taskID,
		TaskRunID:            taskRunID,
		RequiredTags:         [2]string{"xirang.link.v1.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "xirang.point.v1.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		PointDeadlineAt:      time.Date(2026, 7, 14, 13, 0, 0, 0, time.UTC),
		CapabilityRevision:   1,
		AdapterRevision:      "restic-v1",
	})
}

func publicationRsyncAttempt(taskID, taskRunID uint) provider.TaggedPublicationAttempt {
	pointID := strings.Repeat("a", 32)
	attemptID := strings.Repeat("b", 32)
	return provider.NewRsyncTreePublicationAttempt(provider.RsyncTreeAttemptV1{
		RepositoryID: strings.Repeat("c", 32), TaskRepositoryLinkID: strings.Repeat("d", 32), RecoveryPointID: pointID, AttemptID: attemptID,
		TaskID: taskID, TaskRunID: taskRunID, PublicationMode: backupasset.PublicationVersionedFullCopy,
		PointDeadlineAt: time.Date(2026, 7, 15, 13, 0, 0, 0, time.UTC), ExpectedTaskRevision: 1,
		RepositoryMarkerDigest: strings.Repeat("e", 64), ManagedRootIdentityDigest: strings.Repeat("f", 64),
		StagingComponent: pointID + "." + attemptID, FinalComponent: pointID, CommandProfileVersion: 1,
		PreflightID: strings.Repeat("1", 32), PreflightDigest: strings.Repeat("2", 64),
	})
}

func publicationRcloneAttempt(taskID, taskRunID uint) provider.TaggedPublicationAttempt {
	preparedAt := time.Date(2026, 7, 16, 1, 0, 0, 0, time.UTC)
	pointID := strings.Repeat("a", 32)
	attemptID := strings.Repeat("b", 32)
	return provider.NewRclonePublicationAttempt(provider.RcloneAttemptV1{
		SchemaVersion: 1, LayoutVersion: 1, MinimumRuntimeRevision: 1, Provider: backupasset.ProviderRclone,
		RepositoryID: strings.Repeat("c", 32), TaskRepositoryLinkID: strings.Repeat("d", 32),
		RecoveryPointID: pointID, AttemptID: attemptID, TaskID: taskID, TaskRunID: taskRunID, Trigger: "manual",
		PublicationMode: backupasset.PublicationVersionedPrefix, CaptureStartedAt: preparedAt.Add(-time.Second),
		PreparedAt: preparedAt, PointDeadlineAt: preparedAt.Add(time.Hour), ExpectedTaskRevision: 1,
		BindingRevision: 2, ConfigRevision: 3, ConfigDigest: strings.Repeat("1", 64), CapabilityRevision: 4,
		CredentialRevision: 5, PreflightID: strings.Repeat("e", 32), PreflightRevision: 6,
		PreflightDigest: strings.Repeat("2", 64), ManifestSchemaRevision: 1, ManifestLimitsRevision: 1,
		ManifestLimitsDigest: strings.Repeat("3", 64), RepositoryIdentityDigest: strings.Repeat("4", 64),
		ManagedRootIdentityDigest: strings.Repeat("5", 64), ChildFenceDigest: strings.Repeat("6", 64),
		LegacyOriginEvidenceDigest: strings.Repeat("7", 64),
		Portable: &provider.RclonePortableAttemptV1{
			AttemptComponent: pointID + "." + attemptID, DataComponent: "data", ControlComponent: "control",
			AttemptMarkerDigest:      strings.Repeat("8", 64),
			ExpectedConsistencyClass: string(backupasset.RcloneConsistencyObservationallyStable),
			ExpectedHashFidelity:     string(backupasset.RcloneHashDownloadVerifiedBytes),
		},
	})
}
