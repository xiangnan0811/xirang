//go:build linux

package logger

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Linux xattr format: version 2 and fixed-width tag, permissions, id entries.
func aclFixture(namedPerm uint16) []byte {
	type entry struct {
		tag, perm uint16
		id        uint32
	}
	entries := []entry{
		{1, 6, ^uint32(0)},
		{2, namedPerm, 12345},
		{4, 4, ^uint32(0)},
		{16, 4, ^uint32(0)},
		{32, 0, ^uint32(0)},
	}
	data := make([]byte, 4+8*len(entries))
	binary.LittleEndian.PutUint32(data, 2)
	for i, item := range entries {
		offset := 4 + 8*i
		binary.LittleEndian.PutUint16(data[offset:], item.tag)
		binary.LittleEndian.PutUint16(data[offset+2:], item.perm)
		binary.LittleEndian.PutUint32(data[offset+4:], item.id)
	}
	return data
}

func readAccessACL(t *testing.T, path string) []byte {
	t.Helper()
	n, err := unix.Getxattr(path, accessACL, nil)
	if errors.Is(err, unix.ENODATA) {
		return nil
	}
	if err != nil {
		t.Fatalf("get ACL: %v", err)
	}
	data := make([]byte, n)
	n, err = unix.Getxattr(path, accessACL, data)
	if err != nil {
		t.Fatalf("read ACL: %v", err)
	}
	return data[:n]
}

func TestRotationPreservesAccessACLWithDirectoryDefault(t *testing.T) {
	for _, tc := range []struct {
		name        string
		withACL     bool
		interrupted bool
	}{
		{"absent", false, false},
		{"present", true, false},
		{"absent_after_restart", false, true},
		{"present_after_restart", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "xirang.log")
			if err := os.WriteFile(path, []byte("{\"n\":1}\n"), 0640); err != nil {
				t.Fatal(err)
			}
			if err := unix.Setxattr(dir, "system.posix_acl_default", aclFixture(4), 0); err != nil {
				if errors.Is(err, unix.ENOTSUP) {
					t.Skip("filesystem does not support ACLs")
				}
				t.Fatalf("set default ACL: %v", err)
			}
			if tc.withACL {
				if err := unix.Setxattr(path, accessACL, aclFixture(0), 0); err != nil {
					t.Fatalf("set access ACL: %v", err)
				}
			}
			before := readAccessACL(t, path)
			if tc.withACL && len(before) == 0 {
				t.Fatal("test ACL was not installed")
			}
			if !tc.withACL && len(before) != 0 {
				t.Fatalf("unexpected original ACL: %x", before)
			}
			original, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.interrupted {
				archive := path + ".core-rotation.00000000000000000001"
				if err := os.Rename(path, archive); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+".core-rotation.pending", nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			var warnings bytes.Buffer
			w := newRotatingWriter(path, io.Discard, &warnings, 8)
			defer closeRotating(w)
			_, _ = w.Write([]byte("{\"n\":2}\n"))
			after := readAccessACL(t, path)
			if !bytes.Equal(after, before) {
				t.Fatalf("access ACL changed: before %x, after %x; warnings %s", before, after, warnings.String())
			}
			current, err := os.Stat(path)
			if err != nil || current.Mode().Perm() != original.Mode().Perm() {
				t.Fatalf("file mode changed: %v, %v", current, err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "{\"n\":2}\n" {
				t.Fatalf("rotation failed: %q, %v; %s", got, err, warnings.String())
			}
		})
	}
}
