package recoverytarget

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"xirang/backend/internal/backupasset/recoverydocker"
)

func testLegacyPGCluster(t *testing.T, ctx context.Context, source *pgServer, run func(context.Context, string, ...string) (string, error), sql func(*pgServer, string, string, string) string) {
	t.Helper()
	dump, err := run(ctx, "", "exec", source.id, "pg_dumpall", "-U", "postgres")
	if err != nil {
		t.Fatal("synthetic cluster export failed")
	}
	prefix := []byte(dump)
	tail := prefix[max(len(prefix)-1024, 0):]
	if LegacyPGMajor(prefix, tail) == "" {
		t.Fatalf("native cluster metadata rejected: version=%t role=%t footer=%t", strings.Contains(dump, "-- Dumped from database version"), strings.Contains(dump, "ALTER ROLE postgres WITH SUPERUSER"), pgLegacyEnd.Match(tail))
	}
	ambiguous := strings.Replace(dump, "CREATE ROLE postgres;", "CREATE ROLE other;\nALTER ROLE other WITH SUPERUSER LOGIN INHERIT;\nCREATE ROLE postgres;", 1)
	if LegacyPGMajor([]byte(ambiguous), tail) != "" || LegacyPGMajor(prefix, []byte("-- truncated")) != "" {
		t.Fatal("ambiguous or incomplete cluster accepted")
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	req := Request{Version: SchemaVersion, Operation: "inspect", JobID: hex.EncodeToString(nonce[:]), Root: t.TempDir(), Parent: "output", Name: "restored"}
	parent := filepath.Join(req.Root, req.Parent)
	if err = os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	seen := Execute(req)
	if seen.Outcome != Ready || seen.Identity == nil {
		t.Fatal("inspection failed")
	}
	pub := filepath.Join(parent, req.Name)
	if err = os.Mkdir(pub, 0700); err != nil {
		t.Fatal(err)
	}
	fd, err := openRoot(pub)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Errorf("close directory: %v", err)
		}
	}()
	id, err := identity(fd)
	if err != nil {
		t.Fatal(err)
	}
	item := pgTestFile(t, pub, ".xirang-docker-postgres.sql", []byte(dump+"\n"))
	req.Operation = "launch"
	req.Expected = seen.Identity
	req.ExpectedPublishedIdentity = &id
	req.Items = []Item{{Type: "directory"}, item}
	req.Launch = &LaunchCommand{Action: "pg_import", ManifestSHA256: item.SHA256, PGImports: []PGImportCommand{{Scope: "cluster", SHA256: item.SHA256}}}
	project := "xirang-" + req.JobID
	filter := "label=" + pgProjectLabel + "=" + project
	t.Cleanup(func() {
		clean, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		ids, err := run(clean, "", "ps", "-aq", "--no-trunc", "--filter", filter)
		if err != nil {
			t.Error("cluster cleanup inspection failed")
			return
		}
		for _, cid := range strings.Fields(ids) {
			if !lowerHex(cid, 64) {
				t.Error("invalid test ID")
				continue
			}
			if _, err := run(clean, "", "rm", "-fv", cid); err != nil {
				t.Error("cluster cleanup failed")
			}
		}
	})
	call := func() Response {
		t.Helper()
		frame, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		var response bytes.Buffer
		var result Response
		if Serve(bytes.NewReader(frame), &response) != nil || json.Unmarshal(response.Bytes(), &result) != nil {
			t.Fatal("helper response unavailable")
		}
		return result
	}
	req.Launch.ManifestSHA256 = strings.Repeat("a", 64)
	if got := call(); got.Outcome == Ready {
		t.Fatal("unbound SQL accepted")
	}
	req.Launch.ManifestSHA256 = item.SHA256
	req.Items = append(req.Items, Item{Type: "regular", Path: "extra.sql", Size: 1, SHA256: strings.Repeat("b", 64)})
	if got := call(); got.Launch == nil || got.Launch.Status != recoverydocker.Rejected {
		t.Fatal("scope expanded")
	}
	req.Items = req.Items[:2]
	if ids, err := run(ctx, "", "ps", "-aq", "--filter", filter); err != nil || ids != "" {
		t.Fatal("database created before authorization")
	}
	got := call()
	r := got.Launch
	if got.Outcome != Ready || r == nil || r.Status != recoverydocker.OK || len(r.PGContainers) != 1 || len(r.PGImported) != 1 || r.PGImported[0] != item.SHA256 || r.Ready || r.ServicesEvidence != nil {
		t.Fatalf("isolated cluster import: outcome=%s result=%+v", got.Outcome, r)
	}
	target := &pgServer{id: r.PGContainers[0]}
	if sql(target, "postgres", "selected", "SELECT body FROM records;") != "before" || sql(target, "postgres", "separate", "SELECT id FROM untouched;") != "42" {
		t.Fatal("explicit whole cluster data missing")
	}
	if network, err := run(ctx, "", "inspect", "--format", "{{.HostConfig.NetworkMode}} {{len .HostConfig.PortBindings}}", target.id); err != nil || network != "none 0" {
		t.Fatal("cluster exposed to network")
	}
	if retry := call(); retry.Launch == nil || retry.Launch.Status != recoverydocker.Conflict {
		t.Fatal("adopted existing database")
	}
	if sql(target, "postgres", "selected", "SELECT count(*) FROM records;") != "1" {
		t.Fatal("repeat import changed data")
	}
}
