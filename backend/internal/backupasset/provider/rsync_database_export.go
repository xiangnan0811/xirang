package provider

import "strings"

func validRsyncDatabaseExportFilename(name string) bool {
	if len(name) > 255 || !strings.HasPrefix(name, ".xirang-") || strings.ContainsAny(name, "/\\\x00") {
		return false
	}
	for _, suffix := range []string{".sql", ".archive", ".rdb"} {
		if strings.HasSuffix(name, suffix) {
			return len(name) > len(".xirang-")+len(suffix)
		}
	}
	return false
}

func rsyncTreeManifestContainsExport(manifest rsyncTreeManifest, evidence rsyncTreeDatabaseExportEvidence) bool {
	for _, entry := range manifest.Entries {
		if entry.RelativePath == evidence.filename {
			return entry.Kind == rsyncTreeManifestRegular && entry.Mode == 0o600 && entry.Size == evidence.size && entry.ContentDigest == evidence.digest
		}
	}
	return false
}
