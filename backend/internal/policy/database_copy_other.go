//go:build !linux

package policy

import "os"

func CreateDatabaseDirectory(string) error { return ErrDatabaseCopyEvidence }

func openDatabaseTarget(string, bool) (*os.File, error) { return nil, ErrDatabaseCopyEvidence }
