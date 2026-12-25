package profile

import "testing"

func TestLegacyExportSourceExactSingleFiles(t *testing.T) {
	paths := map[string]string{
		"mysql":           "/tmp/xirang-mysql-backup.sql",
		"postgres":        "/tmp/xirang-pg-backup.sql",
		"redis":           "/tmp/xirang-redis-backup.rdb",
		"docker-mysql":    "/tmp/xirang-docker-mysql-backup.sql",
		"docker-postgres": "/tmp/xirang-docker-pg-backup.sql",
		"docker-redis":    "/tmp/xirang-docker-redis-backup.rdb",
	}
	for id, path := range paths {
		if !LegacyExportSource(id, path) {
			t.Errorf("%s not recognized", id)
		}
		for _, wrong := range []string{path + "/", path + ".old", " " + path, "/tmp/../" + path[1:]} {
			if LegacyExportSource(id, wrong) {
				t.Errorf("%s accepted %q", id, wrong)
			}
		}
		if LegacyExportSource("unknown", path) {
			t.Errorf("unknown profile accepted %q", path)
		}
	}
	for _, id := range []string{"mongodb", "docker-mongodb"} {
		for _, path := range []string{"/tmp/xirang-mongo-backup", "/tmp/xirang-docker-mongo-backup"} {
			if LegacyExportSource(id, path) {
				t.Errorf("directory accepted: %s %s", id, path)
			}
		}
	}
}
