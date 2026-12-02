package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestMigrateFromSQLite(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	path := filepath.Join(t.TempDir(), "source.db")
	source, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	for _, table := range migrationTables {
		key := "id"
		if table == "app_settings" {
			key = "key"
		}
		if _, err := source.Exec("CREATE TABLE " + table + " (" + key + " TEXT PRIMARY KEY)"); err != nil {
			t.Fatal(err)
		}
	}
	fixtures := []string{
		`DROP TABLE projects; CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT, repo_path TEXT, default_workflow_id TEXT, repos_json TEXT, created_at TEXT, updated_at TEXT); INSERT INTO projects VALUES ('migrate-project', '迁移项目', '/tmp/project', 'default', '[]', '2026-11-30T01:02:03.123456Z', '2026-11-30T01:02:03Z')`,
		`DROP TABLE tasks; CREATE TABLE tasks (id TEXT PRIMARY KEY, project_id TEXT, title TEXT, created_at TEXT, updated_at TEXT, accepted_at TEXT); INSERT INTO tasks VALUES ('migrate-task', 'migrate-project', '迁移任务', '2026-11-30T01:02:03Z', '2026-11-30T01:02:03Z', '')`,
		`DROP TABLE agents; CREATE TABLE agents (id TEXT PRIMARY KEY, name TEXT, built_in INTEGER, extra_args_json TEXT, created_at TEXT, updated_at TEXT); INSERT INTO agents VALUES ('migrate-agent', 'Agent', 1, '', '2026-11-30T01:02:03Z', '2026-11-30T01:02:03Z')`,
		`DROP TABLE knowledge_items; CREATE TABLE knowledge_items (id TEXT PRIMARY KEY, project_id TEXT, kind TEXT, title TEXT, content TEXT, tags_json TEXT, repo TEXT, status TEXT, created_at TEXT, updated_at TEXT); INSERT INTO knowledge_items VALUES ('migrate-knowledge', 'migrate-project', 'lesson', '标题', '正文', '["迁移","迁移"]', 'legacy-repo', 'candidate', '2026-11-30T01:02:03Z', '2026-11-30T01:02:03Z'); INSERT INTO knowledge_items VALUES ('rh-know-imported', 'migrate-project', 'architecture', '种子', '正文', '[]', '', 'active', '2026-11-30T01:02:03Z', '2026-11-30T01:02:03Z')`,
	}
	for _, statement := range fixtures {
		if _, err := source.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		var output bytes.Buffer
		if err := migrateSQLite(ctx, path, store.Pool(), &output); err != nil {
			t.Fatal(err)
		}
		var candidateSource, seedSource string
		if err := store.Pool().QueryRow(ctx, `SELECT source_type FROM knowledge_items WHERE id='migrate-knowledge'`).Scan(&candidateSource); err != nil {
			t.Fatal(err)
		}
		if err := store.Pool().QueryRow(ctx, `SELECT source_type FROM knowledge_items WHERE id='rh-know-imported'`).Scan(&seedSource); err != nil {
			t.Fatal(err)
		}
		if candidateSource != "distill" || seedSource != "seed" {
			t.Fatalf("source types after import: %s, %s", candidateSource, seedSource)
		}
		if got := len(strings.Split(strings.TrimSpace(output.String()), "\n")); got != len(migrationTables)+1 {
			t.Fatalf("expected header plus %d tables, got %d", len(migrationTables), got)
		}
	}
	var created time.Time
	var accepted *time.Time
	var title string
	if err := store.Pool().QueryRow(ctx, `SELECT p.created_at, t.accepted_at, t.title FROM projects p JOIN tasks t ON t.project_id=p.id WHERE p.id='migrate-project'`).Scan(&created, &accepted, &title); err != nil {
		t.Fatal(err)
	}
	if created.UTC().Format(time.RFC3339Nano) != "2026-11-30T01:02:03.123456Z" || accepted != nil || title != "迁移任务" {
		t.Fatalf("timestamp/null/text changed: %v %v %s", created, accepted, title)
	}
	var builtIn bool
	var args, tags string
	if err := store.Pool().QueryRow(ctx, `SELECT built_in, extra_args_json::text FROM agents WHERE id='migrate-agent'`).Scan(&builtIn, &args); err != nil {
		t.Fatal(err)
	}
	if !builtIn || args != "[]" {
		t.Fatalf("boolean/JSON changed: %v %s", builtIn, args)
	}
	if err := store.Pool().QueryRow(ctx, `SELECT tags_json::text, kind FROM knowledge_items WHERE id='migrate-knowledge'`).Scan(&tags, &title); err != nil {
		t.Fatal(err)
	}
	if tags != `["legacy-repo", "迁移"]` || title != "pitfall" {
		t.Fatalf("JSON changed: %s", tags)
	}
	for _, table := range []string{"projects", "tasks", "agents", "knowledge_items"} {
		var count int
		if err := store.Pool().QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s WHERE id LIKE 'migrate-%%'", table)).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("%s imported %d rows after rerun", table, count)
		}
	}
	if _, err := store.Pool().Exec(ctx, `UPDATE projects SET name='target edit' WHERE id='migrate-project'`); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := migrateSQLite(ctx, path, store.Pool(), &output); err == nil || !strings.Contains(err.Error(), "conflicting row") {
		t.Fatalf("expected differing-data conflict, got %v", err)
	}
	var projectName string
	if err := store.Pool().QueryRow(ctx, `SELECT name FROM projects WHERE id='migrate-project'`).Scan(&projectName); err != nil {
		t.Fatal(err)
	}
	if projectName != "target edit" {
		t.Fatalf("target edit overwritten: %s", projectName)
	}

}
