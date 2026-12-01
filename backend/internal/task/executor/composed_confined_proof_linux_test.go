//go:build linux

package executor

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/model"
	"xirang/backend/internal/rsyncconfinement"
)

func TestComposedConfinedProofRecordIsPrivate(t *testing.T) {
	var diagnostic bytes.Buffer
	writer := &composedRsyncProofWriter{diagnostic: &diagnostic, nonce: strings.Repeat("a", 64)}
	_, _ = writer.Write([]byte("XIRANG-NAMESPACE-1 private /secret"))
	if err := writer.finish(); err != nil {
		t.Fatal(err)
	}
	if writer.proof.valid || diagnostic.Len() != 0 {
		t.Fatal("unterminated proof was accepted or logged")
	}
	writer = &composedRsyncProofWriter{diagnostic: &diagnostic}
	_, _ = writer.Write([]byte("XIRANG-NAMESPACE-1 private /secret\n"))
	if writer.proof.valid || diagnostic.Len() != 0 {
		t.Fatal("unsolicited proof was accepted or logged")
	}
}

func TestComposedConfinedLocalProofAndLegacy(t *testing.T) {
	helper := os.Getenv("XIRANG_COMPOSED_PROOF_HELPER")
	if helper == "" {
		t.Skip("matching confinement helper not configured")
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync unavailable")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, root)
	t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []bool{false, true} {
		t.Run(strconv.FormatBool(legacy), func(t *testing.T) {
			selected := helper
			if legacy {
				selected = filepath.Join(t.TempDir(), "legacy-helper")
				script := "#!/bin/sh\nif [ \"$1\" = --namespace-proof-capability ]; then exit 126; fi\nexec " + ShellEscape(helper) + " \"$@\"\n"
				if err := os.WriteFile(selected, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(rsyncconfinement.HelperPathEnv, selected)
			parent := t.TempDir()
			var proof composedRemoteProof
			err := captureComposedFiles(context.Background(), model.Task{}, policy, backupsource.Source{Path: source + "/"}, filepath.Join(parent, "out"), parent, &proof)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			if proof.valid == legacy {
				t.Fatalf("proof valid=%v legacy=%v", proof.valid, legacy)
			}
			if proof.valid && (len(proof.operands) != 1 || proof.operands[0].Path != source) {
				t.Fatal("wrong source evidence")
			}
			if data, err := os.ReadFile(filepath.Join(parent, "out", "payload")); err != nil || string(data) != "data" {
				t.Fatalf("payload=%q err=%v", data, err)
			}
		})
	}
}

func TestComposedConfinedRemoteProof(t *testing.T) {
	helper := os.Getenv("XIRANG_COMPOSED_PROOF_HELPER")
	keyPath := os.Getenv("XIRANG_COMPOSED_SSH_PROOF_KEY")
	if helper == "" || keyPath == "" {
		t.Skip("matching helper or isolated SSH fixture not configured")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(os.Getenv("XIRANG_COMPOSED_SSH_PROOF_ROOT"), "confined-proof-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	source := filepath.Join(root, `source [*]? '$`)
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("remote data"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(rsyncconfinement.HelperPathEnv, helper)
	t.Setenv(rsyncconfinement.RemoteHelperPathEnv, helper)
	t.Setenv("SSH_STRICT_HOST_KEY_CHECKING", "true")
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "false")
	t.Setenv("SSH_KNOWN_HOSTS_PATH", os.Getenv("XIRANG_COMPOSED_SSH_PROOF_KNOWN_HOSTS"))
	task := model.Task{Node: model.Node{Host: os.Getenv("XIRANG_COMPOSED_SSH_PROOF_HOST"), Port: port, Username: os.Getenv("XIRANG_COMPOSED_SSH_PROOF_USER"), AuthType: "key", PrivateKey: string(key)}}
	for _, tc := range []struct {
		name                     string
		sourceRestricted, legacy bool
	}{
		{"target-only", false, false}, {"source-allowlist", true, false}, {"legacy-source-helper", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.legacy {
				legacy := filepath.Join(root, "legacy-helper")
				script := "#!/bin/sh\nif [ \"$1\" = --namespace-proof-capability ]; then exit 126; fi\nexec " + ShellEscape(helper) + " \"$@\"\n"
				if err := os.WriteFile(legacy, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv(rsyncconfinement.RemoteHelperPathEnv, legacy)
			}
			if tc.sourceRestricted {
				t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, root)
				t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, "")
			} else {
				t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, "")
				t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, root)
			}
			policy, err := rsyncconfinement.LoadPolicyFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			var proof composedRemoteProof
			err = captureComposedFiles(context.Background(), task, policy, backupsource.Source{Path: source + "/"}, filepath.Join(parent, "out"), parent, &proof)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			if proof.valid == tc.legacy {
				t.Fatalf("proof valid=%v legacy=%v", proof.valid, tc.legacy)
			}
			if proof.valid && (len(proof.operands) != 1 || proof.operands[0].Path != source) {
				t.Fatal("wrong confined reader evidence")
			}
			if data, err := os.ReadFile(filepath.Join(parent, "out", "payload")); err != nil || string(data) != "remote data" {
				t.Fatalf("payload=%q err=%v", data, err)
			}
		})
	}
	t.Run("untrusted-host", func(t *testing.T) {
		knownHosts := filepath.Join(t.TempDir(), "known_hosts")
		if err := os.WriteFile(knownHosts, nil, 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SSH_KNOWN_HOSTS_PATH", knownHosts)
		t.Setenv(rsyncconfinement.AllowedSourceRootsEnv, "")
		t.Setenv(rsyncconfinement.AllowedTargetRootsEnv, root)
		policy, err := rsyncconfinement.LoadPolicyFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		parent := t.TempDir()
		var proof composedRemoteProof
		err = captureComposedFiles(context.Background(), task, policy, backupsource.Source{Path: source + "/"}, filepath.Join(parent, "out"), parent, &proof)
		if err == nil || proof.valid {
			t.Fatal("untrusted source was accepted")
		}
	})
}
