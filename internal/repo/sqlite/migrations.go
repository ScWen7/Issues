package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaV1 = `
CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	repo_path TEXT NOT NULL,
	git_remote TEXT NOT NULL DEFAULT '',
	default_workflow_id TEXT NOT NULL,
	default_model_alias TEXT NOT NULL DEFAULT 'implementer',
	model_aliases_json TEXT NOT NULL DEFAULT '{}',
	checker_profile_ref TEXT NOT NULL DEFAULT '',
	knowledge_dir TEXT NOT NULL DEFAULT '',
	preview_url_template TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS workflow_templates (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	built_in INTEGER NOT NULL DEFAULT 0,
	nodes_json TEXT NOT NULL,
	edges_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects(id),
	title TEXT NOT NULL,
	business_symptom TEXT NOT NULL DEFAULT '',
	agreement_version INTEGER NOT NULL DEFAULT 1,
	agreement_json TEXT NOT NULL DEFAULT '{}',
	status TEXT NOT NULL DEFAULT 'draft',
	external_ref_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	ready_for_accept_at TEXT,
	accepted_at TEXT,
	updated_at TEXT NOT NULL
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
	duration_ms INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_breakpoint_events_task_id ON breakpoint_events(task_id);

CREATE TABLE IF NOT EXISTS runs (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	project_id TEXT NOT NULL REFERENCES projects(id),
	workflow_template_id TEXT NOT NULL,
	template_snapshot_json TEXT NOT NULL,
	workspace_path TEXT NOT NULL,
	worktree_branch TEXT NOT NULL DEFAULT '',
	base_commit TEXT NOT NULL DEFAULT '',
	current_head_commit TEXT NOT NULL DEFAULT '',
	model_overrides_json TEXT NOT NULL DEFAULT '{}',
	status TEXT NOT NULL DEFAULT 'pending',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	completed_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_runs_task_id ON runs(task_id);

CREATE TABLE IF NOT EXISTS node_activations (
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL REFERENCES runs(id),
	node_key TEXT NOT NULL,
	branch_key TEXT NOT NULL DEFAULT 'main',
	workspace_path TEXT NOT NULL DEFAULT '',
	round INTEGER NOT NULL DEFAULT 1,
	status TEXT NOT NULL DEFAULT 'pending',
	triggered_by TEXT NOT NULL DEFAULT 'initial',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_node_activations_run_node ON node_activations(run_id, node_key, branch_key);

CREATE TABLE IF NOT EXISTS node_attempts (
	id TEXT PRIMARY KEY,
	activation_id TEXT NOT NULL REFERENCES node_activations(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	task_id TEXT NOT NULL REFERENCES tasks(id),
	node_key TEXT NOT NULL,
	attempt_number INTEGER NOT NULL DEFAULT 1,
	agreement_version INTEGER NOT NULL DEFAULT 1,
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
	gate_retry_count INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	usage_json TEXT NOT NULL DEFAULT '',
	stale INTEGER NOT NULL DEFAULT 0,
	stale_reason TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	finished_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_node_attempts_run_id ON node_attempts(run_id);
CREATE INDEX IF NOT EXISTS idx_node_attempts_activation_id ON node_attempts(activation_id);

CREATE TABLE IF NOT EXISTS attempt_events (
	id TEXT PRIMARY KEY,
	attempt_id TEXT NOT NULL REFERENCES node_attempts(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	seq INTEGER NOT NULL,
	type TEXT NOT NULL,
	payload_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_attempt_events_attempt_seq ON attempt_events(attempt_id, seq);
CREATE INDEX IF NOT EXISTS idx_attempt_events_run_seq ON attempt_events(run_id, seq);

CREATE TABLE IF NOT EXISTS human_gates (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	node_key TEXT NOT NULL,
	attempt_id TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	questions_json TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL DEFAULT 'pending',
	resolves_agreement INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	resolved_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_human_gates_run_id ON human_gates(run_id);

CREATE TABLE IF NOT EXISTS delivery_receipts (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	attempt_id TEXT NOT NULL DEFAULT '',
	agreement_version INTEGER NOT NULL,
	head_commit TEXT NOT NULL DEFAULT '',
	verifiable_version TEXT NOT NULL DEFAULT '',
	experience_entry TEXT NOT NULL DEFAULT '',
	review_summary TEXT NOT NULL DEFAULT '',
	change_scope_json TEXT NOT NULL DEFAULT '[]',
	checker_results_json TEXT NOT NULL DEFAULT '',
	checker_passed INTEGER NOT NULL DEFAULT 0,
	ac_coverage_json TEXT NOT NULL DEFAULT '[]',
	security_checks_json TEXT NOT NULL DEFAULT '[]',
	found_but_untouched_json TEXT NOT NULL DEFAULT '[]',
	manual_confirm_items_json TEXT NOT NULL DEFAULT '[]',
	stale INTEGER NOT NULL DEFAULT 0,
	stale_reason TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_delivery_receipts_task_id ON delivery_receipts(task_id);

CREATE TABLE IF NOT EXISTS acceptance_decisions (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	delivery_receipt_id TEXT NOT NULL REFERENCES delivery_receipts(id),
	agreement_version INTEGER NOT NULL,
	head_commit TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	target_rework_node TEXT NOT NULL DEFAULT '',
	decided_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_acceptance_decisions_task_id ON acceptance_decisions(task_id);

CREATE TABLE IF NOT EXISTS knowledge_items (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects(id),
	repo TEXT NOT NULL DEFAULT '',
	tags_json TEXT NOT NULL DEFAULT '[]',
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	content TEXT NOT NULL,
	evidence_anchor TEXT NOT NULL DEFAULT '',
	confidence REAL NOT NULL DEFAULT 0.8,
	ttl_days INTEGER NOT NULL DEFAULT 90,
	status TEXT NOT NULL DEFAULT 'active',
	negative_feedback_count INTEGER NOT NULL DEFAULT 0,
	version INTEGER NOT NULL DEFAULT 1,
	expires_at TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_items_project_status ON knowledge_items(project_id, status);

CREATE TABLE IF NOT EXISTS context_receipts (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	run_id TEXT NOT NULL REFERENCES runs(id),
	attempt_id TEXT NOT NULL REFERENCES node_attempts(id),
	node_key TEXT NOT NULL,
	injected_items_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_context_receipts_run_id ON context_receipts(run_id);
`

func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schemaV1); err != nil {
		return fmt.Errorf("apply sqlite schema v1: %w", err)
	}
	// Idempotent additive columns for existing local DB files.
	for _, stmt := range []string{
		"ALTER TABLE node_attempts ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE node_attempts ADD COLUMN usage_json TEXT NOT NULL DEFAULT ''",
	} {
		_, _ = db.ExecContext(ctx, stmt)
	}
	return nil
}
