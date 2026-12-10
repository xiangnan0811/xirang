package recovery

import (
	"context"
	"errors"
)

var errPreflightPlanBudget = errors.New("preflight plan budget expired")

// preflightBudgetError preserves an earlier parent deadline or cancellation,
// while mapping expiration of the persisted plan's own budget to a conflict.
func preflightBudgetError(parent, work context.Context, stage string, err error) error {
	if parent.Err() != nil {
		return diagnosePreflightFailure(parent, stage, "", err, parent.Err())
	}
	if errors.Is(context.Cause(work), errPreflightPlanBudget) {
		if priorStage, _ := PreflightFailureDetail(err); priorStage != "unknown" {
			stage = priorStage
		}
		return &preflightFailure{stage: stage, reason: "plan_expired", cause: ErrRecoveryPreflightConflict}
	}
	return err
}

// preflightFailure carries only closed diagnostic labels. The error identity is
// kept separately so callers retain the existing errors.Is and HTTP behavior.
type preflightFailure struct {
	stage  string
	reason string
	cause  error
}

func (failure *preflightFailure) Error() string    { return "recovery preflight failed" }
func (failure *preflightFailure) GoString() string { return failure.Error() }
func (failure *preflightFailure) Unwrap() error    { return failure.cause }

// PreflightFailureDetail returns server-side labels; it never exposes a cause.
func PreflightFailureDetail(err error) (string, string) {
	var failure *preflightFailure
	if errors.As(err, &failure) {
		return failure.stage, failure.reason
	}
	return "unknown", "unavailable"
}

// original supplies only diagnostic classification; mapped is the error that
// the existing boundary returned before diagnostics were added.
func diagnosePreflightFailure(ctx context.Context, stage, reason string, original, mapped error) error {
	var previous *preflightFailure
	if errors.As(original, &previous) {
		if previous.stage != "" {
			stage = previous.stage
		}
		if previous.reason != "" {
			reason = previous.reason
		}
	}
	if ctx != nil && ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "deadline"
		} else if errors.Is(ctx.Err(), context.Canceled) {
			reason = "canceled"
		}
	} else if errors.Is(original, context.DeadlineExceeded) {
		reason = "deadline"
	} else if errors.Is(original, context.Canceled) {
		reason = "canceled"
	} else if reason == "" && errors.Is(original, ErrRecoveryTargetChanged) {
		reason = "target_state"
	}
	if reason == "" {
		reason = "unavailable"
	}
	return &preflightFailure{stage: stage, reason: reason, cause: mapped}
}
