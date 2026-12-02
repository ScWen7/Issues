// Package pgtest creates isolated PostgreSQL stores for integration tests.
package pgtest

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

var database = sync.OnceValues(func() (*pgxpool.Pool, error) {
	dsn := os.Getenv("AGENTPLATFORM_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://localhost:5432/agentplatform_test?sslmode=disable"
	}
	ctx := context.Background()
	db, err := postgres.ConnectDatabase(ctx, dsn)
	if err != nil {
		return nil, err
	}
	// Test packages run in separate processes. Serialize only the database-wide
	// extension installation, using the same lock as production migration.
	if _, err := db.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('agentplatform schema'));"+postgres.TestDatabaseExtension); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
})

func Open(t testing.TB) *postgres.Store {
	t.Helper()
	ctx := context.Background()
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	var nonce [12]byte
	rand.Read(nonce[:])
	schema := fmt.Sprintf("t_%x", nonce)
	if _, err = db.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	target, err := url.Parse(db.Config().ConnString())
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	q := target.Query()
	q.Set("search_path", schema+",public")
	q.Set("pool_max_conns", "4")
	target.RawQuery = q.Encode()
	pool, err := pgxpool.New(ctx, target.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store, err := postgres.OpenTestSchema(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	return store
}
