//go:build linux && followup_acceptance

package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The child sees the same absolute fixture paths as the local Docker daemon,
// with a fresh /backup, no user home or network routes, and loopback SSH.
func runFollowupSandbox(t *testing.T, layout string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("unprivileged test user required")
	}
	root := t.TempDir()
	executable, err := os.Executable()
	mustFollowup(t, err)
	for _, name := range []string{"backup", "tmp"} {
		mustFollowup(t, os.Mkdir(filepath.Join(root, name), 0700))
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-tags=netgo,osusergo,sqlite_omit_load_extension", "-ldflags=-linkmode external -extldflags -static", "-o", filepath.Join(root, "client"), "../../../../web/e2e/composed-sources/recovery_application_acceptance_client.go")
	build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local", "GOSUMDB=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("offline synthetic client build: %v %s", err, output)
	}
	mustFollowup(t, exec.CommandContext(t.Context(), "tar", "-cf", filepath.Join(root, "client.tar"), "-C", root, "client").Run())
	cmd := exec.CommandContext(t.Context(), "bwrap", "--unshare-net", "--unshare-pid", "--die-with-parent",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib", "/lib64", "--symlink", "usr/bin", "/bin", "--symlink", "usr/bin", "/sbin",
		"--ro-bind", "/etc/passwd", "/etc/passwd", "--ro-bind", "/etc/group", "/etc/group", "--ro-bind", "/etc/nsswitch.conf", "/etc/nsswitch.conf", "--ro-bind", "/etc/hosts", "/etc/hosts", "--ro-bind", "/etc/shells", "/etc/shells",
		"--proc", "/proc", "--dev", "/dev", "--bind", "/run/docker.sock", "/run/docker.sock", "--symlink", "/run", "/var/run",
		"--bind", root, root, "--bind", filepath.Join(root, "tmp"), "/tmp", "--bind", filepath.Join(root, "backup"), "/backup", "--ro-bind", executable, "/acceptance", "--chdir", root,
		"--clearenv", "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "TMPDIR", root, "--setenv", "HOME", root, "--setenv", "XIRANG_FOLLOWUP_ACCEPTANCE", "1", "--setenv", "XIRANG_FOLLOWUP_CHILD", layout,
		"--", "/acceptance", "-test.v", "-test.run", "^TestRecoveryBatchApplicationRoundTrip$", "-test.timeout=7m")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	mustFollowup(t, cmd.Run())
}
