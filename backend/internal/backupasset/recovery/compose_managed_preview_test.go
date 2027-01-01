package recovery

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestComposeManagedPreviewCache(t *testing.T) {
	tmp := t.TempDir()
	id := "sha256:" + strings.Repeat("a", 64)
	program := `#!/bin/sh
case "$*" in *compose*) echo v2.24.1;; *'image inspect'*) if [ -z "$FOUND" ];then echo 'No such image: test';exit 1;fi;echo "$FOUND";; esac
`
	if err := os.WriteFile(filepath.Join(tmp, "docker"), []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	for _, found := range []string{"", id, "sha256:" + strings.Repeat("b", 64)} {
		cmd := exec.Command("sh", "-c", guidedPreviewScript, "sh", "1", id, "0", "linux/"+runtime.GOARCH, "linux/arm64", "linux/amd64")
		cmd.Env = []string{"PATH=" + tmp + ":/usr/bin:/bin", "FOUND=" + found}
		raw, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var compatible *bool
		_, cached, _, err := parseGuidedPlatformOutput(string(raw), &compatible)
		if err != nil || cached == nil || *cached != (found == id) || compatible == nil || *compatible {
			t.Fatal("cache miss, wrong ID or later architecture was misclassified")
		}
	}
	input := &GuidedPreviewInput{Images: []string{id}, Bundled: 1, Platforms: []string{"linux/amd64"}, Ports: []GuidedPreviewPort{}}
	if _, err := guidedPreviewCommand(input); err != nil {
		t.Fatal(err)
	}
	input.Platforms[0] = "untrusted"
	if _, err := guidedPreviewCommand(input); err == nil {
		t.Fatal("invalid platform accepted")
	}
}
