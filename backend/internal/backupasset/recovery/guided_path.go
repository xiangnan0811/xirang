package recovery

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidGuidedAbsoluteDestination checks the syntax of a new direct destination.
// Filesystem authority is established separately by a read-only target probe.
func ValidGuidedAbsoluteDestination(destination string) bool {
	_, _, ok := splitGuidedAbsoluteDestination(destination)
	return ok
}

// splitGuidedAbsoluteDestination accepts only the path the operator supplied.
// It does not clean paths: the existing parent and the new leaf are distinct
// authority inputs and must not be silently rewritten.
func splitGuidedAbsoluteDestination(destination string) (parent, leaf string, ok bool) {
	if len(destination) < 2 || len(destination) > 4096 || !utf8.ValidString(destination) ||
		destination[0] != '/' || strings.ContainsRune(destination, '\\') ||
		strings.HasSuffix(destination, "/") {
		return "", "", false
	}
	for _, r := range destination {
		if unicode.IsControl(r) {
			return "", "", false
		}
	}
	for _, component := range strings.Split(destination[1:], "/") {
		if component == "" || component == "." || component == ".." || component == ".xirang-guided-jobs" || len(component) > 255 {
			return "", "", false
		}
	}
	index := strings.LastIndexByte(destination, '/')
	parent, leaf = destination[:index], destination[index+1:]
	if parent == "" || !ValidGuidedRecoveryDestination(leaf) {
		return "", "", false
	}
	return parent, leaf, true
}
