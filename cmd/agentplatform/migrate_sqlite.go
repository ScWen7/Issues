package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite"
	"slices"
)

// Parents precede every table that references them.
var migrationTables = []string{
	"projects", "workflow_templates", "tasks", "breakpoint_events", "runs",
	"node_activations", "node_attempts", "attempt_events", "human_gates",
	"delivery_receipts", "acceptance_decisions", "knowledge_items", "context_receipts",
	"chat_sessions", "chat_messages", "agents", "stage_sops", "stage_plan_nodes",
	"app_settings", "harness_assets", "harness_versions", "harness_bindings",
}

func runMigrateFromSQLite(args []string) error {
	fs := flag.NewFlagSet("migrate-from-sqlite", flag.ContinueOnError)
	source := fs.String("sqlite", "", "Required source SQLite file (opened read-only)")
	dsn := fs.String("dsn", "postgres://localhost:5432/agentplatform?sslmode=disable", "Target PostgreSQL DSN")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *source == "" {
		return fmt.Errorf("--sqlite is required")
	}
	ctx := context.Background()
	store, err := postgres.OpenUnseeded(ctx, *dsn)
	if err != nil {
		return err
	}
	defer store.Close()
	return migrateSQLite(ctx, *source, store.Pool(), os.Stdout)
}

type migrationColumn struct{ dataType, defaultValue string }
type migrationCount struct {
	table          string
	source, target int64
}

func migrateSQLite(ctx context.Context, sourcePath string, pool *pgxpool.Pool, output io.Writer) error {
	path, err := filepath.Abs(sourcePath)
	if err != nil {
		return err
	}
	sourceURL := url.URL{Scheme: "file", Path: path}
	sourceURL.RawQuery = "mode=ro"
	source, err := sql.Open("sqlite", sourceURL.String())
	if err != nil {
		return err
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	if _, err := source.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
		return err
	}
	// One read transaction keeps all tables and counts at the same WAL snapshot.
	readTx, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer readTx.Rollback()
	target, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer target.Rollback(ctx)
	counts := make([]migrationCount, 0, len(migrationTables))
	for _, table := range migrationTables {
		count, err := migrateSQLiteTable(ctx, readTx, target, table)
		if err != nil {
			return fmt.Errorf("migrate %s: %w", table, err)
		}
		counts = append(counts, count)
	}
	if err := advanceImportedRunCursors(ctx, readTx, target); err != nil {
		return fmt.Errorf("advance imported run cursors: %w", err)
	}
	if err := target.Commit(ctx); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(output, "table\tsource\ttarget"); err != nil {
		return err
	}
	for _, count := range counts {
		if _, err := fmt.Fprintf(output, "%s\t%d\t%d\n", count.table, count.source, count.target); err != nil {
			return err
		}
	}
	return nil
}

func advanceImportedRunCursors(ctx context.Context, source *sql.Tx, target pgx.Tx) error {
	rows, err := source.QueryContext(ctx, "SELECT id FROM runs")
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = target.Exec(ctx, `UPDATE runs SET last_event_seq = GREATEST(last_event_seq,
		COALESCE((SELECT MAX(seq) FROM attempt_events WHERE run_id = runs.id), 0))
		WHERE id = ANY($1::text[])`, ids)
	return err
}

