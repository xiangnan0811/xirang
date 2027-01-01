package recoverylaunch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
)

// SplitAlias is stable across restarts and independent of the original
// service name's DNS spelling. It is shared with follow-up verification.
func SplitAlias(project, service string) string {
	sum := sha256.Sum256([]byte(project + "\x00" + service))
	return "xr-pg-" + hex.EncodeToString(sum[:20])
}

var errSplitHost = errors.New("PostgreSQL client host binding unavailable")

// ValidateSplitPGReferences runs only for split projects, after the compiler
// has resolved local aliases. The login probe authenticates one host field;
// another field must not retain a reference to a removed database service.
func ValidateSplitPGReferences(app ComposeService, hosts map[string]bool, verifiedHost string) error {
	_, _, err := splitHostField(app.Environment, hosts, verifiedHost)
	return err
}

func splitHostField(env FixedEnvironment, hosts map[string]bool, service string) (string, *url.URL, error) {
	var field string
	var uri *url.URL
	for key, raw := range env {
		if raw == "" {
			continue
		}
		host, port, u := environmentHost(key, raw)
		switch key {
		case "PGHOST", "POSTGRES_HOST", "DB_HOST":
			if raw != service {
				return "", nil, errSplitHost
			}
		case "DATABASE_URL", "POSTGRES_URL", "DB_URL":
			if u == nil || host != service || u.Scheme != "postgres" && u.Scheme != "postgresql" || port != "" && port != "5432" {
				return "", nil, errSplitHost
			}
			uri = u
		default:
			if u != nil && (strings.HasPrefix(u.Scheme, "postgresql+") || strings.HasPrefix(u.Scheme, "postgres+") || u.Scheme == "postgresql" || u.Scheme == "postgres") {
				return "", nil, errSplitHost
			}
			if _, db := hosts[host]; host != "" && (db || host == service) {
				return "", nil, errSplitHost
			}
			continue
		}
		if field != "" {
			return "", nil, errSplitHost
		}
		field = key
	}
	if (field == "") != (service == "") {
		return "", nil, errSplitHost
	}
	return field, uri, nil
}

// RewriteSplitPGClient changes nothing unless the complete environment can be
// rebound. The same check protects verification of later backup generations.
func RewriteSplitPGClient(env FixedEnvironment, project, service string) error {
	if project == "" || service == "" {
		return errSplitHost
	}
	field, u, err := splitHostField(env, nil, service)
	if err != nil {
		return err
	}
	value := SplitAlias(project, service)
	if u != nil {
		if port := u.Port(); port != "" {
			value += ":" + port
		}
		u.Host = value
		value = u.String()
	}
	env[field] = value
	return nil
}
