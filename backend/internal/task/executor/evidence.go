package executor

import (
	"context"
	"errors"
	"os"
	"syscall"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupasset/provider"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

const (
	maxResticEvidenceConfigBytes  = 1 << 20
	maxResticEvidenceExcludes     = 256
	maxResticEvidenceExcludeBytes = 4096
)

// PublicationExecutionRequest carries the coordinator-owned, tagged exact
// publication attempt into a provider executor. Repository access and secrets
// are intentionally absent: they belong to the validated Provider binding.
type PublicationExecutionRequest struct {
	Task                 model.Task
	TaskRunID            uint
	Attempt              provider.TaggedPublicationAttempt
	RsyncTreeInput       *provider.RsyncTreePublicationInput
	RcloneInput          *provider.RclonePublicationInput
	ComposedCapture      *ComposedBackupCapture
	RecordRsyncNamespace func(context.Context, backupsource.NamespaceEvidence) error
}

// PublicationExecutionResult deliberately preserves the transfer outcome
// independently from the optional Provider commit fact. The task runner owns
// the resulting database publication transition.
type PublicationExecutionResult struct {
	ExitCode       int
	Completion     backupasset.ProviderCompletionClass
	ProviderCommit *provider.ProviderCommit
	EvidenceCode   backupasset.PublicationFailureCode
	preparation    *preparationError
}

// PreparationFailed requires the exact pair returned before strategy.Execute.
// An empty result alone is also possible after an external write.
func (r PublicationExecutionResult) PreparationFailed(err error) bool {
	return r.preparation != nil && err == r.preparation && r.ExitCode == provider.UnknownProviderExitCode &&
		r.Completion == "" && r.ProviderCommit == nil && r.EvidenceCode == ""
}

type preparationError struct {
	message string
	cause   error
}

func (e *preparationError) Error() string { return e.message }
func (e *preparationError) Unwrap() error { return e.cause }

func preparationFailure(ctx context.Context, stage string, cause error) (PublicationExecutionResult, error) {
	if failure, ok := cause.(*provider.RsyncPreparationError); ok {
		stage = failure.Error()
	}
	if ctx != nil && errors.Is(cause, context.Canceled) && context.Cause(ctx) != nil {
		cause = context.Cause(ctx)
	}
	switch {
	case errors.Is(cause, os.ErrPermission):
		stage += "（权限不足）"
	case errors.Is(cause, syscall.ENOSPC), errors.Is(cause, syscall.EDQUOT):
		stage += "（空间或配额不足）"
	case errors.Is(cause, syscall.EROFS):
		stage += "（文件系统只读）"
	case errors.Is(cause, os.ErrExist):
		stage += "（目标已存在）"
	case errors.Is(cause, backupasset.ErrLeaseFenceLost), errors.Is(cause, backupasset.ErrLeaseDeadlineExceeded):
		stage += "（发布租约已失效）"
	case errors.Is(cause, context.DeadlineExceeded):
		stage += "（已超时）"
	case errors.Is(cause, context.Canceled):
		stage += "（已取消）"
	}
	failure := &preparationError{message: "恢复点发布准备失败：" + stage, cause: cause}
	return PublicationExecutionResult{ExitCode: provider.UnknownProviderExitCode, preparation: failure}, failure
}

// PublicationExecutor is deliberately separate from Executor so legacy
// mutable executors retain their compatibility contracts. Providers receive a
// closed tagged attempt and must never accept an untyped payload here.
type PublicationExecutor interface {
	RunWithPublication(context.Context, PublicationExecutionRequest, LogFunc, ProgressFunc) (PublicationExecutionResult, error)
}
