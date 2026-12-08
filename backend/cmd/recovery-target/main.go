// xirang-recovery-target is an on-demand, single-frame restore helper.
package main

import (
	"encoding/json"
	"os"

	"xirang/backend/internal/backupasset/recoverytarget"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "serve" {
		_ = json.NewEncoder(os.Stdout).Encode(recoverytarget.Response{Version: recoverytarget.SchemaVersion, Outcome: recoverytarget.InvalidRequest})
		os.Exit(2)
	}
	if recoverytarget.Serve(os.Stdin, os.Stdout) != nil {
		os.Exit(1)
	}
}
