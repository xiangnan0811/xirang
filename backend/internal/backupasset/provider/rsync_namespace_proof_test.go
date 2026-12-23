//go:build linux

package provider

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestGuardedRsyncSenderUsesManifestEntryLimit(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(filepath.Join(source, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "dir", "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(source, &fs); err != nil {
		t.Fatal(err)
	}
	fsid := uint64(uint32(fs.Fsid.Val[0])) | uint64(uint32(fs.Fsid.Val[1]))<<32
	forbidden := fsid + 1
	if forbidden == 0 {
		forbidden = 1
	}
	nonce := strings.Repeat("a", 64)
	marker := filepath.Join(root, "sender-ran")
	for _, tc := range []struct {
		name        string
		limit       int64
		wantSuccess bool
	}{
		{"below limit", 2, false},
		{"at limit", 3, true},
		{"above old ceiling", 100001, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			command, err := BuildRsyncTreeGuardedSender(source, nonce, forbidden, nil, false, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			command = strings.TrimSuffix(command, " rsync") + " touch " + rsyncTreeShellQuote(marker)
			output, err := exec.Command("sh", "-c", command).CombinedOutput()
			if (err == nil) != tc.wantSuccess {
				t.Fatalf("limit %d: err=%v output=%s", tc.limit, err, output)
			}
			_, statErr := os.Stat(marker)
			if (statErr == nil) != tc.wantSuccess {
				t.Fatalf("limit %d: sender execution=%v", tc.limit, statErr)
			}
		})
	}
	if _, err := BuildRsyncTreeGuardedSender(source, nonce, forbidden, nil, false, 0); err == nil {
		t.Fatal("accepted nonpositive entry limit")
	}
	command, err := BuildRsyncTreeGuardedSender(source, nonce, forbidden, nil, false, 3)
	if err != nil {
		t.Fatal(err)
	}
	command = strings.TrimSuffix(command, " rsync") + " touch " + rsyncTreeShellQuote(filepath.Join(source, "new"))
	if output, err := exec.Command("sh", "-c", command).CombinedOutput(); err == nil {
		t.Fatalf("sender accepted an entry added during transfer: %s", output)
	}
}

func TestGuardedRsyncSenderRejectsOverlapAndIdentityDrift(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(source, &fs); err != nil {
		t.Fatal(err)
	}
	fsid := uint64(uint32(fs.Fsid.Val[0])) | uint64(uint32(fs.Fsid.Val[1]))<<32
	if fsid == 0 {
		t.Skip("filesystem has no identity")
	}
	nonce := strings.Repeat("a", 64)
	marker := filepath.Join(root, "sender-ran")
	run := func(forbidden uint64, expected string, child ...string) ([]byte, error) {
		args := []string{"-c", guardedRsyncSenderPython, nonce, source, strconv.FormatUint(forbidden, 10), expected, "100"}
		args = append(args, child...)
		return exec.Command(python, args...).CombinedOutput()
	}
	if _, err := run(fsid, "", "touch", marker); err == nil {
		t.Fatal("overlapping sender was accepted")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("sender ran before isolation was checked: %v", err)
	}
	other := fsid + 1
	if other == 0 {
		other = 1
	}
	output, err := run(other, "", "true")
	if err != nil {
		t.Fatalf("safe sender failed: %v %s", err, output)
	}
	prefix := "XIRANG-MANAGED-NAMESPACE-1 " + nonce + " "
	line := strings.TrimSpace(string(output))
	if !strings.HasPrefix(line, prefix) {
		t.Fatalf("missing sender evidence")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, prefix))
	if err != nil {
		t.Fatal(err)
	}
	var identity RsyncTreeSenderIdentity
	if err := json.Unmarshal(data, &identity); err != nil {
		t.Fatal(err)
	}
	if len(identity.Operands) != 1 || identity.Inode == 0 {
		t.Fatal("invalid sender evidence")
	}
	expected := base64.StdEncoding.EncodeToString(data)
	if _, err := run(other, expected, "sh", "-c", `mv "$1" "$1.old"; mkdir "$1"`, "sh", source); err == nil {
		t.Fatal("changed sender identity was accepted")
	}
	if _, err := run(other, expected, "touch", marker); err == nil {
		t.Fatal("pre-transfer identity drift was accepted")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("drifted sender ran: %v", err)
	}
}
