package recoverylaunch

import (
	"strings"

	"gopkg.in/yaml.v3"
)

func IsPostgres(image string) bool {
	name, _, _ := strings.Cut(image, "@")
	name, _, _ = strings.Cut(name, ":")
	switch name {
	case "postgres", "library/postgres", "docker.io/library/postgres", "docker.io/postgres":
		return true
	}
	return false
}

func pgDataVolume(m *yaml.Node) (string, bool) {
	var source, target string
	if scalar(m) {
		parts := strings.Split(m.Value, ":")
		if len(parts) != 2 && (len(parts) != 3 || parts[2] != "rw") {
			return "", false
		}
		source, target = parts[0], parts[1]
	} else {
		fields, ok := mapping(m, "type", "source", "target", "read_only")
		if !ok || !scalar(fields["type"]) || !scalar(fields["source"]) || !scalar(fields["target"]) {
			return "", false
		}
		if ro := fields["read_only"]; ro != nil && (ro.Tag != "!!bool" || ro.Value != "false") {
			return "", false
		}
		source, target = fields["source"].Value, fields["target"].Value
		if fields["type"].Value == "bind" && !strings.HasPrefix(source, "./") || fields["type"].Value != "bind" && (fields["type"].Value != "volume" || !serviceName.MatchString(source)) {
			return "", false
		}
	}
	return source, (serviceName.MatchString(source) || strings.HasPrefix(source, "./") && validRelative(source[2:])) && (target == "/var/lib/postgresql/data" || target == "/var/lib/postgresql")
}

// The first logical capture omits the physical bind. Historical points can
// retain an empty directory, but never adopt live data from that directory.
func retiredPGBind(inventory []Entry, name string) bool {
	for _, entry := range inventory {
		if entry.Path == name && entry.Type != Directory || strings.HasPrefix(entry.Path, name+"/") {
			return false
		}
	}
	return true
}
