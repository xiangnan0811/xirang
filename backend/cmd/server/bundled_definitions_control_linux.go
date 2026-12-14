//go:build linux

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func bundledDefinitionsControl() *os.File {
	var info unix.Stat_t
	if unix.Fstat(4, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFIFO {
		return nil
	}
	flags, err := unix.FcntlInt(4, unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_WRONLY {
		return nil
	}
	unix.CloseOnExec(4)
	return os.NewFile(4, "bundled-definitions-control")
}
