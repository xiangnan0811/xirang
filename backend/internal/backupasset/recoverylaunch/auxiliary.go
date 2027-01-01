package recoverylaunch

import "strings"

// Only recognize repositories with a known, data-only default mount layout.
// Do not strip a registry port or a namespace from an unrelated repository.
func auxiliaryRepository(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	if i := strings.LastIndexByte(name, ':'); i > strings.LastIndexByte(name, '/') {
		name = name[:i]
	}
	switch strings.TrimPrefix(name, "docker.io/") {
	case "redis", "library/redis":
		return "library/redis"
	case "valkey/valkey":
		return "valkey/valkey"
	case "nginx", "library/nginx":
		return "library/nginx"
	}
	return ""
}

func ValidAuxiliaryDigest(origin string) bool {
	return strings.Contains(origin, "@") && validImage(origin) && auxiliaryRepository(origin) != ""
}

// AuxiliaryDigestMatches accepts only a repository identity attested by the
// original managed image index. A Docker config ID is not a registry digest.
func AuxiliaryDigestMatches(ref, origin string) bool {
	if !validImage(ref) || !ValidAuxiliaryDigest(origin) {
		return false
	}
	_, digest, _ := strings.Cut(origin, "@")
	_, pin, pinned := strings.Cut(ref, "@")
	return auxiliaryRepository(origin) == auxiliaryRepository(ref) && (!pinned || pin == digest)
}

// A legacy launch without repository evidence cannot establish that a mounted
// proxy or cache is independent of a database on the next restore.
func NeedsAuxiliaryProof(app ComposeService) bool {
	if len(app.Mounts) == 0 || auxiliaryRepository(app.Image) == "" {
		return false
	}
	for key := range app.Environment {
		if key != "TZ" {
			return false
		}
	}
	return true
}

// IndependentAuxiliary identifies services whose default process and mounts
// are sufficient to rule out an unverified mounted database client. Callers
// separately verify that the authenticated copy was actually used.
func IndependentAuxiliary(app ComposeService, digest string) bool {
	if !AuxiliaryDigestMatches(app.Image, digest) {
		return false
	}
	for key := range app.Environment {
		if key != "TZ" {
			return false
		}
	}
	repo := auxiliaryRepository(app.Image)
	for _, mount := range app.Mounts {
		if mount.Type != Directory {
			return false
		}
		switch repo {
		case "library/redis", "valkey/valkey":
			if mount.Target != "/data" {
				return false
			}
		case "library/nginx":
			if mount.Target != "/usr/share/nginx/html" && mount.Target != "/var/cache/nginx" {
				return false
			}
		}
	}
	return true
}
