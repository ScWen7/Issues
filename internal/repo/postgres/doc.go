// Package postgres reserves the M3 PostgreSQL implementation of internal/repo.Store.
// M1 ships with pure-Go SQLite (internal/repo/sqlite) using standard SQL types and JSON
// columns so switching to PostgreSQL requires only adding this adapter without changing
// domain, workflow, knowledge, checker, or HTTP API layers.
package postgres
