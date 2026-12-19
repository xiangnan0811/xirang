// Package pgfixture provides isolated PostgreSQL databases for state tests.
package pgfixture

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type template struct {
	name   string
	schema string
	ready  bool
}

type server struct {
	admin     *sql.DB
	canCreate bool
	templates map[string]template
}

var fixtures struct {
	sync.Mutex
	nonce   string
	next    uint64
	servers map[string]*server
	logOnce sync.Once
}

// Finish drops templates and closes admin connections after all tests finish.
// Call it from TestMain and use its return value as the process exit code.
func Finish(code int) int {
	for _, server := range fixtures.servers {
		for _, template := range server.templates {
			if _, err := server.admin.Exec("DROP DATABASE " + pgx.Identifier{template.name}.Sanitize()); err != nil {
				fmt.Fprintf(os.Stderr, "drop PostgreSQL fixture template %s: %v\n", template.name, err)
				code = 1
			}
		}
		if err := server.admin.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close PostgreSQL fixture admin connection: %v\n", err)
			code = 1
		}
	}
	return code
}

// Latest clones a template migrated to the current schema. The caller must
// close its clone pool in t.Cleanup, registered after this call returns.
func Latest(t *testing.T, dsn string, migrate func(*gorm.DB, string) error) (string, bool) {
	t.Helper()
	return clone(t, dsn, "latest", func(t *testing.T, scopedDSN string) {
		t.Helper()
		if err := buildLatest(scopedDSN, migrate); err != nil {
			t.Fatalf("build latest PostgreSQL fixture template: %v", err)
		}
	})
}

// Version clones a template built by the database package's versioned
// embedded migrator. build must close all its connections before returning.
func Version(t *testing.T, dsn string, version uint, build func(*testing.T, string)) (string, bool) {
	t.Helper()
	return clone(t, dsn, fmt.Sprintf("version:%d", version), build)
}

