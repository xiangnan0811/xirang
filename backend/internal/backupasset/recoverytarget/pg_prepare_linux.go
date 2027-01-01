package recoverytarget

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
	"xirang/backend/internal/backupasset/recoverylaunch"
)

type pgArchive struct {
	file             *os.File
	stat             unix.Stat_t
	database, digest string
	server           *pgServer
	roles            *pgDependencies
	grants           []pgMembership
}

type pgServer struct {
	service   recoverylaunch.ComposeService
	id        string
	bootstrap string
	identity  string
	marker    string
	alias     string
	logins    map[string]string
	probes    []pgLogin
}

type pgLogin struct{ database, user string }

type preparedPGImport struct {
	archives []*pgArchive
	servers  []*pgServer
	split    *PGSplit
	remote   bool
}

func (p *preparedPGImport) close() {
	for _, a := range p.archives {
		if a.file != nil {
			_ = a.file.Close()
		}
	}
}
func (p *preparedPGImport) containerIDs() []string {
	ids := make([]string, len(p.archives))
	for i, a := range p.archives {
		ids[i] = a.server.id
	}
	return ids
}

// ReadHead in PostgreSQL's pg_backup_archiver stores the originating database
// before the server version. Integers are sign byte + little endian magnitude.
func pgDatabase(header []byte) (string, error) {
	if len(header) < 12 || string(header[:5]) != "PGDMP" || header[5] != 1 || header[6] < 10 || header[6] > 16 || header[8] != 4 || header[10] != 1 {
		return "", errPG
	}
	off := 11 + 7*5
	if header[6] >= 15 {
		off++
	} else {
		off += 5
	}
	if len(header) < off+5 || header[off] != 0 {
		return "", errPG
	}
	n := binary.LittleEndian.Uint32(header[off+1:])
	off += 5
	if n > 63 || len(header)-off < int(n) {
		return "", errPG
	}
	name := string(header[off : off+int(n)])
	if !pgName(name) || name == "template0" || name == "template1" {
		return "", errPG
	}
	return name, nil
}

func (a *pgArchive) stable() bool {
	var st unix.Stat_t
	return unix.Fstat(int(a.file.Fd()), &st) == nil && sameStat(a.stat, st)
}

func openPGArchive(dir int, item Item, c PGImportCommand) (*pgArchive, error) {
	fd, err := unix.Openat2(dir, item.Path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: beneath})
	if err != nil {
		return nil, errPG
	}
	a := &pgArchive{file: os.NewFile(uintptr(fd), "database"), digest: c.SHA256}
	ok := false
	defer func() {
		if !ok {
			_ = a.file.Close()
		}
	}()
	if unix.Fstat(fd, &a.stat) != nil || a.stat.Mode&unix.S_IFMT != unix.S_IFREG || a.stat.Size <= 0 || uint64(a.stat.Size) != item.Size {
		return nil, errPG
	}
	h := sha256.New()
	if _, err = io.Copy(h, a.file); err != nil || hex.EncodeToString(h.Sum(nil)) != c.SHA256 || !a.stable() {
		return nil, errPG
	}
	var header [512]byte
	n, err := a.file.ReadAt(header[:], 0)
	if err != nil && err != io.EOF {
		return nil, errPG
	}
	if c.Scope == "cluster" {
		base := path.Base(item.Path)
		if (base != ".xirang-postgres.sql" && base != ".xirang-docker-postgres.sql") || !bytes.HasPrefix(header[:n], []byte("--\n-- PostgreSQL database cluster dump\n--\n")) {
			return nil, errPG
		}
	} else {
		a.database, err = pgDatabase(header[:n])
		if err != nil || c.Database != "" && a.database != c.Database {
			return nil, errPG
		}
		if a.database == "postgres" && len(c.RoleEvidence) == 0 {
			return nil, errPGMembership
		}
		if len(c.RoleEvidence) > 0 {
			a.roles, err = decodePGDependencies(c.RoleEvidence, a.database)
			if err != nil {
				return nil, err
			}
		}
	}
	ok = true
	return a, nil
}

