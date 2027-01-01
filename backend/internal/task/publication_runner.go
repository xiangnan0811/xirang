package task

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupasset/publication"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
	"xirang/backend/internal/task/executor"
	"xirang/backend/internal/task/localpaths"
)

type providerRunResult struct {
	ExitCode int
	Err      error
	// ExecutorNotInvoked is authoritative only for exits before the selected
	// executor's Run/RunWithPublication method is called.
	ExecutorNotInvoked bool
	PreparationFailed  bool
	SuppressRetry      bool
	Managed            bool
	WarningCode        backupasset.PublicationFailureCode
}

type publicationFinalization struct {
	result    providerRunResult
	finalized bool
}

func shouldRunLegacyVerification(result providerRunResult, policy *model.Policy) bool {
	return !result.Managed && policy != nil && policy.VerifyEnabled
}

func providerResultFromExecutor(exitCode int, err error) providerRunResult {
	result := providerRunResult{ExitCode: exitCode, Err: err}
	var unknownErr *executor.RemoteExecutionUnknownError
	if errors.As(err, &unknownErr) {
		// The remote may have accepted or partially applied the write. Never
		// retry automatically or clear the mutable-generation latch.
		result.SuppressRetry = true
	}
	return result
}

// An interrupted capture can have two independent cleanup outcomes. Keep the
// original error tree intact for retry, timeout and cancellation decisions.
func composedCleanupMessage(prefix string, err error) string {
	var database, writer bool
	var visit func(error)
	visit = func(e error) {
		switch cause := e.(type) {
		case *executor.RemoteExecutionUnknownError:
			if errors.Is(cause, executor.ErrWriterRestorationUnknown) {
				writer = true
			} else {
				database = true
			}
		case interface{ Unwrap() []error }:
			for _, child := range cause.Unwrap() {
				visit(child)
			}
		case interface{ Unwrap() error }:
			visit(cause.Unwrap())
		}
	}
	visit(err)
	if writer {
		prefix += "，未确认应用容器已解除暂停，请检查所选容器的运行状态"
	}
	if database {
		prefix += "，数据库进程及暂存清理未确认"
	}
	return prefix
}

func newPublicationCleanupContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(parent), sshutil.CommandExecutionJoinTimeout)
}

func invokeBeforeProvider(ctx context.Context, beforeExecutor func() error) error {
	if beforeExecutor == nil {
		return nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return &executor.NoProcessStartError{Err: err}
		}
	}
	if err := beforeExecutor(); err != nil {
		return err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return &executor.NoProcessStartError{Err: err}
		}
	}
	return nil
}

// executeProvider keeps TaskRun transfer truth separate from asynchronous
// recovery-point publication. A successful evidence transfer returns as soon
// as its exact commit fact is durable; manifest work remains with the worker.
// beforeExecutor runs after publication admission/preconditions and immediately
// before the provider's mutating invocation.
func (m *Manager) executeProvider(
	ctx context.Context,
	taskEntity model.Task,
	runID uint,
	reason string,
	chainRunID string,
	beforeExecutor func() error,
	logf executor.LogFunc,
	progressf executor.ProgressFunc,
) (providerResult providerRunResult) {
	return m.executeProviderWithCapture(ctx, taskEntity, runID, reason, chainRunID, beforeExecutor, logf, progressf, nil, nil)
}

