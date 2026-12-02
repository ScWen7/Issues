package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const DefaultDSN = "postgres://localhost:5432/agentplatform?sslmode=disable"

const schema = `
CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

CREATE TABLE IF NOT EXISTS projects (
	implement_max_parallel BIGINT NOT NULL DEFAULT 1,
	repos_json JSONB NOT NULL DEFAULT '[]',
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	repo_path TEXT NOT NULL,
	git_remote TEXT NOT NULL DEFAULT '',
	default_workflow_id TEXT NOT NULL,
	default_model_alias TEXT NOT NULL DEFAULT 'implementer',
	model_aliases_json JSONB NOT NULL DEFAULT '{}',
	knowledge_dir TEXT NOT NULL DEFAULT '',
	preview_url_template TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS workflow_templates (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	built_in BOOLEAN NOT NULL DEFAULT FALSE,
	nodes_json JSONB NOT NULL,
	edges_json JSONB NOT NULL,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects(id),
	title TEXT NOT NULL,
	business_symptom TEXT NOT NULL DEFAULT '',
	agreement_version BIGINT NOT NULL DEFAULT 1,
	agreement_json JSONB NOT NULL DEFAULT '{}',
	status TEXT NOT NULL DEFAULT 'draft',
	external_ref_json TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL,
	ready_for_accept_at TIMESTAMPTZ,
	accepted_at TIMESTAMPTZ,
	updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tasks_project_id ON tasks(project_id);

CREATE TABLE IF NOT EXISTS breakpoint_events (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL DEFAULT '',
	node_key TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	summary TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	duration_ms BIGINT NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_breakpoint_events_task_id ON breakpoint_events(task_id);

CREATE TABLE IF NOT EXISTS runs (
	runner_id TEXT NOT NULL DEFAULT '',
	repo_workspaces_json JSONB NOT NULL DEFAULT '{}',
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	project_id TEXT NOT NULL REFERENCES projects(id),
	workflow_template_id TEXT NOT NULL,
	template_snapshot_json JSONB NOT NULL,
	flow_snapshot_json TEXT NOT NULL DEFAULT '',
	workspace_path TEXT NOT NULL,
	worktree_branch TEXT NOT NULL DEFAULT '',
	base_commit TEXT NOT NULL DEFAULT '',
	current_head_commit TEXT NOT NULL DEFAULT '',
	model_overrides_json JSONB NOT NULL DEFAULT '{}',
	status TEXT NOT NULL DEFAULT 'pending',
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	completed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_runs_project_created ON runs(project_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_runs_task_id ON runs(task_id);

CREATE TABLE IF NOT EXISTS node_activations (
	harness_snapshot_json TEXT NOT NULL DEFAULT '',
	sub_sops_snapshot_json TEXT NOT NULL DEFAULT '',
	execution_plan_json TEXT NOT NULL DEFAULT '',
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL REFERENCES runs(id),
	node_key TEXT NOT NULL,
	stage_key TEXT NOT NULL DEFAULT '',
	sop_snapshot_json TEXT NOT NULL DEFAULT '',
	branch_key TEXT NOT NULL DEFAULT 'main',
	workspace_path TEXT NOT NULL DEFAULT '',
	round BIGINT NOT NULL DEFAULT 1,
	status TEXT NOT NULL DEFAULT 'pending',
	triggered_by TEXT NOT NULL DEFAULT 'initial',
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_node_activations_run_node ON node_activations(run_id, node_key, branch_key);

CREATE TABLE IF NOT EXISTS node_attempts (
	plan_node_id TEXT NOT NULL DEFAULT '',
	id TEXT PRIMARY KEY,
	activation_id TEXT NOT NULL REFERENCES node_activations(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	task_id TEXT NOT NULL REFERENCES tasks(id),
	node_key TEXT NOT NULL,
	stage_key TEXT NOT NULL DEFAULT '',
	step_key TEXT NOT NULL DEFAULT '',
	step_kind TEXT NOT NULL DEFAULT '',
	attempt_number BIGINT NOT NULL DEFAULT 1,
	agreement_version BIGINT NOT NULL DEFAULT 1,
	head_commit TEXT NOT NULL DEFAULT '',
	model_alias TEXT NOT NULL DEFAULT '',
	resolved_provider TEXT NOT NULL DEFAULT '',
	resolved_model TEXT NOT NULL DEFAULT '',
	prompt_override TEXT NOT NULL DEFAULT '',
	input_override_json TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	gate_tool TEXT NOT NULL DEFAULT '',
	gate_verdict TEXT NOT NULL DEFAULT '',
	gate_payload_json TEXT NOT NULL DEFAULT '',
	artifacts_json TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	gate_retry_count BIGINT NOT NULL DEFAULT 0,
	duration_ms BIGINT NOT NULL DEFAULT 0,
	usage_json TEXT NOT NULL DEFAULT '',
	stale BOOLEAN NOT NULL DEFAULT FALSE,
	stale_reason TEXT NOT NULL DEFAULT '',
	started_at TIMESTAMPTZ NOT NULL,
	finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_node_attempts_run_id ON node_attempts(run_id);
CREATE INDEX IF NOT EXISTS idx_node_attempts_activation_id ON node_attempts(activation_id);

CREATE TABLE IF NOT EXISTS attempt_events (
	id TEXT PRIMARY KEY,
	attempt_id TEXT NOT NULL REFERENCES node_attempts(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	seq BIGINT NOT NULL,
	type TEXT NOT NULL,
	payload_json JSONB NOT NULL DEFAULT '{}',
	created_at TIMESTAMPTZ NOT NULL
);
ALTER TABLE attempt_events ALTER COLUMN attempt_id DROP NOT NULL;
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='runs' AND column_name='last_event_seq') THEN
  ALTER TABLE runs ADD COLUMN last_event_seq BIGINT NOT NULL DEFAULT 0;
  UPDATE runs r SET last_event_seq=e.seq FROM (SELECT run_id, MAX(seq) AS seq FROM attempt_events GROUP BY run_id) e WHERE e.run_id=r.id;
 END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_attempt_events_attempt_seq ON attempt_events(attempt_id, seq);
CREATE INDEX IF NOT EXISTS idx_attempt_events_run_seq ON attempt_events(run_id, seq);
CREATE INDEX IF NOT EXISTS idx_attempt_events_run_position ON attempt_events(run_id, created_at, seq, id);

CREATE TABLE IF NOT EXISTS human_gates (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	node_key TEXT NOT NULL,
	attempt_id TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	questions_json JSONB NOT NULL DEFAULT '[]',
	status TEXT NOT NULL DEFAULT 'pending',
	resolves_agreement BOOLEAN NOT NULL DEFAULT FALSE,
	created_at TIMESTAMPTZ NOT NULL,
	resolved_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_human_gates_run_id ON human_gates(run_id);

CREATE TABLE IF NOT EXISTS delivery_receipts (
	repo_snapshots_json JSONB NOT NULL DEFAULT '{}',
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	attempt_id TEXT NOT NULL DEFAULT '',
	agreement_version BIGINT NOT NULL,
	head_commit TEXT NOT NULL DEFAULT '',
	verifiable_version TEXT NOT NULL DEFAULT '',
	experience_entry TEXT NOT NULL DEFAULT '',
	review_summary TEXT NOT NULL DEFAULT '',
	change_scope_json JSONB NOT NULL DEFAULT '[]',
	checker_results_json TEXT NOT NULL DEFAULT '',
	checker_passed BOOLEAN NOT NULL DEFAULT FALSE,
	ac_coverage_json JSONB NOT NULL DEFAULT '[]',
	security_checks_json JSONB NOT NULL DEFAULT '[]',
	found_but_untouched_json JSONB NOT NULL DEFAULT '[]',
	manual_confirm_items_json JSONB NOT NULL DEFAULT '[]',
	waived_reviews_json JSONB NOT NULL DEFAULT '[]',
	stale BOOLEAN NOT NULL DEFAULT FALSE,
	stale_reason TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_delivery_receipts_task_id ON delivery_receipts(task_id);

CREATE TABLE IF NOT EXISTS acceptance_decisions (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	delivery_receipt_id TEXT NOT NULL REFERENCES delivery_receipts(id),
	agreement_version BIGINT NOT NULL,
	head_commit TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	target_rework_node TEXT NOT NULL DEFAULT '',
	decided_by TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_acceptance_decisions_task_id ON acceptance_decisions(task_id);

CREATE TABLE IF NOT EXISTS knowledge_items (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	tags_json JSONB NOT NULL DEFAULT '[]',
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	content TEXT NOT NULL,
	evidence_anchor TEXT NOT NULL DEFAULT '',
	confidence DOUBLE PRECISION NOT NULL DEFAULT 0.8,
	ttl_days BIGINT NOT NULL DEFAULT 90,
	status TEXT NOT NULL DEFAULT 'active',
	negative_feedback_count BIGINT NOT NULL DEFAULT 0,
	version BIGINT NOT NULL DEFAULT 1,
	expires_at TIMESTAMPTZ,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_items_project_status ON knowledge_items(project_id, status);

CREATE TABLE IF NOT EXISTS context_receipts (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	attempt_id TEXT NOT NULL REFERENCES node_attempts(id),
	node_key TEXT NOT NULL,
	injected_items_json JSONB NOT NULL DEFAULT '[]',
	created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_context_receipts_run_id ON context_receipts(run_id);

CREATE TABLE IF NOT EXISTS chat_sessions (
	agent_id TEXT NOT NULL DEFAULT '',
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects(id),
	title TEXT NOT NULL,
	pinned BOOLEAN NOT NULL DEFAULT FALSE,
	model_alias TEXT NOT NULL DEFAULT 'fast',
	cli_provider TEXT NOT NULL DEFAULT '',
	cli_session_id TEXT NOT NULL DEFAULT '',
	promoted_task_id TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_sessions_project_id ON chat_sessions(project_id, updated_at);

CREATE TABLE IF NOT EXISTS chat_messages (
	id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	steps_json JSONB NOT NULL DEFAULT '[]',
	usage_json TEXT NOT NULL DEFAULT '',
	model_alias TEXT NOT NULL DEFAULT '',
	provider TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'completed',
	error_message TEXT NOT NULL DEFAULT '',
	duration_ms BIGINT NOT NULL DEFAULT 0,
	version BIGINT NOT NULL DEFAULT 1,
	created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_messages_session_id ON chat_messages(session_id, created_at);
CREATE TABLE IF NOT EXISTS agents (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT '',
	model_alias TEXT NOT NULL DEFAULT '',
	provider TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	thinking_level TEXT NOT NULL DEFAULT '',
	system_prompt TEXT NOT NULL DEFAULT '',
	sandbox_mode TEXT NOT NULL DEFAULT 'read-only',
	allow_platform_tools BOOLEAN NOT NULL DEFAULT FALSE,
	extra_args_json JSONB NOT NULL DEFAULT '[]',
	built_in BOOLEAN NOT NULL DEFAULT FALSE,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agents_project_id ON agents(project_id);

CREATE TABLE IF NOT EXISTS stage_sops (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	stage_key TEXT NOT NULL,
	sop_key TEXT NOT NULL DEFAULT 'default',
	when_to_use TEXT NOT NULL DEFAULT '',
	target_repo TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	built_in BOOLEAN NOT NULL DEFAULT FALSE,
	steps_json JSONB NOT NULL DEFAULT '[]',
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	UNIQUE(project_id, stage_key, sop_key)
);
CREATE INDEX IF NOT EXISTS idx_stage_sops_project ON stage_sops(project_id);

CREATE TABLE IF NOT EXISTS stage_plan_nodes (
	id TEXT PRIMARY KEY,
	activation_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	stage_key TEXT NOT NULL DEFAULT 'implement',
	node_key TEXT NOT NULL,
	parent_node_key TEXT NOT NULL DEFAULT '',
	item_index BIGINT NOT NULL DEFAULT 0,
	item_key TEXT NOT NULL DEFAULT '',
	item_payload_json TEXT NOT NULL DEFAULT '',
	spec_json JSONB NOT NULL DEFAULT '{}',
	batch_index BIGINT NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	pass_count BIGINT NOT NULL DEFAULT 0,
	pass_history_json JSONB NOT NULL DEFAULT '[]',
	output_json TEXT NOT NULL DEFAULT '',
	human_signal_json TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	started_at TIMESTAMPTZ,
	finished_at TIMESTAMPTZ,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	UNIQUE(activation_id, node_key)
);
CREATE INDEX IF NOT EXISTS idx_stage_plan_nodes_activation ON stage_plan_nodes(activation_id, batch_index);
CREATE INDEX IF NOT EXISTS idx_stage_plan_nodes_run ON stage_plan_nodes(run_id, created_at);

CREATE TABLE IF NOT EXISTS app_settings (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL DEFAULT '{}',
	updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS harness_assets (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	slug TEXT NOT NULL,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	draft_bundle_json JSONB NOT NULL DEFAULT '{"files":[]}',
	draft_sha256 TEXT NOT NULL DEFAULT '',
	published_version_id TEXT NOT NULL DEFAULT '',
	published_version_no BIGINT NOT NULL DEFAULT 0,
	published_sha256 TEXT NOT NULL DEFAULT '',
	archived_at TIMESTAMPTZ,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	UNIQUE(project_id, kind, slug)
);
CREATE INDEX IF NOT EXISTS idx_harness_assets_scope ON harness_assets(project_id, kind, archived_at);

CREATE TABLE IF NOT EXISTS harness_versions (
	id TEXT PRIMARY KEY,
	asset_id TEXT NOT NULL REFERENCES harness_assets(id),
	version_no BIGINT NOT NULL,
	content_sha256 TEXT NOT NULL,
	bundle_json JSONB NOT NULL,
	release_note TEXT NOT NULL DEFAULT '',
	published_at TIMESTAMPTZ NOT NULL,
	UNIQUE(asset_id, version_no)
);
CREATE INDEX IF NOT EXISTS idx_harness_versions_asset ON harness_versions(asset_id, version_no DESC);

CREATE TABLE IF NOT EXISTS harness_bindings (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	asset_id TEXT NOT NULL REFERENCES harness_assets(id),
	repo_key TEXT NOT NULL DEFAULT '',
	stage_key TEXT NOT NULL DEFAULT '',
	sop_key TEXT NOT NULL DEFAULT '',
	step_key TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT 'default',
	replaces_asset_id TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_harness_bindings_project ON harness_bindings(project_id, asset_id);

CREATE INDEX IF NOT EXISTS idx_node_attempts_plan_node ON node_attempts(activation_id, plan_node_id);
ALTER TABLE knowledge_items ADD COLUMN IF NOT EXISTS source_type TEXT NOT NULL DEFAULT 'human';
ALTER TABLE knowledge_items ADD COLUMN IF NOT EXISTS source_task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_items ADD COLUMN IF NOT EXISTS source_run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_items ADD COLUMN IF NOT EXISTS promoted_rule_asset_id TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_items ADD COLUMN IF NOT EXISTS flag_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_items ADD COLUMN IF NOT EXISTS reviewed_at TIMESTAMPTZ;
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'knowledge_items' AND column_name = 'repo') THEN
  UPDATE knowledge_items SET tags_json = (
   SELECT COALESCE(jsonb_agg(tag ORDER BY tag), '[]'::jsonb)
   FROM (SELECT DISTINCT jsonb_array_elements_text(COALESCE(tags_json, '[]'::jsonb) || jsonb_build_array(repo)) AS tag) AS tags
  ) WHERE repo <> '';
  ALTER TABLE knowledge_items DROP COLUMN repo;
 END IF;
END $$;
CREATE TABLE IF NOT EXISTS schema_backfills (name TEXT PRIMARY KEY);
DO $$ DECLARE attempt RECORD; artifacts JSONB; BEGIN
 INSERT INTO schema_backfills VALUES ('knowledge_provenance_v1') ON CONFLICT DO NOTHING;
 IF NOT FOUND THEN RETURN; END IF;
UPDATE knowledge_items SET kind = CASE kind
 WHEN 'architecture' THEN 'technical'
 WHEN 'plan_template' THEN 'reference' WHEN 'prd_template' THEN 'reference' WHEN 'runbook' THEN 'reference'
 WHEN 'redline_candidate' THEN 'convention' WHEN 'lesson' THEN 'pitfall' ELSE kind END
 WHERE kind IN ('architecture','plan_template','prd_template','runbook','redline_candidate','lesson');
UPDATE knowledge_items SET source_type = 'seed' WHERE id LIKE 'rh-know-%' AND source_type = 'human';
UPDATE knowledge_items SET source_type = 'distill' WHERE status = 'candidate' AND source_type = 'human';
 FOR attempt IN SELECT task_id, run_id, artifacts_json FROM node_attempts
  WHERE node_key = 'distill' AND status = 'succeeded' AND artifacts_json LIKE '%"candidateIds"%'
  ORDER BY started_at DESC, id DESC
 LOOP
  BEGIN
   artifacts := attempt.artifacts_json::jsonb;
  EXCEPTION WHEN invalid_text_representation THEN
   CONTINUE;
  END;
  IF jsonb_typeof(artifacts) = 'object' AND jsonb_typeof(artifacts->'candidateIds') = 'array' THEN
   UPDATE knowledge_items SET
    source_task_id = CASE WHEN source_task_id = '' THEN attempt.task_id ELSE source_task_id END,
    source_run_id = CASE WHEN source_run_id = '' THEN attempt.run_id ELSE source_run_id END,
    source_type = 'distill'
   WHERE id IN (SELECT value #>> '{}' FROM jsonb_array_elements(artifacts->'candidateIds') WHERE jsonb_typeof(value) = 'string')
    AND (source_task_id = '' OR source_run_id = '' OR source_type <> 'distill');
  END IF;
 END LOOP;
END $$;

ALTER TABLE context_receipts ADD COLUMN IF NOT EXISTS searched_queries_json JSONB NOT NULL DEFAULT '[]';
ALTER TABLE context_receipts ADD COLUMN IF NOT EXISTS read_items_json JSONB NOT NULL DEFAULT '[]';
ALTER TABLE context_receipts ADD COLUMN IF NOT EXISTS flagged_items_json JSONB NOT NULL DEFAULT '[]';
CREATE TABLE IF NOT EXISTS knowledge_access_logs (
 id TEXT PRIMARY KEY,
 project_id TEXT NOT NULL DEFAULT '', task_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '',
 attempt_id TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '', node_key TEXT NOT NULL DEFAULT '',
 actor TEXT NOT NULL, action TEXT NOT NULL, query TEXT NOT NULL DEFAULT '', knowledge_item_id TEXT NOT NULL DEFAULT '',
 knowledge_version BIGINT NOT NULL DEFAULT 0, hit_count BIGINT NOT NULL DEFAULT 0,
 reason TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_access_created ON knowledge_access_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_knowledge_access_item ON knowledge_access_logs(knowledge_item_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_knowledge_access_run ON knowledge_access_logs(run_id, created_at ASC);
ALTER TABLE runs ADD COLUMN IF NOT EXISTS human_takeover_json JSONB NOT NULL DEFAULT 'null';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS runner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN IF NOT EXISTS workspace_mode TEXT NOT NULL DEFAULT '';

ALTER TABLE projects ADD COLUMN IF NOT EXISTS default_stage_owners_json JSONB NOT NULL DEFAULT '{}';
ALTER TABLE human_gates ADD COLUMN IF NOT EXISTS resolved_by TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS current_assignee_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS stage_owners_json JSONB NOT NULL DEFAULT '{}';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS handoff_note TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS users (
 id TEXT PRIMARY KEY,
 username TEXT NOT NULL UNIQUE,
 display_name TEXT NOT NULL DEFAULT '',
 email TEXT NOT NULL DEFAULT '',
 role TEXT NOT NULL DEFAULT 'member',
 title TEXT NOT NULL DEFAULT '',
 disabled BOOLEAN NOT NULL DEFAULT FALSE,
 password_hash TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS user_runner_tokens (
 token_sha256 TEXT PRIMARY KEY,
 token_prefix TEXT NOT NULL,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 label TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL,
 revoked_at TIMESTAMPTZ,
 UNIQUE (user_id, token_prefix)
);

CREATE TABLE IF NOT EXISTS user_sessions (
 token_hash TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 expires_at TIMESTAMPTZ NOT NULL,
 created_at TIMESTAMPTZ NOT NULL,
 last_seen_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_user_sessions_expires ON user_sessions(expires_at);

CREATE TABLE IF NOT EXISTS task_assignment_events (
 id TEXT PRIMARY KEY,
 task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 project_id TEXT NOT NULL DEFAULT '',
 stage_key TEXT NOT NULL DEFAULT '',
 from_assignee_id TEXT NOT NULL DEFAULT '',
 to_assignee_id TEXT NOT NULL DEFAULT '',
 assigned_by_id TEXT NOT NULL DEFAULT '',
 reason TEXT NOT NULL DEFAULT 'manual',
 note TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_assignment_events_task ON task_assignment_events(task_id, created_at DESC);

-- Preserve the earliest recorded handoff for tasks that went through rework.
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='tasks' AND column_name='first_ready_for_accept_at') THEN
  ALTER TABLE tasks ADD COLUMN first_ready_for_accept_at TIMESTAMPTZ;
  UPDATE tasks t SET first_ready_for_accept_at = LEAST(t.ready_for_accept_at, e.first_handoff)
   FROM (SELECT task_id, MIN(created_at) AS first_handoff FROM task_assignment_events WHERE reason='ready_for_accept' GROUP BY task_id) e
   WHERE e.task_id=t.id;
  UPDATE tasks SET first_ready_for_accept_at=ready_for_accept_at
   WHERE first_ready_for_accept_at IS NULL AND ready_for_accept_at IS NOT NULL;
 END IF;
END $$;

CREATE TABLE IF NOT EXISTS notifications (
 id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 task_id TEXT NOT NULL DEFAULT '',
 project_id TEXT NOT NULL DEFAULT '',
 kind TEXT NOT NULL,
 title TEXT NOT NULL,
 body TEXT NOT NULL DEFAULT '',
 actor_id TEXT NOT NULL DEFAULT '',
 read_at TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notifications_user_created ON notifications(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_notifications_user_unread ON notifications(user_id) WHERE read_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_knowledge_items_trgm ON knowledge_items USING gin ((title || ' ' || content) public.gin_trgm_ops);
ALTER TABLE stage_plan_nodes ADD COLUMN IF NOT EXISTS source_plan_node_id TEXT NOT NULL DEFAULT '';
ALTER TABLE acceptance_decisions ADD COLUMN IF NOT EXISTS decided_by_user_id TEXT NOT NULL DEFAULT '';
ALTER TABLE acceptance_decisions ADD COLUMN IF NOT EXISTS confirmed_ac_ids_json JSONB NOT NULL DEFAULT '[]';
ALTER TABLE acceptance_decisions ADD COLUMN IF NOT EXISTS confirmed_manual_items_json JSONB NOT NULL DEFAULT '[]';

ALTER TABLE projects DROP COLUMN IF EXISTS checker_profile_ref;
DROP TABLE IF EXISTS harness_sync_files;
`

