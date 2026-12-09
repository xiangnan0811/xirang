package main

import (
	"flag"
	"fmt"
	"os"

	"xirang/backend/internal/backupasset/processing/capabilities"
)

func main() {
	cvdDir := flag.String("cvd-dir", "", "directory containing the pinned vendor CVD databases")
	flag.Parse()
	if *cvdDir == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: asset-bundle-build --cvd-dir /absolute/path")
		os.Exit(2)
	}
	if err := capabilities.BuildImageProcessingBundle(*cvdDir); err != nil {
		fmt.Fprintln(os.Stderr, "asset-bundle-build:", err)
		os.Exit(1)
	}
}
