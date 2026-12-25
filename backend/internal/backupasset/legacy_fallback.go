package backupasset

import "fmt"

// LegacyFallbackBlockedError reports the existing fail-closed guard without
// exposing repository identifiers, paths, or binding contents.
type LegacyFallbackBlockedError struct {
	Reason string
}

func (e *LegacyFallbackBlockedError) Error() string {
	return fmt.Sprintf("%s: %s", ErrForbidden, FailureLegacyFallbackBlocked)
}

func (e *LegacyFallbackBlockedError) Unwrap() error { return ErrForbidden }
