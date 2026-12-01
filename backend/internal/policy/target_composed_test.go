package policy

import "testing"

func TestComposedTargetIsCoreLocalOwner(t *testing.T) {
	if !IsCoreLocalTarget("composed", "/backup/task") {
		t.Fatal("composed target must participate in local ownership")
	}
	if IsCoreLocalTarget("composed", "remote:backup") {
		t.Fatal("remote locator cannot be a local target")
	}
}