func pgDefault(s recoverylaunch.ComposeService) (string, string) {
	user := s.Environment["POSTGRES_USER"]
	if user == "" {
		user = "postgres"
	}
	db := s.Environment["POSTGRES_DB"]
	if db == "" {
		db = user
	}
	return user, db
}

func preparePGImport(req Request, publishedFD int, spec *recoverylaunch.ComposeSpec) (*preparedPGImport, error) {
	p := new(preparedPGImport)
	if req.Launch == nil || spec == nil || !validPGImports(req.Launch.PGImports) {
		return nil, errPG
	}
	p.split = req.Launch.PGSplit
	if p.split != nil && !validPGSplit(req.Launch) {
		return nil, errPG
	}
	verify := req.Launch.Action == "compose_up" || p.split != nil && req.Launch.Action == "pg_verify"
	p.remote = p.split != nil && verify
	if verify && len(req.Launch.PGContainers) != len(req.Launch.PGImports) || !verify && (req.Launch.Action != "pg_import" || len(req.Launch.PGContainers) != 0) {
		return nil, errPG
	}
	success := false
	defer func() {
		if !success {
			p.close()
		}
	}()
	for _, svc := range spec.Services {
		if recoverylaunch.IsPostgres(svc.Image) {
			if p.split != nil && (svc.Copy == nil || !strings.HasPrefix(svc.Copy.ID, "sha256:") || !lowerHex(strings.TrimPrefix(svc.Copy.ID, "sha256:"), 64)) {
				return nil, errPG
			}
			p.servers = append(p.servers, &pgServer{service: svc, logins: map[string]string{}})
		}
	}
	selected := make(map[string]map[string]bool)
	for i, c := range req.Launch.PGImports {
		var found *Item
		for j := range req.Items {
			it := &req.Items[j]
			if it.Type == "regular" && it.SHA256 == c.SHA256 {
				if found != nil {
					return nil, errPG
				}
				found = it
			}
		}
		var a *pgArchive
		if p.remote {
			// The application target never receives a database archive.
			if found != nil {
				return nil, errPG
			}
			roles, err := splitRoles(c)
			if err != nil {
				return nil, err
			}
			a = &pgArchive{database: roles.Database, digest: c.SHA256, roles: roles}
		} else {
			if found == nil {
				return nil, errPG
			}
			var err error
			a, err = openPGArchive(publishedFD, *found, c)
			if err != nil {
				return nil, err
			}
		}
		p.archives = append(p.archives, a)
		for _, s := range p.servers {
			// Never use POSTGRES_DB to disambiguate two different instances.
			// Their database names and credentials can legitimately coincide.
			if c.Service != "" && (c.ProjectPath != s.service.ProjectDir || c.Service != s.service.SourceName) || c.Service == "" && (len(p.servers) > 1 || s.service.RequiresPGImport) {
				continue
			}
			if a.server != nil {
				return nil, errPG
			}
			a.server = s
		}
		if a.server == nil {
			return nil, errPG
		}
		s := a.server
		if verify {
			id := req.Launch.PGContainers[i]
			if !lowerHex(id, 64) || s.id != "" && s.id != id {
				return nil, errPG
			}
			s.id = id
			if p.remote {
				proof := p.split.Identities[i]
				if s.identity != "" && s.identity != proof {
					return nil, errPG
				}
				s.identity = proof
			}
		}
		name := s.service.Name
		if selected[name] == nil {
			selected[name] = make(map[string]bool)
		}
		if selected[name][a.database] {
			return nil, errPG
		}
		selected[name][a.database] = true
	}
	if p.split != nil && (p.remote == (len(spec.Services) == len(p.servers))) {
		return nil, errPG
	}
	if err := p.bindClients(spec, selected); err != nil {
		return nil, err
	}
	if err := p.planMemberships(); err != nil {
		return nil, err
	}
	// Compose must not reintroduce the physical database or expose its ports
	// when persisting the generated project for a later restart.
	for i := range spec.Services {
		svc := &spec.Services[i]
		if selected[svc.Name] != nil {
			svc.Mounts = nil
			svc.Ports = nil
		}
	}
	success = true
	return p, nil
}
