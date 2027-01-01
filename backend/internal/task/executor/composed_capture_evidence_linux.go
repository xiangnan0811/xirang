//go:build linux

package executor

import (
	"fmt"
	"xirang/backend/internal/backupsource"
)

func (capture *ComposedBackupCapture) mergeSourceEvidence(part *composedNamespaceCapture, src backupsource.Source) error {
	if src.Kind == backupsource.KindPostgres {
		return nil
	} // Logical exports have no source filesystem operand.
	if !part.available || len(part.evidence.Operands) == 0 {
		return fmt.Errorf("composed source %q: namespace proof unavailable", src.ID)
	}
	for _, operand := range part.evidence.Operands {
		if operand.NodeID != 0 || operand.SourceID != "" {
			return fmt.Errorf("invalid reader namespace proof")
		}
		operand.NodeID, operand.SourceID = src.NodeID, src.ID
		capture.namespace.evidence.Operands = append(capture.namespace.evidence.Operands, operand)
	}
	if !capture.namespace.evidence.Valid() {
		return fmt.Errorf("invalid composed namespace proof")
	}
	return nil
}