func clone(t *testing.T, dsn, key string, build func(*testing.T, string)) (string, bool) {
	t.Helper()
	if os.Getenv("XIRANG_TEST_PG_TEMPLATE") == "0" {
		fixtures.logOnce.Do(func() { t.Log("PostgreSQL template fixtures disabled; using migrations per test") })
		return "", false
	}
	fixtures.Lock()
	defer fixtures.Unlock()
	if fixtures.servers == nil {
		var nonce [8]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			t.Fatalf("generate PostgreSQL fixture run nonce: %v", err)
		}
		fixtures.nonce = fmt.Sprintf("%x", nonce)
		fixtures.servers = make(map[string]*server)
	}
	s := fixtures.servers[dsn]
	if s == nil {
		admin, err := openDB(dsn, nil)
		if err != nil {
			t.Fatalf("open PostgreSQL fixture admin connection: %v", err)
		}
		var canCreate bool
		if err := admin.QueryRow(`SELECT rolcreatedb OR rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&canCreate); err != nil {
			_ = admin.Close()
			t.Fatalf("check PostgreSQL CREATEDB privilege: %v", err)
		}
		s = &server{admin: admin, canCreate: canCreate, templates: make(map[string]template)}
		fixtures.servers[dsn] = s
	}
	if !s.canCreate {
		fixtures.logOnce.Do(func() { t.Log("PostgreSQL role lacks CREATEDB; using migrations per test") })
		return "", false
	}
	tmpl, ok := s.templates[key]
	if !ok {
		fixtures.next++
		tmpl = template{
			name:   fmt.Sprintf("xirang_%s_t_%d", fixtures.nonce, fixtures.next),
			schema: fmt.Sprintf("xirang_backup_asset_%d", time.Now().UnixNano()),
		}
		if _, err := s.admin.Exec("CREATE DATABASE " + pgx.Identifier{tmpl.name}.Sanitize()); err != nil {
			t.Fatalf("create PostgreSQL fixture template: %v", err)
		}
		s.templates[key] = tmpl
		createSchema(t, StateDSN(t, dsn, tmpl.name, "public"), tmpl.schema)
		build(t, StateDSN(t, dsn, tmpl.name, tmpl.schema))
		tmpl.ready = true
		s.templates[key] = tmpl
	}
	if !tmpl.ready {
		t.Fatal("PostgreSQL fixture template migration did not complete")
	}
	fixtures.next++
	name := fmt.Sprintf("xirang_%s_c_%d", fixtures.nonce, fixtures.next)
	if _, err := s.admin.Exec("CREATE DATABASE " + pgx.Identifier{name}.Sanitize() + " TEMPLATE " + pgx.Identifier{tmpl.name}.Sanitize()); err != nil {
		t.Fatalf("clone PostgreSQL fixture template: %v", err)
	}
	t.Cleanup(func() {
		if _, err := s.admin.Exec("DROP DATABASE " + pgx.Identifier{name}.Sanitize()); err != nil {
			t.Errorf("drop PostgreSQL fixture clone %s: %v", name, err)
		}
	})
	return StateDSN(t, dsn, name, tmpl.schema), true
}

// StateDSN selects the fixture database and schema, overriding any database selectors in dsn.
func StateDSN(t *testing.T, dsn, database, schema string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme == "" {
		t.Fatalf("TEST_POSTGRES_DSN must be a PostgreSQL URL: %v", err)
	}
	parsed.Path = "/" + database
	parsed.RawPath = ""
	query := parsed.Query()
	// pgx applies query settings after the URL path, and accepts both spellings.
	query.Del("dbname")
	query.Del("database")
	query.Set("search_path", schema)
	query.Set("timezone", "UTC")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// openDB matches the database package's PostgreSQL timestamp scan settings.
func openDB(dsn string, afterConnect func(*pgx.Conn)) (*sql.DB, error) {
	if !strings.Contains(dsn, "timezone=") && !strings.Contains(dsn, "TimeZone=") {
		separator := " "
		if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
			separator = "?"
			if strings.Contains(dsn, "?") {
				separator = "&"
			}
		} else if strings.HasSuffix(dsn, " ") || dsn == "" {
			separator = ""
		}
		dsn += separator + "timezone=UTC"
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres DSN: %w", err)
	}
	zone := config.RuntimeParams["timezone"]
	if zone == "" {
		zone = "UTC"
		config.RuntimeParams["timezone"] = zone
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("load postgres timezone: %w", err)
	}
	return stdlib.OpenDB(*config, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamp", OID: pgtype.TimestampOID, Codec: &pgtype.TimestampCodec{ScanLocation: location}})
		conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: location}})
		if afterConnect != nil {
			afterConnect(conn)
		}
		return nil
	})), nil
}

func createSchema(t *testing.T, dsn, schema string) {
	t.Helper()
	admin, err := openDB(dsn, nil)
	if err != nil {
		t.Fatalf("open PostgreSQL template: %v", err)
	}
	if _, err := admin.Exec("CREATE SCHEMA " + pgx.Identifier{schema}.Sanitize()); err != nil {
		_ = admin.Close()
		t.Fatalf("create PostgreSQL template schema: %v", err)
	}
	if err := admin.Close(); err != nil {
		t.Fatalf("close PostgreSQL template schema connection: %v", err)
	}
}

func buildLatest(dsn string, migrate func(*gorm.DB, string) error) (result error) {
	var mu sync.Mutex
	var connections []*pgx.Conn
	pool, err := openDB(dsn, func(conn *pgx.Conn) {
		mu.Lock()
		connections = append(connections, conn)
		mu.Unlock()
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := pool.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("close template pool: %w", err))
		}
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range connections {
			if !conn.IsClosed() {
				if err := conn.Close(context.Background()); err != nil {
					result = errors.Join(result, fmt.Errorf("close template connection: %w", err))
				}
			}
		}
	}()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	if err != nil {
		return fmt.Errorf("open template GORM database: %w", err)
	}
	if err := migrate(db, "postgres"); err != nil {
		return fmt.Errorf("migrate template: %w", err)
	}
	return nil
}