func (m *Manager) executeProviderWithCapture(
	ctx context.Context, taskEntity model.Task, runID uint, reason, chainRunID string,
	beforeExecutor func() error, logf executor.LogFunc, progressf executor.ProgressFunc,
	capture *executor.RsyncBackupCapture, export *executor.RsyncExport,
) (providerResult providerRunResult) {
	if m == nil || m.executorFactory == nil {
		return providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: task executor factory unavailable", backupasset.ErrInvalidState), ExecutorNotInvoked: true}
	}
	providerKind := strings.ToLower(strings.TrimSpace(taskEntity.ExecutorType))
	composed := providerKind == backupsource.ExecutorType
	if composed {
		if m.publicationCoordinator == nil {
			return providerRunResult{ExitCode: -1, Err: backupasset.ErrCapabilityUnavailable, Managed: true, ExecutorNotInvoked: true}
		}
		providerKind = string(backupasset.ProviderRsync)
	}
	exec := m.executorFactory.Resolve(providerKind)
	if exec == nil {
		return providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: task executor unavailable", backupasset.ErrInvalidState), ExecutorNotInvoked: true}
	}
	compatibilityExecutor := exec
	if capture != nil {
		factory, ok := m.executorFactory.(executor.CapturedRsyncFactory)
		if !ok {
			return providerRunResult{ExitCode: -1, Err: fmt.Errorf("executor factory does not support captured Rsync backups"), ExecutorNotInvoked: true}
		}
		compatibilityExecutor = factory.ResolveRsyncBackupCapture(capture)
		if compatibilityExecutor == nil {
			return providerRunResult{ExitCode: -1, Err: fmt.Errorf("captured Rsync executor unavailable"), ExecutorNotInvoked: true}
		}
	}
	if m.publicationCoordinator == nil || (providerKind != "restic" && providerKind != "rsync" && providerKind != "rclone") {
		if beforeErr := invokeBeforeProvider(ctx, beforeExecutor); beforeErr != nil {
			return providerRunResult{ExitCode: -1, Err: beforeErr, ExecutorNotInvoked: true}
		}
		exitCode, err := compatibilityExecutor.Run(ctx, taskEntity, logf, progressf)
		return providerResultFromExecutor(exitCode, err)
	}

	audit, err := taskPublicationAuditContext(runID)
	if err != nil {
		return providerRunResult{ExitCode: -1, Err: err, Managed: true, ExecutorNotInvoked: true}
	}
	session, err := m.publicationCoordinator.Prepare(ctx, publication.Run{
		Task: taskEntity, TaskRunID: runID, Trigger: reason, ChainRunID: chainRunID, Audit: audit,
	})
	if err != nil {
		return providerRunResult{ExitCode: -1, Err: err, Managed: true, ExecutorNotInvoked: true}
	}
	if session == nil {
		return providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: nil publication session", backupasset.ErrInvalidState), Managed: true, ExecutorNotInvoked: true}
	}

	// Finalization is complete only after the persistence handoff succeeds and
	// the execution implementation has released its admission token. A provider
	// return, or an attempted fallback, is not enough to mark this fact.
	publicationFinalized := false
	defer func() {
		if publicationFinalized {
			return
		}
		if abandonErr := session.Abandon(backupasset.ErrPublicationSessionAbandoned); abandonErr != nil {
			providerResult.WarningCode = backupasset.FailurePublicationSessionAbandoned
			providerResult.Err = &publicationOutcomeError{"恢复点发布会话收尾失败", errors.Join(providerResult.Err, abandonErr)}
		}
	}()

	rejectPrecondition := func(result providerRunResult) providerRunResult {
		result.ExecutorNotInvoked = true
		cleanupCtx, cleanupCancel := newPublicationCleanupContext(ctx)
		finalization := rejectPublicationPrecondition(cleanupCtx, session, result)
		if providerKind == "rclone" && !finalization.finalized {
			finalization.result.SuppressRetry = true
		}
		cleanupCancel()
		publicationFinalized = finalization.finalized
		return finalization.result
	}

	commandCtx := session.Context()
	if commandCtx == nil {
		return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: publication execution context unavailable", backupasset.ErrInvalidState), Managed: true})
	}
	if session.Mode() == publication.ModeCompatibility || session.Mode() == publication.ModeResticBootstrap {
		if session.Mode() == publication.ModeResticBootstrap && providerKind != "restic" {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: Restic bootstrap requires Restic executor", backupasset.ErrInvalidState), Managed: true})
		}
		taskEntity.ResticBootstrapOnly = session.Mode() == publication.ModeResticBootstrap
		if taskEntity.ResticBootstrapOnly {
			bootstrap, ok := session.(publication.ResticBootstrapExecution)
			if !ok {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: Restic bootstrap authorization unavailable", backupasset.ErrInvalidState), Managed: true})
			}
			taskEntity.ResticBootstrapIdentity = bootstrap.ResticBootstrapIdentity()
			taskEntity.ConfirmResticBootstrap = bootstrap.ConfirmResticBootstrap
		}
		if export != nil && capture == nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: errors.New("数据库备份缺少捕获副本"), Managed: true})
		}
		if composed {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: backupasset.ErrCapabilityUnavailable, Managed: true})
		}
		var beforeErr error
		if providerKind == "rsync" {
			beforeErr = m.validateReservedRuntimeOperand(commandCtx, localpaths.RsyncTarget(taskEntity), "备份目标路径")
		}
		if beforeErr == nil {
			beforeErr = invokeBeforeProvider(commandCtx, beforeExecutor)
		}
		if beforeErr != nil {
			cleanupCtx, cleanupCancel := newPublicationCleanupContext(ctx)
			completeErr := session.CompleteCompatibility(cleanupCtx)
			cleanupCancel()
			publicationFinalized = completeErr == nil
			result := providerRunResult{ExitCode: -1, Err: beforeErr, Managed: true, ExecutorNotInvoked: true}
			if completeErr != nil {
				result.Err = errors.Join(result.Err, completeErr)
			}
			return result
		}
		exitCode, runErr := compatibilityExecutor.Run(commandCtx, taskEntity, logf, progressf)
		cleanupCtx, cleanupCancel := newPublicationCleanupContext(ctx)
		completeErr := session.CompleteCompatibility(cleanupCtx)
		cleanupCancel()
		publicationFinalized = completeErr == nil
		if runErr != nil {
			if completeErr != nil {
				runErr = errors.Join(runErr, completeErr)
			}
			return providerResultFromExecutor(exitCode, runErr)
		}
		return providerResultFromExecutor(exitCode, completeErr)
	}
	if session.Mode() != publication.ModeEvidence || session.Attempt() == nil {
		return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: invalid publication evidence session", backupasset.ErrInvalidState), Managed: true})
	}
	publicationExecutor, ok := exec.(executor.PublicationExecutor)
	if !ok {
		return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: provider executor has no publication lane", backupasset.ErrInvalidState), Managed: true})
	}
	attempt := session.Attempt()
	if attempt == nil {
		return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: missing tagged publication attempt", backupasset.ErrInvalidState), Managed: true})
	}
	request := executor.PublicationExecutionRequest{Task: taskEntity, TaskRunID: runID, Attempt: *attempt}
	recoveryPointID := ""
	switch providerKind {
	case "restic":
		resticAttempt, attemptErr := attempt.ResticAttempt()
		if attemptErr != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: attemptErr, Managed: true})
		}
		recoveryPointID = resticAttempt.RecoveryPointID
	case "rsync":
		rsyncAttempt, attemptErr := attempt.RsyncTreeAttempt()
		if attemptErr != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: attemptErr, Managed: true})
		}
		inputProvider, ok := session.(interface {
			RsyncTreePublicationInput() (provider.RsyncTreePublicationInput, error)
		})
		if !ok {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: managed Rsync publication input is unavailable", backupasset.ErrInvalidState), Managed: true})
		}
		input, inputErr := inputProvider.RsyncTreePublicationInput()
		if inputErr != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: inputErr, Managed: true})
		}
		if err := m.validateReservedRuntimeOperand(commandCtx, input.ManagedRoot, "备份目标路径"); err != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: err, Managed: true})
		}
		if composed {
			if err := provider.CheckComposedPublicationRoot(commandCtx, input.ManagedRoot, rsyncAttempt); err != nil {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: err, Managed: true, PreparationFailed: true})
			}
		} else {
			if recorder, ok := session.(interface {
				RecordRsyncNamespace(context.Context, backupsource.NamespaceEvidence) error
			}); ok {
				request.RecordRsyncNamespace = recorder.RecordRsyncNamespace
			}
		}
		if !composed && input.Source.Remote == nil {
			if err := m.validateReservedRuntimeOperand(commandCtx, input.Source.LocalPath, "备份源路径"); err != nil {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: err, Managed: true})
			}
		}
		if export != nil {
			if capture != nil || composed {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: errors.New("数据库备份发布模式不匹配"), Managed: true})
			}
			input.DatabaseExport = &provider.RsyncDatabaseExport{Filename: export.Filename, Write: export.Write}
		}
		request.RsyncTreeInput = &input
		recoveryPointID = rsyncAttempt.RecoveryPointID
	case "rclone":
		rcloneAttempt, attemptErr := attempt.RcloneAttempt()
		if attemptErr != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: attemptErr, Managed: true})
		}
		inputProvider, ok := session.(interface {
			RclonePublicationInput() (provider.RclonePublicationInput, error)
		})
		if !ok {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: managed Rclone publication input is unavailable", backupasset.ErrInvalidState), Managed: true})
		}
		input, inputErr := inputProvider.RclonePublicationInput()
		if inputErr != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: inputErr, Managed: true})
		}
		request.RcloneInput = &input
		recoveryPointID = rcloneAttempt.RecoveryPointID
	default:
		return rejectPrecondition(providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: unsupported managed publication provider", backupasset.ErrInvalidState), Managed: true})
	}
	if composed {
		captureCtx := commandCtx
		var prior executor.RecoverySourceEvidence
		var recovered bool
		cfg, err := backupsource.Decode(taskEntity.BackupSourcesJSON)
		if err != nil {
			return rejectPrecondition(providerRunResult{ExitCode: -1, Err: backupasset.ErrInvalidState, Managed: true})
		}
		if cfg.Version == 2 {
			prior, recovered, err = loadRecoverySourceEvidence(commandCtx, m.db, taskEntity)
			if err != nil {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: err, Managed: true})
			}
			if recovered {
				captureCtx = executor.WithRecoverySourceEvidence(commandCtx, prior)
			}
		}
		prepared, err := executor.PrepareComposedBackupWithNodes(captureCtx, taskEntity, m.recoveryCredentialLoader(prior), logf, progressf, m.composedNodes(taskEntity))
		if err != nil {
			result := providerResultFromExecutor(-1, err)
			result.Managed = true
			return rejectPrecondition(result)
		}
		defer func() {
			if err := prepared.Close(); err != nil && logf != nil {
				logf("warn", "多来源备份暂存目录清理失败")
			}
		}()
		if recovered {
			current, ok, err := loadRecoverySourceEvidence(commandCtx, m.db, taskEntity)
			if err != nil || !ok || !reflect.DeepEqual(prior, current) {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: ErrFollowupScope, Managed: true})
			}
		}
		if evidence, available := prepared.NamespaceEvidence(); available {
			recorder, ok := session.(interface {
				RecordComposedSourceNamespace(context.Context, backupsource.NamespaceEvidence) error
			})
			if !ok {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: backupasset.ErrCapabilityUnavailable, Managed: true})
			}
			if err := recorder.RecordComposedSourceNamespace(commandCtx, evidence); err != nil {
				return rejectPrecondition(providerRunResult{ExitCode: -1, Err: err, Managed: true})
			}
		}
		request.ComposedCapture = prepared
	}
	if beforeErr := invokeBeforeProvider(commandCtx, beforeExecutor); beforeErr != nil {
		return rejectPrecondition(providerRunResult{ExitCode: -1, Err: beforeErr, Managed: true})
	}
	result, runErr := publicationExecutor.RunWithPublication(commandCtx, request, logf, progressf)

	// Do not spend the bounded cleanup budget while the Provider is running.
	// WithoutCancel preserves the audit/dependency values while allowing the
	// post-provider transaction to receive its own complete join window.
	cleanupCtx, cleanupCancel := newPublicationCleanupContext(ctx)
	finalization := m.finishPublicationExecutionState(cleanupCtx, session, result, runErr)
	cleanupCancel()
	publicationFinalized = finalization.finalized
	providerResult = finalization.result
	if providerResult.WarningCode != "" && logf != nil {
		logf("warn", fmt.Sprintf("恢复点发布未提交: point_id=%s code=%s", recoveryPointID, providerResult.WarningCode))
	}
	return providerResult
}

