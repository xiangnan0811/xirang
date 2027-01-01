package task

import (
	"context"
	"fmt"
	"strings"

	"xirang/backend/internal/model"
	"xirang/backend/internal/task/localpaths"
)

// SetReservedRuntimeSourceValidator installs the runtime's active-store
// separation proof before task execution begins. Standalone task managers have
// no backup-asset runtime and retain their existing behavior.
func (m *Manager) SetReservedRuntimeSourceValidator(validate func(context.Context, string) error) {
	m.reservedRuntimeSourceValidator = validate
}

func (m *Manager) validateReservedRuntimeOperand(ctx context.Context, operand, label string) error {
	if m.reservedRuntimeSourceValidator == nil || strings.TrimSpace(operand) == "" {
		return nil
	}
	if err := m.reservedRuntimeSourceValidator(ctx, operand); err != nil {
		return fmt.Errorf("%s与内部存储重叠或无法证明归属", label)
	}
	return nil
}

func (m *Manager) validateReservedRuntimeTaskPaths(ctx context.Context, task model.Task) error {
	if m.reservedRuntimeSourceValidator == nil {
		return nil
	}
	sources, err := localpaths.Sources(ctx, task, m.composedNodes(task))
	if err != nil {
		return fmt.Errorf("备份源路径无效或无法证明归属")
	}
	for _, source := range sources {
		if err := m.validateReservedRuntimeOperand(ctx, source, "备份源路径"); err != nil {
			return err
		}
	}
	if strings.EqualFold(strings.TrimSpace(task.ExecutorType), "rsync") &&
		(isLegacyMutableRsyncTask(task) || m.publicationCoordinator == nil) {
		return m.validateReservedRuntimeOperand(ctx, localpaths.RsyncTarget(task), "备份目标路径")
	}
	return nil
}
