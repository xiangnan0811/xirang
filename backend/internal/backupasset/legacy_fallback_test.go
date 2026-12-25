package backupasset

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestLegacyFallbackBlockedErrorRetainsExistingClassification(t *testing.T) {
	err := fmt.Errorf("prepare: %w", &LegacyFallbackBlockedError{Reason: "installation_managed_history"})
	var blocked *LegacyFallbackBlockedError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &blocked) || blocked.Reason != "installation_managed_history" || !strings.Contains(err.Error(), string(FailureLegacyFallbackBlocked)) {
		t.Fatalf("lost protection classification: %v", err)
	}
}
