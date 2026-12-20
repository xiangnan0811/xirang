package bootstrap

import (
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"xirang/backend/internal/database"
	"xirang/backend/internal/database/pgfixture"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Finish(m.Run()))
}

func openAccountRecoveryState(t *testing.T) *gorm.DB {
	t.Helper()
	return accountRecoveryPostgresFixture(t, true)
}

func openAccountRecoveryPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	return accountRecoveryPostgresFixture(t, false)
}

func accountRecoveryPostgresFixture(t *testing.T, allowTemplate bool) *gorm.DB {
	t.Helper()
	rawDSN := os.Getenv("TEST_POSTGRES_DSN")
	if rawDSN == "" {
		t.Skip("TEST_POSTGRES_DSN is required for real PostgreSQL account recovery evidence")
	}
	parsed, err := url.Parse(rawDSN)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	if allowTemplate {
		if clone, ok := pgfixture.Latest(t, rawDSN, database.RunMigrations); ok {
			return connectAccountRecoveryPostgres(t, clone, true)
		}
	}
	root, err := gorm.Open(postgres.Open(rawDSN), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal("open recovery PostgreSQL root connection")
	}
	rootSQL, err := root.DB()
	if err != nil {
		t.Fatal("get PostgreSQL root pool")
	}
	t.Cleanup(func() { _ = rootSQL.Close() })
	id, err := GenerateAccountRecoveryOperationID()
	if err != nil {
		t.Fatal("generate exclusive recovery schema ID")
	}
	schema := "account_recovery_test_" + id
	if err := root.Exec(fmt.Sprintf(`CREATE SCHEMA "%s"`, schema)).Error; err != nil {
		t.Fatal("create exclusive recovery schema")
	}
	t.Cleanup(func() {
		if err := root.Exec(fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)).Error; err != nil {
			t.Error("drop exclusive recovery schema")
		}
	})
	query := parsed.Query()
	query.Set("search_path", schema)
	query.Set("timezone", "UTC")
	parsed.RawQuery = query.Encode()
	return connectAccountRecoveryPostgres(t, parsed.String(), false)
}

func connectAccountRecoveryPostgres(t *testing.T, dsn string, migrated bool) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard, NowFunc: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }})
	if err != nil {
		t.Fatal("open isolated recovery PostgreSQL pool")
	}
	finishAccountRecoveryFixture(t, db, migrated)
	return db
}

func TestAccountRecoveryPostgres(t *testing.T) {
	testAccountRecovery(t, openAccountRecoveryPostgres, openAccountRecoveryState)
}
