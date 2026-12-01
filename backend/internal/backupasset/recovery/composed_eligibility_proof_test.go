package recovery

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"
)

func TestComposedEligibilitySealRejectsHistoricalIdentityTampering(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*recoverySourceNamespaceProof)
	}{
		{"classification", func(p *recoverySourceNamespaceProof) { p.composedSource = false }},
		{"point revision", func(p *recoverySourceNamespaceProof) { p.pointRevision++ }},
		{"producer run", func(p *recoverySourceNamespaceProof) { p.producingTaskRunID++ }},
		{"fabricated path", func(p *recoverySourceNamespaceProof) { p.canonicalPath = "/fabricated" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newComposedEligibilityHarness(t)
			observed, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding)
			if err != nil {
				t.Fatalf("observe composed eligibility: %v", err)
			}
			tc.mutate(observed.binding.sourceNamespace.observation.proof)
			err = h.authority.db.Transaction(func(tx *gorm.DB) error {
				return h.authority.RevalidateRecoveryAuthorityTx(context.Background(), tx, h.binding, observed)
			})
			if !errors.Is(err, ErrRecoveryTargetChanged) {
				t.Fatalf("tampered authority error = %v", err)
			}
		})
	}
}

func TestComposedEligibilityRejectsUnattestedTarget(t *testing.T) {
	h := newComposedEligibilityHarness(t)
	h.target.current.AuthenticatedNodeIdentity = ""
	if _, err := h.authority.ObserveRecoveryAuthority(context.Background(), h.binding); err == nil {
		t.Fatal("unattested target accepted")
	}
}
