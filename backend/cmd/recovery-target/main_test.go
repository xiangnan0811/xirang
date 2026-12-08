//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"xirang/backend/internal/backupasset/recoverytarget"
)

func TestCommandProcess(t *testing.T) {
	if os.Getenv("XIRANG_TEST_HELPER") != "1" {
		return
	}
	os.Args = append([]string{"xirang-recovery-target"}, os.Args[3:]...)
	main()
	os.Exit(0)
}

func TestCommandRequiresServeAndHandlesOneFrame(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "parent"), 0o700); err != nil {
		t.Fatal(err)
	}
	req := recoverytarget.Request{Version: 1, Operation: "inspect", JobID: "0123456789abcdef0123456789abcdef", Root: root, Parent: "parent", Name: "restored"}
	frame, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		input   []byte
		outcome recoverytarget.Outcome
		exit    int
	}{
		{"serve", []string{"serve"}, frame, recoverytarget.Ready, 0},
		{"no argument", nil, frame, recoverytarget.InvalidRequest, 2},
		{"extra argument", []string{"serve", "extra"}, frame, recoverytarget.InvalidRequest, 2},
		{"trailing frame", []string{"serve"}, append(append([]byte(nil), frame...), frame...), recoverytarget.InvalidRequest, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"-test.run=^TestCommandProcess$", "--"}, tc.args...)
			cmd := exec.Command(executable, args...)
			cmd.Env = append(os.Environ(), "XIRANG_TEST_HELPER=1")
			cmd.Stdin = bytes.NewReader(tc.input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			output, err := cmd.Output()
			if tc.exit == 0 && err != nil {
				t.Fatalf("command: %v", err)
			}
			if tc.exit != 0 {
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != tc.exit {
					t.Fatalf("exit: %v", err)
				}
			}
			var result recoverytarget.Response
			if err := json.Unmarshal(output, &result); err != nil || result.Version != 1 || result.Outcome != tc.outcome {
				t.Fatalf("response %s: %v", output, err)
			}
			if stderr.Len() != 0 {
				t.Fatalf("unexpected stderr: %q", stderr.String())
			}
		})
	}
}
