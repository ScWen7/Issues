package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jackc/pgx/v5"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// Store implements repo.Store using PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
	db   interface {
		Begin(context.Context) (pgx.Tx, error)
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
		Query(context.Context, string, ...any) (pgx.Rows, error)
		QueryRow(context.Context, string, ...any) pgx.Row
		SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
	}
}

// WithTransaction gives related writes a single commit point.
func (s *Store) WithTransaction(ctx context.Context, fn func(repo.Store) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return fn(&Store{db: tx})
	})
}

var _ repo.Store = (*Store)(nil)

// TestDatabaseExtension is installed once per test database before schemas open.
const TestDatabaseExtension = "CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;"

// OpenTestSchema initializes a fresh, private schema on its own pool. Its caller
// installs the shared extension under the migration lock before starting tests.
func OpenTestSchema(ctx context.Context, pool *pgxpool.Pool) (*Store, error) {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Scope even unqualified DROP IF EXISTS to this schema during migration.
		ddl := strings.TrimPrefix(strings.TrimSpace(schema), TestDatabaseExtension)
		if _, err := tx.Exec(ctx, "SELECT set_config('search_path', current_schema(), true);"+ddl); err != nil {
			return err
		}
		store := &Store{db: tx}
		if err := store.seedBuiltInTemplates(ctx); err != nil {
			return err
		}
		return store.seedBuiltInStageSOPs(ctx)
	})
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, db: pool}, nil
}

// TestSchemaDigest returns a deterministic digest of the PostgreSQL DDL so reusable
// integration test schemas automatically rebuild whenever migrations change.
var TestSchemaDigest = sync.OnceValue(func() string {
	sum := sha256.Sum256([]byte(schema))
	return hex.EncodeToString(sum[:])
})

