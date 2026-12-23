//go:build !linux

package executor

import "fmt"

func managedRsyncRootFilesystem(string) (uint64, error) {
	return 0, fmt.Errorf("managed root filesystem identity unavailable")
}
