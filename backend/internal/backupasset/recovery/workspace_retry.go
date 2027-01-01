package recovery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Keep the target's existing error category for callers. Only workspace
// cleanup persists a more specific observation, never the transport error.
var (
	errWorkspaceOwnerMismatch = fmt.Errorf("workspace ownership mismatch: %w", ErrInvalidRecoveryWorkspaceMarker)
	errWorkspaceMissing       = fmt.Errorf("workspace not found: %w", ErrRecoveryTargetChanged)
	errWorkspaceMarkerMissing = fmt.Errorf("workspace marker not found: %w", ErrRecoveryTargetChanged)
	errWorkspaceMarkerInvalid = fmt.Errorf("workspace marker changed: %w", ErrRecoveryTargetChanged)
)

func workspaceCleanupReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return "timeout"
	case errors.Is(err, errWorkspaceMissing):
		return "workspace_missing"
	case errors.Is(err, errWorkspaceMarkerMissing):
		return "marker_missing"
	case errors.Is(err, errWorkspaceOwnerMismatch):
		return "identity_changed"
	case errors.Is(err, errWorkspaceMarkerInvalid), errors.Is(err, ErrInvalidRecoveryWorkspaceMarker):
		return "marker_invalid"
	case errors.Is(err, ErrRecoveryTargetChanged):
		return "identity_changed"
	case errors.Is(err, ErrRecoveryTargetUnavailable), os.IsPermission(err):
		return "access"
	default:
		return "unconfirmed"
	}
}

type workspaceCleanupView struct {
	Status  string     `json:"status"`
	Reason  string     `json:"reason,omitempty"`
	RetryAt *time.Time `json:"retry_at,omitempty"`
}

// Only a repeated missing observation before ownership was established leaves
// a reason without a next check. Legacy pending jobs have neither field.
func workspaceRecheckStopped(reason string, retryAt *time.Time) bool {
	return reason == "workspace_missing" && retryAt == nil
}

func (row recoveryAPIJobRow) workspaceCleanupView() *workspaceCleanupView {
	switch WorkspacePhase(row.WorkspacePhase) {
	case WorkspacePhaseCleaned:
		return &workspaceCleanupView{Status: "cleaned"}
	case WorkspacePhaseCleanupDue:
		if workspaceRecheckStopped(row.WorkspaceCleanupReason, row.WorkspaceCleanupRetryAt) {
			return &workspaceCleanupView{Status: "stopped", Reason: row.WorkspaceCleanupReason}
		}
		if row.WorkspaceCleanupRetryAt == nil {
			return &workspaceCleanupView{Status: "pending"}
		}
		retry := row.WorkspaceCleanupRetryAt.UTC()
		reason := row.WorkspaceCleanupReason
		switch reason {
		case "workspace_missing", "identity_changed", "marker_missing", "marker_invalid", "access", "timeout":
		default:
			reason = "unconfirmed"
		}
		return &workspaceCleanupView{Status: "retry", Reason: reason, RetryAt: &retry}
	default:
		return nil
	}
}

func workspaceRetryDelay(reason string, attempt uint64) time.Duration {
	// Count claims, including takeovers. Bound the shift even for old jobs
	// that have already accumulated thousands of attempts.
	switch reason {
	case "workspace_missing", "marker_missing", "marker_invalid", "identity_changed":
		return time.Hour << min(attempt-1, 3)
	default:
		return min(10*time.Minute<<min(attempt-1, 3), time.Hour)
	}
}

// A failed observation never grants cleanup authority. Refine a changed
// target only after checking ancestors, without following a replaced parent.
func workspaceDirectoryFailure(client recoveryTargetSFTPClient, binding recoveryTargetSessionBinding, jobsPath, jobPath string, err error) error {
	if !errors.Is(err, ErrRecoveryTargetChanged) {
		return err
	}
	if err := validateRecoveryRootPrefixes(client, binding.RootLocator); err != nil {
		return err
	}
	for _, name := range []string{jobsPath, jobPath} {
		info, err := client.Lstat(name)
		if os.IsNotExist(err) {
			return errWorkspaceMissing
		}
		if err != nil {
			return ErrRecoveryTargetUnavailable
		}
		if _, err := validateRecoveryCanonicalDirectoryInfo(client, name, info, true); err != nil {
			return err
		}
	}
	return ErrRecoveryTargetChanged
}

func workspaceMarkerFailure(client recoveryTargetSFTPClient, binding recoveryTargetSessionBinding, jobsPath, jobPath, markerPath string, err error) error {
	if !errors.Is(err, ErrRecoveryTargetChanged) {
		return err
	}
	if err := validateRecoveryWorkspaceDirectories(client, binding, jobsPath, jobPath); err != nil {
		return workspaceDirectoryFailure(client, binding, jobsPath, jobPath, err)
	}
	if _, err := client.Lstat(markerPath); os.IsNotExist(err) {
		return errWorkspaceMarkerMissing
	} else if err != nil {
		return ErrRecoveryTargetUnavailable
	}
	return errWorkspaceMarkerInvalid
}
