//go:build !linux

package executor

import (
	"context"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
)

type composedNamespaceCapture struct{}
type composedNamespaceProbe struct{}

func newComposedNamespaceCapture(model.Task) *composedNamespaceCapture {
	return &composedNamespaceCapture{}
}
func (*composedNamespaceCapture) before(context.Context, backupsource.Source) composedNamespaceProbe {
	return composedNamespaceProbe{}
}
func (*composedNamespaceCapture) acceptRemote(*composedNamespaceProbe, []backupsource.NamespaceOperand) {
}
func (*composedNamespaceCapture) after(context.Context, composedNamespaceProbe) {}
func (*ComposedBackupCapture) NamespaceEvidence() (backupsource.NamespaceEvidence, bool) {
	return backupsource.NamespaceEvidence{}, false
}
