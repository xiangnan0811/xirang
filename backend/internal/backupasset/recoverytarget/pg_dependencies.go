package recoverytarget

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Reserved for the private bootstrap process, never an application login.
const pgAdmin = "xirang_restore_admin"

var errPGMembership = errors.New("PostgreSQL login dependencies unavailable or inconsistent for selected databases")

type pgMembership struct{ Parent, Member string }
type pgDependencies struct {
	Database   string     `json:"database"`
	Properties string     `json:"properties,omitempty"`
	Roots      []string   `json:"roots"`
	Logins     []string   `json:"logins"`
	Edges      [][]string `json:"edges"`
}

func decodePGDependencies(raw []byte, db string) (*pgDependencies, error) {
	var d pgDependencies
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || d.Database != db || d.Roots == nil || d.Logins == nil || d.Edges == nil {
		return nil, errPGMembership
	}
	if db == "postgres" && !lowerHex(d.Properties, 64) || db != "postgres" && d.Properties != "" {
		return nil, errPGMembership
	}
	valid := func(name string) bool { return pgName(name) && name != pgAdmin && !strings.HasPrefix(name, "pg_") }
	for _, names := range [][]string{d.Roots, d.Logins} {
		for _, name := range names {
			if !valid(name) {
				return nil, errPGMembership
			}
		}
	}
	for _, edge := range d.Edges {
		if len(edge) != 2 || !valid(edge[0]) || !valid(edge[1]) || edge[0] == edge[1] {
			return nil, errPGMembership
		}
	}
	return &d, nil
}