func rejectPublicationPrecondition(ctx context.Context, session publication.Execution, result providerRunResult) publicationFinalization {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := session.Reject(ctx, backupasset.FailurePublicationPreconditionMissing); err != nil {
		if result.PreparationFailed {
			result.SuppressRetry = true
			result.Err = &publicationOutcomeError{result.Err.Error() + "，拒绝发布未确认", errors.Join(result.Err, err)}
		} else if result.Err == nil {
			result.Err = err
		} else {
			result.Err = errors.Join(result.Err, err)
		}
		return publicationFinalization{result: result}
	}
	return publicationFinalization{result: result, finalized: true}
}

func (m *Manager) finishPublicationExecutionState(ctx context.Context, session publication.Execution, result executor.PublicationExecutionResult, runErr error) publicationFinalization {
	if session == nil {
		return publicationFinalization{result: providerRunResult{ExitCode: -1, Err: fmt.Errorf("%w: publication execution unavailable", backupasset.ErrInvalidState), Managed: true}}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	attempt := session.Attempt()
	if attempt != nil && attempt.Provider == backupasset.ProviderRclone &&
		(runErr != nil || result.Completion != backupasset.CompletionKnownExitZero || result.ExitCode != 0 || result.ProviderCommit == nil || result.EvidenceCode != "") {
		return finishRclonePublicationFailure(ctx, session, result, runErr)
	}
	if result.PreparationFailed(runErr) {
		base := providerResultFromExecutor(result.ExitCode, runErr)
		base.Managed, base.PreparationFailed = true, true
		return rejectPublicationPrecondition(ctx, session, base)
	}
	base := providerRunResult{ExitCode: result.ExitCode, Managed: true}
	if result.Completion == backupasset.CompletionKnownExitZero && result.ExitCode == 0 {
		if runErr == nil && result.ProviderCommit != nil && result.EvidenceCode == "" {
			if err := recordPublicationCommit(ctx, session, *result.ProviderCommit); err != nil {
				if attempt != nil && attempt.Provider == backupasset.ProviderRsync {
					return unconfirmedRsyncCommit(base, err)
				}
				base.WarningCode = backupasset.FailurePublicationSessionAbandoned
				return publicationFinalization{result: base}
			}
			return publicationFinalization{result: base, finalized: true}
		}
		if runErr == nil && result.ProviderCommit == nil && attempt != nil && attempt.Provider == backupasset.ProviderRestic &&
			backupasset.ValidatePublicationDeferral(result.Completion, result.EvidenceCode) == nil {
			if err := session.Defer(ctx, publication.Deferral{Completion: result.Completion, Code: result.EvidenceCode}); err != nil {
				base.Err = err
				base.WarningCode = backupasset.FailurePublicationSessionAbandoned
				base.SuppressRetry = true
				return publicationFinalization{result: base}
			}
			base.WarningCode = result.EvidenceCode
			return publicationFinalization{result: base, finalized: true}
		}
		// A successful copy can still fail after rename. Leave its original
		// lease for reconciliation without inventing a transfer failure.
		if runErr != nil && attempt != nil && attempt.Provider == backupasset.ProviderRsync && result.ProviderCommit == nil &&
			(result.EvidenceCode == "" || result.EvidenceCode == backupasset.FailureManifestUnavailable) {
			return unconfirmedRsyncCommit(base, runErr)
		}
	}
	if result.Completion == backupasset.CompletionKnownNonzero && result.ExitCode > 0 && runErr != nil && result.ProviderCommit == nil &&
		(result.EvidenceCode == "" || result.EvidenceCode == backupasset.FailureProviderNonzeroExit) {
		base.Err = runErr
		if err := session.Fail(ctx, backupasset.FailureProviderNonzeroExit); err != nil {
			base.Err = errors.Join(runErr, err)
			return publicationFinalization{result: base}
		}
		return publicationFinalization{result: base, finalized: true}
	}

	// Missing and contradictory evidence cannot prove the writer did not run.
	if result.Completion != backupasset.CompletionOutcomeUnknown || result.ExitCode != provider.UnknownProviderExitCode ||
		result.ProviderCommit != nil || result.EvidenceCode != "" {
		runErr = errors.Join(backupasset.ErrInvalidState, runErr)
	}
	base.ExitCode = provider.UnknownProviderExitCode
	base.SuppressRetry = true
	base.WarningCode = publicationUnknownOutcomeCode(runErr)
	deferErr := session.Defer(ctx, publication.Deferral{Completion: backupasset.CompletionOutcomeUnknown, Code: base.WarningCode})
	if deferErr != nil {
		base.WarningCode = backupasset.FailurePublicationSessionAbandoned
	}
	base.Err = &publicationOutcomeError{"恢复点写入结果未确认，已停止自动重试", errors.Join(runErr, deferErr)}
	return publicationFinalization{result: base, finalized: deferErr == nil}
}

// Keep the diagnostic safe even when a provider and cleanup both return errors.
type publicationOutcomeError struct {
	message string
	cause   error
}

func (e *publicationOutcomeError) Error() string { return e.message }
func (e *publicationOutcomeError) Unwrap() error { return e.cause }

func unconfirmedRsyncCommit(base providerRunResult, cause error) publicationFinalization {
	base.Err = &publicationOutcomeError{"Rsync 传输已结束，恢复点提交未确认", cause}
	base.WarningCode = backupasset.FailurePublicationSessionAbandoned
	base.SuppressRetry = true
	return publicationFinalization{result: base}
}

func finishRclonePublicationFailure(ctx context.Context, session publication.Execution, result executor.PublicationExecutionResult, runErr error) publicationFinalization {
	if runErr == nil {
		runErr = fmt.Errorf("%w: managed Rclone publication completion is unproven", backupasset.ErrInvalidState)
	}
	fact := provider.ClassifyRclonePublicationFailure(runErr)
	// A contradictory generic result cannot strengthen a typed fact.
	if result.ProviderCommit != nil || result.EvidenceCode != "" ||
		fact.KnownNonzero && (result.Completion != backupasset.CompletionKnownNonzero || result.ExitCode != fact.ExitCode) ||
		(fact.Unattempted || fact.CompletionUnproven) && (result.Completion != "" || result.ExitCode != provider.UnknownProviderExitCode) {
		fact = provider.RclonePublicationFailure{ExitCode: provider.UnknownProviderExitCode}
	}
	base := providerRunResult{ExitCode: provider.UnknownProviderExitCode, Err: runErr, Managed: true}
	if fact.Unattempted {
		finalization := rejectPublicationPrecondition(ctx, session, base)
		if !finalization.finalized {
			finalization.result.SuppressRetry = true
		}
		return finalization
	}
	if fact.KnownNonzero || fact.CompletionUnproven {
		code := backupasset.FailureProviderCompletionUnproven
		if fact.KnownNonzero {
			code = backupasset.FailureProviderNonzeroExit
			base.ExitCode = fact.ExitCode
		}
		if err := session.Fail(ctx, code); err != nil {
			base.Err = errors.Join(runErr, err)
			base.SuppressRetry = true
			return publicationFinalization{result: base}
		}
		return publicationFinalization{result: base, finalized: true}
	}
	code := publicationUnknownOutcomeCode(runErr)
	base.SuppressRetry = true
	base.WarningCode = code
	if err := session.Defer(ctx, publication.Deferral{Completion: backupasset.CompletionOutcomeUnknown, Code: code, RcloneWriterQuiesced: fact.WriterQuiesced}); err != nil {
		base.Err = errors.Join(runErr, err)
		base.WarningCode = backupasset.FailurePublicationSessionAbandoned
		return publicationFinalization{result: base}
	}
	return publicationFinalization{result: base, finalized: true}
}

func recordPublicationCommit(ctx context.Context, session publication.Execution, evidence provider.ProviderCommit) error {
	for {
		_, err := session.RecordProviderCommit(ctx, evidence)
		if !errors.Is(err, backupasset.ErrPublicationUnconfirmed) {
			return err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return backupasset.ErrPublicationUnconfirmed
		case <-timer.C:
		}
	}
}

func publicationUnknownOutcomeCode(err error) backupasset.PublicationFailureCode {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, sshutil.ErrCommandTimeout):
		return backupasset.FailureProviderTimeout
	case errors.Is(err, context.Canceled):
		return backupasset.FailureProviderCanceled
	case errors.Is(err, sshutil.ErrCommandOutputLimit):
		return backupasset.FailureProviderResourceLimit
	default:
		return backupasset.FailureProviderOutcomeUnknown
	}
}

func taskPublicationAuditContext(runID uint) (backupasset.PublicationAuditContext, error) {
	if runID == 0 {
		return backupasset.PublicationAuditContext{}, fmt.Errorf("%w: TaskRun ID is required", backupasset.ErrInvalidState)
	}
	sum := sha256.Sum256([]byte("xirang.publication.correlation.v1\x00" + strconv.FormatUint(uint64(runID), 10)))
	return backupasset.NewSystemPublicationAuditContext("pub-" + hex.EncodeToString(sum[:16]))
}
