package sshutil

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestSkippedKnownHostPatternsProtectExistingRecords(t *testing.T) {
	key := newTestPublicKey(t)
	remote := &net.TCPAddr{IP: net.ParseIP("203.0.113.10"), Port: 22}
	for _, tc := range []struct {
		name, pattern, address string
		occupied               bool
	}{
		{"hashed", knownhosts.HashHostname("legacy.example"), "legacy.example:22", true},
		{"hashed port", knownhosts.HashHostname("[legacy.example]:2222"), "legacy.example:2222", true},
		{"wildcard", "*.example", "legacy.example:22", true},
		{"comma", "elsewhere,legacy.example", "legacy.example:22", true},
		{"negated", "*.example,!legacy.example", "legacy.example:22", false},
		{"port", "[legacy.example]:2222", "legacy.example:2222", true},
		{"different port", "[legacy.example]:2222", "legacy.example:22", false},
		{"ca", "@cert-authority legacy.example", "legacy.example:22", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := setupStrictKnownHosts(t)
			t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
			if err := ensureKnownHostsFile(path); err != nil {
				t.Fatal(err)
			}
			initial := []byte(tc.pattern + " ssh-dss AAAA\nother.example " + string(ssh.MarshalAuthorizedKey(key)))
			if err := os.WriteFile(path, initial, 0600); err != nil {
				t.Fatal(err)
			}
			callback, err := ResolveSSHHostKeyCallback()
			if err != nil {
				t.Fatal(err)
			}
			err = callback(tc.address, remote, key)
			content, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.occupied {
				var mismatch *HostKeyError
				if !errors.As(err, &mismatch) || mismatch.Kind != HostKeyMismatch || !bytes.Equal(initial, content) {
					t.Fatalf("occupied host must be rejected without writing: %v", err)
				}
			} else if err != nil || bytes.Equal(initial, content) {
				t.Fatalf("unlisted host must be accepted: %v", err)
			}
		})
	}
}

func TestMalformedSkippedRecordFailsClosed(t *testing.T) {
	path := setupStrictKnownHosts(t)
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	if err := ensureKnownHostsFile(path); err != nil {
		t.Fatal(err)
	}
	key := newTestPublicKey(t)
	initial := []byte("[broken ssh-dss AAAA\nother.example " + string(ssh.MarshalAuthorizedKey(key)))
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	callback, err := ResolveSSHHostKeyCallback()
	if err != nil {
		t.Fatal(err)
	}
	err = callback("new.example:22", &net.TCPAddr{IP: net.IPv4zero, Port: 22}, key)
	content, readErr := os.ReadFile(path)
	if err == nil || strings.Contains(err.Error(), path) || readErr != nil || !bytes.Equal(initial, content) {
		t.Fatalf("ambiguous record must fail closed without writing: %v", err)
	}
}

func TestHostCertificateRejectsWrongPrincipalWithAutoAccept(t *testing.T) {
	path := setupStrictKnownHosts(t)
	t.Setenv("SSH_AUTO_ACCEPT_NEW_HOSTS", "true")
	_, caPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(caPrivate)
	if err != nil {
		t.Fatal(err)
	}
	_, hostPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(hostPrivate)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureKnownHostsFile(path); err != nil {
		t.Fatal(err)
	}
	initial := []byte("@cert-authority host.example " + string(ssh.MarshalAuthorizedKey(ca.PublicKey())))
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	callback, err := ResolveSSHHostKeyCallback()
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{Key: host.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"wrong.example"}, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	if err := callback("host.example:22", &net.TCPAddr{IP: net.IPv4zero, Port: 22}, cert); err == nil {
		t.Fatal("certificate with wrong principal was accepted")
	}
	content, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(content, initial) {
		t.Fatalf("certificate rejection changed known_hosts: %v", err)
	}
}