// ConnectDatabase opens the target, creating it through the maintenance database on first use.
func ConnectDatabase(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL DSN")
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	err = pool.Ping(ctx)
	if err == nil {
		return pool, nil
	}
	pool.Close()
	var e *pgconn.PgError
	if !errors.As(err, &e) || e.Code != "3D000" {
		return nil, err
	}
	maintenance := cfg.ConnConfig.Copy()
	maintenance.Database = "postgres"
	conn, err := pgx.ConnectConfig(ctx, maintenance)
	if err != nil {
		return nil, fmt.Errorf("connect to maintenance database: %w", err)
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{cfg.ConnConfig.Database}.Sanitize())
	if err != nil && !(errors.As(err, &e) && (e.Code == "42P04" || (e.Code == "23505" && e.ConstraintName == "pg_database_datname_index"))) {
		return nil, fmt.Errorf("create database: %w", err)
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

func OpenUnseeded(ctx context.Context, dsn string) (*Store, error) {
	db, err := ConnectDatabase(ctx, dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{pool: db, db: db}
	if err := s.Migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) Migrate(ctx context.Context) error {
	// Multiple test binaries (or CLI processes) can install the same extension concurrently.
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('agentplatform schema'))"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SELECT set_config('search_path', quote_ident(current_schema()), true);"+schema)
		return err
	})
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	s, err := OpenUnseeded(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err = s.seedBuiltInTemplates(ctx); err == nil {
		err = s.seedBuiltInStageSOPs(ctx)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
