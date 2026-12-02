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

const poolSchemaCount = 32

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

// Open acquires an exclusive reusable pre-migrated schema for integration tests,
// falling back to OpenIsolated if all pool slots are concurrently held.
// Automatically skips when go test -short is active.
func Open(t testing.TB) *postgres.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping PostgreSQL integration test in -short mode")
	}
	ctx := context.Background()
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}

	var lockedSlot string
	var lockConn *pgxpool.Conn
	for i := range poolSchemaCount {
		candidate := fmt.Sprintf("t_pool_%d", i)
		conn, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var acquired bool
		err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext($1))", "ap_pgtest_slot_"+candidate).Scan(&acquired)
		if err != nil {
			conn.Release()
			t.Fatal(err)
		}
		if acquired {
			lockedSlot = candidate
			lockConn = conn
			break
		}
		conn.Release()
	}
	if lockedSlot == "" {
		return OpenIsolated(t)
	}

	// Register advisory-lock release BEFORE schema pool close so LIFO cleanup
	// closes all schema connections first, then releases the exclusive lock.
	t.Cleanup(func() {
		if _, err := lockConn.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtext($1))", "ap_pgtest_slot_"+lockedSlot); err != nil {
			t.Errorf("unlock test schema slot %s: %v", lockedSlot, err)
		}
		lockConn.Release()
	})

	pool := openSchemaPool(t, db, lockedSlot)
	t.Cleanup(pool.Close)

	digest := postgres.TestSchemaDigest()
	var currentDigest string
	err = pool.QueryRow(ctx, "SELECT digest FROM pgtest_meta LIMIT 1").Scan(&currentDigest)
	if err == nil && currentDigest == digest {
		if store, resetErr := postgres.ResetTestSchema(ctx, pool); resetErr == nil {
			return store
		}
	}

	if _, err := db.Exec(ctx, "DROP SCHEMA IF EXISTS "+lockedSlot+" CASCADE"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "CREATE SCHEMA "+lockedSlot); err != nil {
		t.Fatal(err)
	}
	store, err := postgres.OpenTestSchema(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "CREATE TABLE pgtest_meta (digest TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO pgtest_meta (digest) VALUES ($1)", digest); err != nil {
		t.Fatal(err)
	}
	return store
}

// OpenIsolated creates a fresh throwaway random schema and drops it on cleanup.
// Use for migration or DDL-mutating tests; normal integration tests should use Open.
func OpenIsolated(t testing.TB) *postgres.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping PostgreSQL integration test in -short mode")
	}
	ctx := context.Background()
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("t_%x", nonce)
	if _, err = db.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	pool := openSchemaPool(t, db, schema)
	t.Cleanup(pool.Close)
	store, err := postgres.OpenTestSchema(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func openSchemaPool(t testing.TB, db *pgxpool.Pool, schema string) *pgxpool.Pool {
	t.Helper()
	target, err := url.Parse(db.Config().ConnString())
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	q := target.Query()
	q.Set("search_path", schema+",public")
	q.Set("pool_max_conns", "4")
	target.RawQuery = q.Encode()
	pool, err := pgxpool.New(context.Background(), target.String())
	if err != nil {
		t.Fatal(err)
	}
	return pool
}