// ResetTestSchema clears all data tables in an already-migrated test schema and
// re-seeds built-in templates and stage SOPs without re-running DDL migrations.
func ResetTestSchema(ctx context.Context, pool *pgxpool.Pool) (*Store, error) {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT tablename FROM pg_tables
			WHERE schemaname = current_schema()
			  AND tablename NOT IN ('pgtest_meta', 'schema_backfills')
			ORDER BY tablename`)
		if err != nil {
			return err
		}
		var tables []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			tables = append(tables, pgx.Identifier{name}.Sanitize())
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if len(tables) > 0 {
			if _, err := tx.Exec(ctx, "TRUNCATE TABLE "+strings.Join(tables, ", ")+" RESTART IDENTITY CASCADE"); err != nil {
				return err
			}
		}
		store := &Store{db: tx}
		if err := store.seedBuiltInTemplates(ctx); err != nil {
			return err
		}
		return store.seedBuiltInStageSOPs(ctx)
	})
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, db: pool}, nil
}

func (s *Store) seedBuiltInTemplates(ctx context.Context) error {
	for _, tpl := range []domain.WorkflowTemplate{
		domain.StandardDeliveryTemplate(),
		domain.TechPlanTemplate(),
		domain.QuickFixTemplate(),
	} {
		existing, err := s.GetWorkflowTemplate(ctx, tpl.ID)
		if errors.Is(err, repo.ErrNotFound) {
			if err := s.UpsertWorkflowTemplate(ctx, tpl); err != nil {
				return fmt.Errorf("seed workflow template %s: %w", tpl.ID, err)
			}
		} else if err != nil {
			return err
		} else if existing.BuiltIn {
			// Sync built-in templates with simplified/mandatory default definitions
			// while never touching user-authored custom SOP templates or frozen Run snapshots.
			_, hasCheck := existing.NodeByKind("check")
			hasCanSkip := false
			if tpl.ID == domain.TemplateIDStandardDelivery {
				for _, n := range existing.Nodes {
					if n.CanSkip {
						hasCanSkip = true
						break
					}
				}
			}
			if hasCheck || hasCanSkip {
				tpl.CreatedAt = existing.CreatedAt
				if err := s.UpsertWorkflowTemplate(ctx, tpl); err != nil {
					return fmt.Errorf("sync built-in workflow template %s: %w", tpl.ID, err)
				}
			}
		}
	}
	return nil
}

// AcquireServeLock holds the database-wide serve lock until the returned session is closed.
func (s *Store) AcquireServeLock(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig)
	if err != nil {
		return nil, err
	}
	var acquired bool
	err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext('agentplatform serve'))").Scan(&acquired)
	if err != nil || !acquired {
		conn.Close(context.Background())
		if err != nil {
			return nil, err
		}
		return nil, errors.New("another agentplatform serve instance is using this database")
	}
	return conn, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s.pool != nil {
		s.pool.Close()
	}
	return nil
}

func mustJSON(v any) string {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice && rv.IsNil() {
		return "[]"
	}
	if rv.Kind() == reflect.Map && rv.IsNil() {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func stageOwnersJSON(owners map[domain.StageKey]string) string {
	if owners == nil {
		return "{}"
	}
	return mustJSON(owners)
}

// --- Projects ---

func (s *Store) CreateProject(ctx context.Context, p domain.Project) error {
	aliases := p.ModelAliases
	if aliases == nil {
		aliases = map[string]domain.ModelSpec{}
	}
	repos := p.Repos
	if repos == nil {
		repos = []domain.ProjectRepo{}
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO projects (
			id, name, description, repo_path, repos_json, git_remote, default_workflow_id,
			default_model_alias, model_aliases_json,
			knowledge_dir, preview_url_template, implement_max_parallel, default_stage_owners_json, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15)`,
		p.ID, p.Name, p.Description, p.RepoPath, mustJSON(repos), p.GitRemote, p.DefaultWorkflowID,
		p.DefaultModelAlias, mustJSON(aliases),
		p.KnowledgeDir, p.PreviewURLTemplate, p.ImplementMaxParallel, stageOwnersJSON(p.DefaultStageOwners), p.CreatedAt, p.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateProject(ctx context.Context, p domain.Project) error {
	aliases := p.ModelAliases
	if aliases == nil {
		aliases = map[string]domain.ModelSpec{}
	}
	repos := p.Repos
	if repos == nil {
		repos = []domain.ProjectRepo{}
	}
	res, err := s.db.Exec(ctx, `
		UPDATE projects SET
			name = $1, description = $2, repo_path = $3, repos_json = $4, git_remote = $5,
			default_workflow_id = $6, default_model_alias = $7, model_aliases_json = $8,
			knowledge_dir = $9, preview_url_template = $10,
			implement_max_parallel = $11, default_stage_owners_json = $12::jsonb, updated_at = $13
		WHERE id = $14`,
		p.Name, p.Description, p.RepoPath, mustJSON(repos), p.GitRemote,
		p.DefaultWorkflowID, p.DefaultModelAlias, mustJSON(aliases),
		p.KnowledgeDir, p.PreviewURLTemplate,
		p.ImplementMaxParallel, stageOwnersJSON(p.DefaultStageOwners), p.UpdatedAt,
		p.ID,
	)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) GetProject(ctx context.Context, id string) (domain.Project, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, name, description, repo_path, repos_json, git_remote, default_workflow_id,
			default_model_alias, model_aliases_json,
			knowledge_dir, preview_url_template, implement_max_parallel, default_stage_owners_json::text, created_at, updated_at
		FROM projects WHERE id = $1`, id)
	return scanProject(row)
}

func (s *Store) ListProjects(ctx context.Context) ([]domain.Project, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, name, description, repo_path, repos_json, git_remote, default_workflow_id,
			default_model_alias, model_aliases_json,
			knowledge_dir, preview_url_template, implement_max_parallel, default_stage_owners_json::text, created_at, updated_at
		FROM projects ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanProject(sc scanner) (domain.Project, error) {
	var p domain.Project
	var reposJSON, aliasesJSON, stageOwnersJSON string
	var createdAt, updatedAt time.Time
	err := sc.Scan(
		&p.ID, &p.Name, &p.Description, &p.RepoPath, &reposJSON, &p.GitRemote, &p.DefaultWorkflowID,
		&p.DefaultModelAlias, &aliasesJSON,
		&p.KnowledgeDir, &p.PreviewURLTemplate, &p.ImplementMaxParallel, &stageOwnersJSON, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, repo.ErrNotFound
	}
	if err != nil {
		return p, err
	}
	if reposJSON != "" && reposJSON != "[]" {
		_ = json.Unmarshal([]byte(reposJSON), &p.Repos)
	}
	if aliasesJSON != "" {
		_ = json.Unmarshal([]byte(aliasesJSON), &p.ModelAliases)
	}
	if stageOwnersJSON != "" && stageOwnersJSON != "{}" && stageOwnersJSON != "null" {
		_ = json.Unmarshal([]byte(stageOwnersJSON), &p.DefaultStageOwners)
	}
	p.CreatedAt = createdAt
	p.UpdatedAt = updatedAt
	return p, nil
}

// --- Workflow Templates ---

func (s *Store) UpsertWorkflowTemplate(ctx context.Context, tpl domain.WorkflowTemplate) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO workflow_templates (id, project_id, kind, name, description, built_in, nodes_json, edges_json, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT(id) DO UPDATE SET
			project_id = excluded.project_id,
			kind = excluded.kind,
			name = excluded.name,
			description = excluded.description,
			built_in = excluded.built_in,
			nodes_json = excluded.nodes_json,
			edges_json = excluded.edges_json,
			updated_at = excluded.updated_at`,
		tpl.ID, tpl.ProjectID, tpl.Kind, tpl.Name, tpl.Description, tpl.BuiltIn,
		mustJSON(tpl.Nodes), mustJSON(tpl.Edges), tpl.CreatedAt, tpl.UpdatedAt,
	)
	return err
}

