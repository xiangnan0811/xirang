//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFreshclamResetKeepsCooldownAndRestoresConfirmedFiles(t *testing.T) {
	source, work := t.TempDir(), t.TempDir()
	for _, name := range definitionFiles {
		if err := os.WriteFile(filepath.Join(source, name), []byte("confirmed-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, name), []byte("failed-download"), 0o600); err != nil {
			t.Fatal(err)
		}
		cld := name[:len(name)-4] + ".cld"
		if err := os.WriteFile(filepath.Join(work, cld), []byte("untrusted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cooldown := filepath.Join(work, "freshclam.dat")
	if err := os.WriteFile(cooldown, []byte("cooldown"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := resetFreshclamFiles(source, work, uint32(os.Getuid()), uint32(os.Getgid())); err != nil {
		t.Fatal(err)
	}
	for _, name := range definitionFiles {
		got, err := os.ReadFile(filepath.Join(work, name))
		if err != nil || string(got) != "confirmed-"+name {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
		if _, err := os.Stat(filepath.Join(work, name[:len(name)-4]+".cld")); !os.IsNotExist(err) {
			t.Fatalf("CLD survived: %v", err)
		}
	}
	if got, err := os.ReadFile(cooldown); err != nil || string(got) != "cooldown" {
		t.Fatalf("cooldown: %q, %v", got, err)
	}
}

func TestDefinitionRetryDelayIsBounded(t *testing.T) {
	for _, tc := range []struct {
		failures int
		want     time.Duration
	}{
		{1, 15 * time.Minute}, {2, 30 * time.Minute}, {3, time.Hour}, {5, 4 * time.Hour}, {6, 6 * time.Hour}, {100, 6 * time.Hour},
	} {
		if got := retryDelay(tc.failures); got != tc.want {
			t.Fatalf("retryDelay(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
}
