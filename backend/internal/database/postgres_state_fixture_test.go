package database

import (
	"database/sql"
	"os"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"xirang/backend/internal/database/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Finish(m.Run()))
}

// openStateAt is only for tests whose starting point is a pristine schema; the
// migration itself must not be the operation under test.
func (fixture migrationFixture) openStateAt(t *testing.T, version uint) (*migrate.Migrate, *sql.DB) {
	t.Helper()
	if fixture.engine != "postgres" {
		return fixture.openAt(t, version)
	}
	dsn, ok := pgfixture.Version(t, fixture.dsn, version, func(t *testing.T, dsn string) {
		buildPostgresStateTemplate(t, dsn, version)
	})
	if !ok {
		return fixture.openAt(t, version)
	}
	migrator, db := openPostgresStateMigrator(t, dsn)
	t.Cleanup(func() {
		sourceErr, databaseErr := migrator.Close()
		if sourceErr != nil || databaseErr != nil {
			t.Errorf("close PostgreSQL fixture migrator: source=%v database=%v", sourceErr, databaseErr)
		}
	})
	return migrator, db
}

func openPostgresStateMigrator(t *testing.T, dsn string) (*migrate.Migrate, *sql.DB) {
	t.Helper()
	db, err := openPostgresSQLDB(dsn)
	if err != nil {
		t.Fatalf("open PostgreSQL fixture database: %v", err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		t.Fatalf("ping PostgreSQL fixture database: %v", err)
	}
	source, err := iofs.New(postgresMigrationsFS, "migrations/postgres")
	if err != nil {
		_ = db.Close()
		t.Fatalf("open embedded PostgreSQL migrations: %v", err)
	}
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{})
	if err != nil {
		_ = source.Close()
		_ = db.Close()
		t.Fatalf("create PostgreSQL migration driver: %v", err)
	}
	migrator, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		_ = source.Close()
		_ = driver.Close()
		t.Fatalf("create PostgreSQL migrator: %v", err)
	}
	return migrator, db
}

func buildPostgresStateTemplate(t *testing.T, dsn string, version uint) {
	t.Helper()
	migrator, _ := openPostgresStateMigrator(t, dsn)
	defer func() {
		sourceErr, databaseErr := migrator.Close()
		if sourceErr != nil || databaseErr != nil {
			t.Fatalf("close PostgreSQL template migrator: source=%v database=%v", sourceErr, databaseErr)
		}
	}()
	migrateToBackupAssetVersion(t, migrator, version)
}
