package recoverytarget

import (
	"bufio"
	"bytes"
	"regexp"
	"strings"
)

var pgLegacyVersion = regexp.MustCompile(`^-- Dumped from database version ([1-9][0-9])(?:\.| |$)`)
var pgLegacyAdmin = regexp.MustCompile(`^ALTER ROLE ("(?:[^"]|"")*"|[a-z_][a-z0-9_$]*) WITH SUPERUSER `)
var pgLegacyEnd = regexp.MustCompile(`\n-- PostgreSQL database cluster dump complete\n--(?:\n+\\unrestrict [a-zA-Z0-9]+)?\n*$`)

type pgClusterHeader struct {
	major, admin       string
	skipStart, skipEnd int64
}

// LegacyPGMajor recognizes an eligible pg_dumpall package from at most the
// first 4 MiB and last 1024 bytes. No SQL or role details leave the helper.
func LegacyPGMajor(prefix, tail []byte) string {
	h, ok := legacyPGMetadata(prefix, tail)
	if !ok {
		return ""
	}
	return h.major
}

// PG16+ checks the original GRANTED BY identity. A new cluster must have the
// same bootstrap principal; omit only its redundant CREATE ROLE statement.
func legacyPGMetadata(prefix, tail []byte) (pgClusterHeader, bool) {
	var h pgClusterHeader
	if !bytes.HasPrefix(prefix, []byte("--\n-- PostgreSQL database cluster dump\n--\n")) || !pgLegacyEnd.Match(tail) {
		return h, false
	}
	scanner := bufio.NewScanner(bytes.NewReader(prefix[:min(len(prefix), 4<<20)]))
	var previous string
	var offset int64
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.ContainsRune(line, '\r') {
			return h, false
		}
		if match := pgLegacyVersion.FindSubmatch(line); match != nil {
			h.major = string(match[1])
			return h, h.admin != ""
		}
		if match := pgLegacyAdmin.FindSubmatch(line); match != nil {
			token := string(match[1])
			if h.admin != "" || previous != "CREATE ROLE "+token+";" || !bytes.Contains(line, []byte(" LOGIN ")) {
				return h, false
			}
			h.admin = token
			if token[0] == '"' {
				h.admin = strings.ReplaceAll(token[1:len(token)-1], `""`, `"`)
			}
			if !pgName(h.admin) || strings.HasPrefix(h.admin, "pg_") {
				return h, false
			}
			h.skipStart, h.skipEnd = offset-int64(len(previous)+1), offset
		}
		previous = ""
		if bytes.HasPrefix(line, []byte("CREATE ROLE ")) {
			previous = string(line)
		}
		offset += int64(len(line) + 1)
	}
	return h, false
}
