package sshutil

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// knownHostVerificationError preserves upstream results, but treats a skipped
// host pin or CA record as occupied. This check can only reject, never trust.
func knownHostVerificationError(path, hostname string, remote net.Addr, key ssh.PublicKey, verifyErr error) error {
	var keyErr *knownhosts.KeyError
	if !errors.As(verifyErr, &keyErr) {
		return verifyErr
	}
	if len(keyErr.Want) > 0 {
		return &HostKeyError{Kind: HostKeyMismatch, Key: key}
	}
	occupied, err := knownHostOccupied(path, hostname, remote)
	if err != nil {
		return errors.New("knownhosts: host key verification failed")
	}
	if occupied {
		return &HostKeyError{Kind: HostKeyMismatch, Key: key}
	}
	return verifyErr
}

// Match host fields independently of their key blobs because upstream skips
// unsupported and malformed keys. The matching rules mirror knownhosts; an
// unrecognizable host field fails closed rather than authorizing an append.
func knownHostOccupied(path, hostname string, remote net.Addr) (bool, error) {
	if remote == nil {
		return false, errors.New("invalid remote address")
	}
	host, port, err := net.SplitHostPort(remote.String())
	if err != nil {
		return false, err
	}
	if hostname != "" {
		host, port, err = net.SplitHostPort(hostname)
		if err != nil {
			return false, err
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close() //nolint:errcheck
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		marker := ""
		if strings.HasPrefix(fields[0], "@") {
			marker = fields[0]
			fields = fields[1:]
			if marker != "@cert-authority" && marker != "@revoked" {
				return false, errors.New("invalid marker")
			}
		}
		if len(fields) < 3 || strings.HasPrefix(fields[0], "@") {
			return false, errors.New("invalid record")
		}
		matched, err := knownHostPatternMatches(fields[0], host, port)
		if err != nil {
			return false, err
		}
		if marker != "@revoked" && matched {
			return true, nil
		}
	}
	return false, scanner.Err()
}

func knownHostPatternMatches(pattern, host, port string) (bool, error) {
	if strings.HasPrefix(pattern, "|") {
		parts := strings.Split(pattern, "|")
		if len(parts) != 4 || parts[1] != "1" {
			return false, errors.New("invalid host hash")
		}
		salt, err := base64.StdEncoding.DecodeString(parts[2])
		if err != nil {
			return false, err
		}
		want, err := base64.StdEncoding.DecodeString(parts[3])
		if err != nil || len(want) != sha1.Size {
			return false, errors.New("invalid host hash")
		}
		mac := hmac.New(sha1.New, salt)
		_, _ = mac.Write([]byte(knownhosts.Normalize(net.JoinHostPort(host, port))))
		return hmac.Equal(mac.Sum(nil), want), nil
	}
	matched := false
	for _, part := range strings.Split(pattern, ",") {
		if part == "" {
			continue
		}
		negated := strings.HasPrefix(part, "!")
		if negated {
			part = part[1:]
		}
		if part == "" {
			return false, errors.New("invalid host pattern")
		}
		patternHost, patternPort, err := net.SplitHostPort(part)
		if err != nil {
			if strings.HasPrefix(part, "[") {
				return false, err
			}
			patternHost, patternPort = part, "22"
		}
		if patternPort == port && knownHostWildcardMatches(patternHost, host) {
			if negated {
				return false, nil
			}
			matched = true
		}
	}
	return matched, nil
}

// This matches knownhosts' byte-oriented * and ? semantics, including its
// requirement that a trailing * consume at least one byte.
func knownHostWildcardMatches(pattern, host string) bool {
	state := make([]bool, 2*(len(host)+1))
	next, current := state[:len(host)+1], state[len(host)+1:]
	next[len(host)] = true
	for i := len(pattern) - 1; i >= 0; i-- {
		current[len(host)] = false
		for j := len(host) - 1; j >= 0; j-- {
			switch pattern[i] {
			case '*':
				current[j] = next[j] || current[j+1] || i == len(pattern)-1
			case '?':
				current[j] = next[j+1]
			default:
				current[j] = pattern[i] == host[j] && next[j+1]
			}
		}
		next, current = current, next
	}
	return next[0]
}