func migrateSQLiteTable(ctx context.Context, source *sql.Tx, target pgx.Tx, table string) (migrationCount, error) {
	count := migrationCount{table: table}
	metadata, err := target.Query(ctx, `SELECT column_name, data_type, COALESCE(column_default, '') FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1`, table)
	if err != nil {
		return count, err
	}
	columns := map[string]migrationColumn{}
	for metadata.Next() {
		var name string
		var column migrationColumn
		if err := metadata.Scan(&name, &column.dataType, &column.defaultValue); err != nil {
			metadata.Close()
			return count, err
		}
		columns[name] = column
	}
	err = metadata.Err()
	metadata.Close()
	if err != nil {
		return count, err
	}
	rows, err := source.QueryContext(ctx, "SELECT * FROM "+pgx.Identifier{table}.Sanitize())
	if err != nil {
		return count, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return count, err
	}
	sourceNames := names
	names = make([]string, 0, len(sourceNames))
	sourceIndexes := make([]int, 0, len(sourceNames))
	legacyRepoIndex := -1
	for i, name := range sourceNames {
		if table == "knowledge_items" && name == "repo" {
			legacyRepoIndex = i
			continue
		}
		if table == "projects" && name == "checker_profile_ref" {
			continue
		}
		sourceIndexes = append(sourceIndexes, i)
		names = append(names, name)
	}
	if table == "knowledge_items" && !slices.Contains(names, "source_type") {
		names = append(names, "source_type")
	}
	quoted, placeholders := make([]string, len(names)), make([]string, len(names))
	for i, name := range names {
		if _, ok := columns[name]; !ok {
			return count, fmt.Errorf("target column %s is missing", name)
		}
		quoted[i] = pgx.Identifier{name}.Sanitize()
		placeholders[i] = fmt.Sprintf("$%d", i+1)
	}
	statement := "INSERT INTO " + pgx.Identifier{table}.Sanitize() + " (" + strings.Join(quoted, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ") ON CONFLICT DO NOTHING"
	predicates := make([]string, len(names))
	for i, name := range names {
		operator := " IS NOT DISTINCT FROM "
		if name == "id" || name == "key" {
			operator = " = "
		} else if table == "runs" && name == "last_event_seq" {
			// Local events and cursor repair can advance this derived column after import.
			operator = " >= "
		}
		predicates[i] = quoted[i] + operator + placeholders[i]
	}
	compare := "SELECT EXISTS (SELECT 1 FROM " + pgx.Identifier{table}.Sanitize() + " WHERE " + strings.Join(predicates, " AND ") + ")"
	batch := &pgx.Batch{}
	flush := func() error {
		result := target.SendBatch(ctx, batch)
		conflicts := &pgx.Batch{}
		for _, query := range batch.QueuedQueries {
			tag, err := result.Exec()
			if err != nil {
				_ = result.Close()
				return err
			}
			if tag.RowsAffected() == 0 {
				conflicts.Queue(compare, query.Arguments...)
			}
		}
		if err := result.Close(); err != nil {
			return err
		}
		// A skipped insert succeeds only when the complete source row already exists.
		// This also catches unique-key conflicts with another primary key.
		if conflicts.Len() > 0 {
			checks := target.SendBatch(ctx, conflicts)
			defer checks.Close()
			for range conflicts.QueuedQueries {
				var identical bool
				if err := checks.QueryRow().Scan(&identical); err != nil {
					return err
				}
				if !identical {
					return fmt.Errorf("target contains a conflicting row with different data; migration rolled back")
				}
			}
			if err := checks.Close(); err != nil {
				return err
			}
		}
		batch = &pgx.Batch{}
		return nil
	}
	for rows.Next() {
		sourceValues, destinations := make([]any, len(sourceNames)), make([]any, len(sourceNames))
		for i := range sourceValues {
			destinations[i] = &sourceValues[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return count, err
		}
		values := make([]any, 0, len(names))
		for _, i := range sourceIndexes {
			values = append(values, sourceValues[i])
		}
		if table == "knowledge_items" {
			legacyRepo := ""
			if legacyRepoIndex >= 0 {
				legacyRepo = fmt.Sprint(sourceValues[legacyRepoIndex])
			}
			if !slices.Contains(sourceNames, "source_type") {
				values = append(values, "human")
			}
			for i, value := range values {
				if bytes, ok := value.([]byte); ok {
					values[i] = string(bytes)
				}
			}
			sourceTypeIndex := slices.Index(names, "source_type")
			if values[sourceTypeIndex] == "human" {
				id := fmt.Sprint(values[slices.Index(names, "id")])
				statusIndex := slices.Index(names, "status")
				switch {
				case strings.HasPrefix(id, "rh-know-"):
					values[sourceTypeIndex] = "seed"
				case statusIndex >= 0 && values[statusIndex] == "candidate":
					values[sourceTypeIndex] = "distill"
				}
			}
			for i, name := range names {
				if bytes, ok := values[i].([]byte); ok {
					values[i] = string(bytes)
				}
				if name == "kind" {
					values[i] = string(domain.NormalizeKnowledgeKind(fmt.Sprint(values[i])))
				}
				if name == "tags_json" && legacyRepo != "" {
					// Use PostgreSQL's ordering so retries compare exactly with the schema migration.
					var tags string
					err := target.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(tag ORDER BY tag), '[]'::jsonb)::text FROM (SELECT DISTINCT jsonb_array_elements_text($1::jsonb || jsonb_build_array($2::text)) AS tag) AS tags`, fmt.Sprint(values[i]), legacyRepo).Scan(&tags)
					if err != nil {
						return count, err
					}
					values[i] = tags
				}
			}
		}
		for i, name := range names {
			values[i], err = migrationValue(values[i], columns[name])
			if err != nil {
				return count, fmt.Errorf("row %d column %s: %w", count.source+1, name, err)
			}
		}
		batch.Queue(statement, values...)
		count.source++
		if batch.Len() == 500 {
			if err := flush(); err != nil {
				return count, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return count, err
	}
	if batch.Len() > 0 {
		if err := flush(); err != nil {
			return count, err
		}
	}
	if err := target.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count.target); err != nil {
		return count, err
	}
	if count.target < count.source {
		return count, fmt.Errorf("target row count %d is less than source %d", count.target, count.source)
	}
	return count, nil
}

func migrationValue(value any, column migrationColumn) (any, error) {
	if value == nil {
		return nil, nil
	}
	if bytes, ok := value.([]byte); ok {
		value = string(bytes)
	}
	switch column.dataType {
	case "timestamp with time zone":
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("expected timestamp text, got %T", value)
		}
		if text == "" {
			return nil, nil
		}
		return time.Parse(time.RFC3339Nano, text)
	case "boolean":
		number, ok := value.(int64)
		if !ok || (number != 0 && number != 1) {
			return nil, fmt.Errorf("expected SQLite boolean 0/1, got %v", value)
		}
		return number == 1, nil
	case "jsonb":
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("expected JSON text, got %T", value)
		}
		if text == "" {
			text = "{}"
			if strings.Contains(column.defaultValue, "'[]'") {
				text = "[]"
			}
		}
		if !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("invalid JSON")
		}
		return text, nil
	}
	return value, nil
}
