package handlers

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xirang/backend/internal/database"
	"xirang/backend/internal/database/pgfixture"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Finish(m.Run()))
}

// openPristineMigratedRetryTransactionDB is for tests that only need the
// latest migrated state and do not depend on cross-transaction behavior.
func openPristineMigratedRetryTransactionDB(t *testing.T, engine string) *gorm.DB {
	t.Helper()
	if engine == "sqlite" {
		return openMigratedRetryTransactionDB(t, engine)
	}

	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not configured")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatalf("TEST_POSTGRES_DSN must be a PostgreSQL URL: %v", err)
	}
	cloneDSN, ok := pgfixture.Latest(t, dsn, database.RunMigrations)
	if !ok {
		return openMigratedRetryTransactionDB(t, engine)
	}
	db, err := gorm.Open(postgres.Open(cloneDSN), &gorm.Config{
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		t.Fatalf("open isolated PostgreSQL connection: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get isolated PostgreSQL connection: %v", err)
	}
	sqlDB.SetMaxOpenConns(8)
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close isolated PostgreSQL connection: %v", err)
		}
	})
	return db
}

var handlerTestDBSequence atomic.Uint64

// handlerTestDBName keeps shared in-memory SQLite fixtures isolated across
// repeated `go test -count` runs in the same test process.
func handlerTestDBName(t testing.TB) string {
	t.Helper()
	return fmt.Sprintf("%s-%d", strings.ReplaceAll(t.Name(), "/", "_"), handlerTestDBSequence.Add(1))
}
