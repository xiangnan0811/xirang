//go:build !linux

package main

import "os"

func bundledDefinitionsControl() *os.File { return nil }