func (s *Store) GetWorkflowTemplate(ctx context.Context, id string) (domain.WorkflowTemplate, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, project_id, kind, name, description, built_in, nodes_json, edges_json, created_at, updated_at
		FROM workflow_templates WHERE id = $1`, id)
	return scanWorkflowTemplate(row)
}

func (s *Store) ListWorkflowTemplates(ctx context.Context) ([]domain.WorkflowTemplate, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, project_id, kind, name, description, built_in, nodes_json, edges_json, created_at, updated_at
		FROM workflow_templates ORDER BY CASE WHEN project_id != '' THEN 0 ELSE 1 END, built_in DESC, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WorkflowTemplate
	for rows.Next() {
		tpl, err := scanWorkflowTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tpl)
	}
	return out, rows.Err()
}

func (s *Store) DeleteWorkflowTemplate(ctx context.Context, id string) error {
	tpl, err := s.GetWorkflowTemplate(ctx, id)
	if err != nil {
		return err
	}
	if tpl.BuiltIn {
		return fmt.Errorf("cannot delete built-in workflow template %q", id)
	}
	res, err := s.db.Exec(ctx, `DELETE FROM workflow_templates WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func scanWorkflowTemplate(sc scanner) (domain.WorkflowTemplate, error) {
	var tpl domain.WorkflowTemplate
	var builtIn bool
	var nodesJSON, edgesJSON string
	var createdAt, updatedAt time.Time
	err := sc.Scan(&tpl.ID, &tpl.ProjectID, &tpl.Kind, &tpl.Name, &tpl.Description, &builtIn, &nodesJSON, &edgesJSON, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return tpl, repo.ErrNotFound
	}
	if err != nil {
		return tpl, err
	}
	tpl.BuiltIn = builtIn
	_ = json.Unmarshal([]byte(nodesJSON), &tpl.Nodes)
	_ = json.Unmarshal([]byte(edgesJSON), &tpl.Edges)
	tpl.CreatedAt = createdAt
	tpl.UpdatedAt = updatedAt
	return tpl, nil
}

// --- Tasks & Breakpoints ---

func (s *Store) CreateTask(ctx context.Context, t domain.Task) error {
	var extJSON string
	if t.ExternalRef != nil {
		extJSON = mustJSON(t.ExternalRef)
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO tasks (
			id, project_id, title, business_symptom, agreement_version, agreement_json,
			status, external_ref_json, created_at, ready_for_accept_at, accepted_at, updated_at,
			created_by, current_assignee_id, stage_owners_json, handoff_note, first_ready_for_accept_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16, COALESCE($17::timestamptz, $10::timestamptz))`,
		t.ID, t.ProjectID, t.Title, t.BusinessSymptom, t.AgreementVersion, mustJSON(t.Agreement),
		string(t.Status), extJSON, t.CreatedAt,
		t.ReadyForAcceptAt, t.AcceptedAt, t.UpdatedAt,
		t.CreatedBy, t.CurrentAssigneeID, stageOwnersJSON(t.StageOwners), t.HandoffNote, t.FirstReadyForAcceptAt,
	)
	return err
}

func (s *Store) UpdateTask(ctx context.Context, t domain.Task) error {
	var extJSON string
	if t.ExternalRef != nil {
		extJSON = mustJSON(t.ExternalRef)
	}
	res, err := s.db.Exec(ctx, `
		UPDATE tasks SET
			title = $1, business_symptom = $2, agreement_version = $3, agreement_json = $4,
			status = $5, external_ref_json = $6, ready_for_accept_at = $7, accepted_at = $8, updated_at = $9,
			created_by = $10, current_assignee_id = $11, stage_owners_json = $12::jsonb, handoff_note = $13,
			first_ready_for_accept_at = COALESCE(first_ready_for_accept_at, $14, $7)
		WHERE id = $15`,
		t.Title, t.BusinessSymptom, t.AgreementVersion, mustJSON(t.Agreement),
		string(t.Status), extJSON, t.ReadyForAcceptAt, t.AcceptedAt,
		t.UpdatedAt, t.CreatedBy, t.CurrentAssigneeID, stageOwnersJSON(t.StageOwners), t.HandoffNote, t.FirstReadyForAcceptAt, t.ID,
	)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

// UpdateTaskStatus lets a running stage report progress without overwriting a member's handoff.
func (s *Store) UpdateTaskStatus(ctx context.Context, id string, status domain.TaskStatus, updatedAt time.Time) error {
	res, err := s.db.Exec(ctx, `UPDATE tasks SET status = $2, updated_at = $3 WHERE id = $1`, id, status, updatedAt)
	if err == nil && res.RowsAffected() == 0 {
		return repo.ErrNotFound
	}
	return err
}

const selectTask = `SELECT id, project_id, title, business_symptom, agreement_version, agreement_json,
	status, external_ref_json, created_at, ready_for_accept_at, accepted_at, updated_at,
	created_by, current_assignee_id, stage_owners_json, handoff_note, first_ready_for_accept_at FROM tasks`

func (s *Store) GetTask(ctx context.Context, id string) (domain.Task, error) {
	if _, inTx := s.db.(pgx.Tx); inTx {
		return s.GetTaskForUpdate(ctx, id)
	}
	return scanTask(s.db.QueryRow(ctx, selectTask+" WHERE id = $1", id))
}

// GetTaskForUpdate locks the task until the enclosing transaction commits.
func (s *Store) GetTaskForUpdate(ctx context.Context, id string) (domain.Task, error) {
	return scanTask(s.db.QueryRow(ctx, selectTask+" WHERE id = $1 FOR UPDATE", id))
}

func (s *Store) ListTasks(ctx context.Context, projectID string) ([]domain.Task, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.Query(ctx, selectTask+" WHERE project_id = $1 ORDER BY created_at DESC", projectID)
	} else {
		rows, err = s.db.Query(ctx, selectTask+" ORDER BY created_at DESC")
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteTaskCascade removes a task and all foreign-key dependent rows in one transaction,
// clearing promoted_task_id on any linked chat session while preserving git worktrees on disk.
func (s *Store) DeleteTaskCascade(ctx context.Context, id string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `UPDATE chat_sessions SET promoted_task_id = '' WHERE promoted_task_id = $1`, id); err != nil {
		return err
	}
	stmts := []string{
		`DELETE FROM notifications WHERE task_id = $1`,
		`DELETE FROM task_assignment_events WHERE task_id = $1`,
		`DELETE FROM context_receipts WHERE task_id = $1`,
		`DELETE FROM attempt_events WHERE run_id IN (SELECT id FROM runs WHERE task_id = $1)`,
		`DELETE FROM acceptance_decisions WHERE task_id = $1`,
		`DELETE FROM delivery_receipts WHERE task_id = $1`,
		`DELETE FROM human_gates WHERE task_id = $1`,
		`DELETE FROM node_attempts WHERE task_id = $1`,
		`DELETE FROM stage_plan_nodes WHERE run_id IN (SELECT id FROM runs WHERE task_id = $1)`,
		`DELETE FROM node_activations WHERE run_id IN (SELECT id FROM runs WHERE task_id = $1)`,
		`DELETE FROM breakpoint_events WHERE task_id = $1`,
		`DELETE FROM runs WHERE task_id = $1`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt, id); err != nil {
			return err
		}
	}
	res, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return tx.Commit(ctx)
}

// ListLatestRunsByProject returns a map[taskID]Run containing the newest Run for each task in a single query.
func (s *Store) ListLatestRunsByProject(ctx context.Context, projectID string) (map[string]domain.Run, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.Query(ctx, `
			SELECT DISTINCT ON (task_id) id, task_id, project_id, workflow_template_id, template_snapshot_json, flow_snapshot_json,
				workspace_mode, workspace_path, repo_workspaces_json, worktree_branch, base_commit, current_head_commit,
				model_overrides_json, human_takeover_json::text, status, created_at, updated_at, completed_at, runner_id, last_event_seq
			FROM runs WHERE project_id = $1 ORDER BY task_id, created_at DESC, id DESC`, projectID)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT DISTINCT ON (task_id) id, task_id, project_id, workflow_template_id, template_snapshot_json, flow_snapshot_json,
				workspace_mode, workspace_path, repo_workspaces_json, worktree_branch, base_commit, current_head_commit,
				model_overrides_json, human_takeover_json::text, status, created_at, updated_at, completed_at, runner_id, last_event_seq
			FROM runs ORDER BY task_id, created_at DESC, id DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]domain.Run)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out[r.TaskID] = r
	}
	return out, rows.Err()
}

func scanTask(sc scanner) (domain.Task, error) {
	var t domain.Task
	var status, agreementJSON, extJSON string
	var createdAt, updatedAt time.Time
	var readyAt, acceptedAt *time.Time
	err := sc.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.BusinessSymptom, &t.AgreementVersion, &agreementJSON,
		&status, &extJSON, &createdAt, &readyAt, &acceptedAt, &updatedAt,
		&t.CreatedBy, &t.CurrentAssigneeID, &t.StageOwners, &t.HandoffNote, &t.FirstReadyForAcceptAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, repo.ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.Status = domain.TaskStatus(status)
	if agreementJSON != "" {
		_ = json.Unmarshal([]byte(agreementJSON), &t.Agreement)
	}
	if extJSON != "" {
		var ext domain.ExternalRef
		if err := json.Unmarshal([]byte(extJSON), &ext); err == nil {
			t.ExternalRef = &ext
		}
	}
	t.CreatedAt = createdAt
	t.ReadyForAcceptAt = readyAt
	t.AcceptedAt = acceptedAt
	t.UpdatedAt = updatedAt
	return t, nil
}

func (s *Store) AppendBreakpointEvent(ctx context.Context, ev domain.BreakpointEvent) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO breakpoint_events (id, task_id, run_id, node_key, kind, summary, detail, duration_ms, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		ev.ID, ev.TaskID, ev.RunID, ev.NodeKey, string(ev.Kind), ev.Summary, ev.Detail, ev.DurationMS, ev.CreatedAt,
	)
	return err
}

func (s *Store) ListBreakpointEvents(ctx context.Context, taskID string) ([]domain.BreakpointEvent, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, task_id, run_id, node_key, kind, summary, detail, duration_ms, created_at
		FROM breakpoint_events WHERE task_id = $1 ORDER BY created_at ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.BreakpointEvent
	for rows.Next() {
		var ev domain.BreakpointEvent
		var kind string
		var createdAt time.Time
		if err := rows.Scan(&ev.ID, &ev.TaskID, &ev.RunID, &ev.NodeKey, &kind, &ev.Summary, &ev.Detail, &ev.DurationMS, &createdAt); err != nil {
			return nil, err
		}
		ev.Kind = domain.BreakpointKind(kind)
		ev.CreatedAt = createdAt
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRow(ctx, `SELECT value_json FROM app_settings WHERE key = $1`, key).Scan(&val)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", repo.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return val, nil
}

func (s *Store) SetSetting(ctx context.Context, key, valueJSON string) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO app_settings (key, value_json, updated_at)
		VALUES ($1, $2, $3)
		ON CONFLICT(key) DO UPDATE SET
			value_json = excluded.value_json,
			updated_at = excluded.updated_at`,
		key, valueJSON, time.Now().UTC(),
	)
	return err
}
