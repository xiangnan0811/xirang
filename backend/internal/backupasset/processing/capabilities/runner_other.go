//go:build !linux

package capabilities

import (
	"io"
	"os"
)

func materializeAnonymousInput(io.Reader, int64) (*os.File, error) {
	return nil, ErrSecureWorkspaceUnavailable
}

func newAnonymousOutput() (*os.File, error) { return nil, ErrSecureWorkspaceUnavailable }

func readAnonymousOutput(*os.File, int64) ([]byte, error) { return nil, ErrSecureWorkspaceUnavailable }
