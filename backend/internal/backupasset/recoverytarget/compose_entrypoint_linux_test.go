//go:build linux

package recoverytarget

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestComposeEntrypointNeverOverwrites(t *testing.T) {
	for _, existing := range []string{"absent", "file", "symlink"} {
		t.Run(existing, func(t *testing.T) {
			dir := t.TempDir()
			entry := filepath.Join(dir, ".env")
			if existing == "file" {
				if err := os.WriteFile(entry, []byte("ORIGINAL=1\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if existing == "symlink" {
				if err := os.WriteFile(filepath.Join(dir, "original"), []byte("ORIGINAL=1\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("original", entry); err != nil {
					t.Fatal(err)
				}
			}
			fd, err := openRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = unix.Close(fd) }()
			if err := writeComposeEntrypoint(fd, "xirang-job", ".xirang-compose-job.json"); err != nil {
				t.Fatal(err)
			}
			contents, err := os.ReadFile(entry)
			if err != nil {
				t.Fatal(err)
			}
			want := "ORIGINAL=1\n"
			if existing == "absent" {
				want = "COMPOSE_PROJECT_NAME=xirang-job\nCOMPOSE_FILE=.xirang-compose-job.json\n"
			}
			if string(contents) != want {
				t.Fatal("entrypoint was overwritten or incomplete")
			}
			if existing == "symlink" {
				info, err := os.Lstat(entry)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatal("existing symlink was changed")
				}
			}
		})
	}
}
