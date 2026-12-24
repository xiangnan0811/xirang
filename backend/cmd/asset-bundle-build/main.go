package main

import (
	"fmt"
	"os"

	"xirang/backend/internal/backupasset/processing/capabilities"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: asset-bundle-build")
		os.Exit(2)
	}
	if err := capabilities.BuildImageProcessingBundle(); err != nil {
		fmt.Fprintln(os.Stderr, "asset-bundle-build:", err)
		os.Exit(1)
	}
}
