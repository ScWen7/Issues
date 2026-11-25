package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// Store implements repo.Store using pure-Go SQLite with WAL mode enabled.
type Store struct {
	db *sql.DB
}

var _ repo.Store = (*Store)(nil)

// Open initializes a SQLite store at dbPath (or ":memory:" for tests),
// runs schema migrations, and seeds built-in workflow templates.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if dbPath != ":memory:" && dbPath != "" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create sqlite parent dir: %w", err)
		}
	}
	dsn := dbPath
	if dbPath == "" {
		dsn = ":memory:"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	// SQLite handles concurrent readers best with a single writer pool when in-memory,
	// or WAL + busy_timeout on disk.
	if dsn == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	}
	if dsn != ":memory:" {
		pragmas = append(pragmas, "PRAGMA journal_mode = WAL;")
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}

	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	s := &Store{db: db}
	if err := s.seedBuiltInTemplates(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) seedBuiltInTemplates(ctx context.Context) error {
	for _, tpl := range []domain.WorkflowTemplate{
		domain.StandardDeliveryTemplate(),
		domain.TechPlanTemplate(),
		domain.QuickFixTemplate(),
	} {
		_, err := s.GetWorkflowTemplate(ctx, tpl.ID)
		if errors.Is(err, repo.ErrNotFound) {
			if err := s.UpsertWorkflowTemplate(ctx, tpl); err != nil {
				return fmt.Errorf("seed workflow template %s: %w", tpl.ID, err)
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func formatNullTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(*t), Valid: true}
}

func parseTime(raw string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, _ = time.Parse(time.RFC3339, raw)
	}
	return t
}

func parseNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- Projects ---

func (s *Store) CreateProject(ctx context.Context, p domain.Project) error {
	aliases := p.ModelAliases
	if aliases == nil {
		aliases = map[string]domain.ModelSpec{}
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO projects (
			id, name, description, repo_path, git_remote, default_workflow_id,
			default_model_alias, model_aliases_json, checker_profile_ref,
			knowledge_dir, preview_url_template, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Description, p.RepoPath, p.GitRemote, p.DefaultWorkflowID,
		p.DefaultModelAlias, mustJSON(aliases), p.CheckerProfileRef,
		p.KnowledgeDir, p.PreviewURLTemplate, formatTime(p.CreatedAt), formatTime(p.UpdatedAt),
	)
	return err
}

func (s *Store) UpdateProject(ctx context.Context, p domain.Project) error {
	aliases := p.ModelAliases
	if aliases == nil {
		aliases = map[string]domain.ModelSpec{}
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE projects SET
			name = ?, description = ?, repo_path = ?, git_remote = ?,
			default_workflow_id = ?, default_model_alias = ?, model_aliases_json = ?,
			checker_profile_ref = ?, knowledge_dir = ?, preview_url_template = ?, updated_at = ?
		WHERE id = ?`,
		p.Name, p.Description, p.RepoPath, p.GitRemote,
		p.DefaultWorkflowID, p.DefaultModelAlias, mustJSON(aliases),
		p.CheckerProfileRef, p.KnowledgeDir, p.PreviewURLTemplate, formatTime(p.UpdatedAt),
		p.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) GetProject(ctx context.Context, id string) (domain.Project, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, repo_path, git_remote, default_workflow_id,
			default_model_alias, model_aliases_json, checker_profile_ref,
			knowledge_dir, preview_url_template, created_at, updated_at
		FROM projects WHERE id = ?`, id)
	return scanProject(row)
}

func (s *Store) ListProjects(ctx context.Context) ([]domain.Project, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, repo_path, git_remote, default_workflow_id,
			default_model_alias, model_aliases_json, checker_profile_ref,
			knowledge_dir, preview_url_template, created_at, updated_at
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
	var aliasesJSON, createdAt, updatedAt string
	err := sc.Scan(
		&p.ID, &p.Name, &p.Description, &p.RepoPath, &p.GitRemote, &p.DefaultWorkflowID,
		&p.DefaultModelAlias, &aliasesJSON, &p.CheckerProfileRef,
		&p.KnowledgeDir, &p.PreviewURLTemplate, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return p, repo.ErrNotFound
	}
	if err != nil {
		return p, err
	}
	if aliasesJSON != "" {
		_ = json.Unmarshal([]byte(aliasesJSON), &p.ModelAliases)
	}
	p.CreatedAt = parseTime(createdAt)
	p.UpdatedAt = parseTime(updatedAt)
	return p, nil
}

// --- Workflow Templates ---

func (s *Store) UpsertWorkflowTemplate(ctx context.Context, tpl domain.WorkflowTemplate) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workflow_templates (id, name, description, built_in, nodes_json, edges_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			built_in = excluded.built_in,
			nodes_json = excluded.nodes_json,
			edges_json = excluded.edges_json,
			updated_at = excluded.updated_at`,
		tpl.ID, tpl.Name, tpl.Description, boolToInt(tpl.BuiltIn),
		mustJSON(tpl.Nodes), mustJSON(tpl.Edges), formatTime(tpl.CreatedAt), formatTime(tpl.UpdatedAt),
	)
	return err
}

func (s *Store) GetWorkflowTemplate(ctx context.Context, id string) (domain.WorkflowTemplate, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, built_in, nodes_json, edges_json, created_at, updated_at
		FROM workflow_templates WHERE id = ?`, id)
	return scanWorkflowTemplate(row)
}

func (s *Store) ListWorkflowTemplates(ctx context.Context) ([]domain.WorkflowTemplate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, built_in, nodes_json, edges_json, created_at, updated_at
		FROM workflow_templates ORDER BY built_in DESC, created_at ASC`)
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

func scanWorkflowTemplate(sc scanner) (domain.WorkflowTemplate, error) {
	var tpl domain.WorkflowTemplate
	var builtIn int
	var nodesJSON, edgesJSON, createdAt, updatedAt string
	err := sc.Scan(&tpl.ID, &tpl.Name, &tpl.Description, &builtIn, &nodesJSON, &edgesJSON, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return tpl, repo.ErrNotFound
	}
	if err != nil {
		return tpl, err
	}
	tpl.BuiltIn = builtIn != 0
	_ = json.Unmarshal([]byte(nodesJSON), &tpl.Nodes)
	_ = json.Unmarshal([]byte(edgesJSON), &tpl.Edges)
	tpl.CreatedAt = parseTime(createdAt)
	tpl.UpdatedAt = parseTime(updatedAt)
	return tpl, nil
}

// --- Tasks & Breakpoints ---

func (s *Store) CreateTask(ctx context.Context, t domain.Task) error {
	var extJSON string
	if t.ExternalRef != nil {
		extJSON = mustJSON(t.ExternalRef)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO tasks (
			id, project_id, title, business_symptom, agreement_version, agreement_json,
			status, external_ref_json, created_at, ready_for_accept_at, accepted_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ProjectID, t.Title, t.BusinessSymptom, t.AgreementVersion, mustJSON(t.Agreement),
		string(t.Status), extJSON, formatTime(t.CreatedAt),
		formatNullTime(t.ReadyForAcceptAt), formatNullTime(t.AcceptedAt), formatTime(t.UpdatedAt),
	)
	return err
}

func (s *Store) UpdateTask(ctx context.Context, t domain.Task) error {
	var extJSON string
	if t.ExternalRef != nil {
		extJSON = mustJSON(t.ExternalRef)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET
			title = ?, business_symptom = ?, agreement_version = ?, agreement_json = ?,
			status = ?, external_ref_json = ?, ready_for_accept_at = ?, accepted_at = ?, updated_at = ?
		WHERE id = ?`,
		t.Title, t.BusinessSymptom, t.AgreementVersion, mustJSON(t.Agreement),
		string(t.Status), extJSON, formatNullTime(t.ReadyForAcceptAt), formatNullTime(t.AcceptedAt),
		formatTime(t.UpdatedAt), t.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) GetTask(ctx context.Context, id string) (domain.Task, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, project_id, title, business_symptom, agreement_version, agreement_json,
			status, external_ref_json, created_at, ready_for_accept_at, accepted_at, updated_at
		FROM tasks WHERE id = ?`, id)
	return scanTask(row)
}

func (s *Store) ListTasks(ctx context.Context, projectID string) ([]domain.Task, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, project_id, title, business_symptom, agreement_version, agreement_json,
				status, external_ref_json, created_at, ready_for_accept_at, accepted_at, updated_at
			FROM tasks WHERE project_id = ? ORDER BY created_at DESC`, projectID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, project_id, title, business_symptom, agreement_version, agreement_json,
				status, external_ref_json, created_at, ready_for_accept_at, accepted_at, updated_at
			FROM tasks ORDER BY created_at DESC`)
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

func scanTask(sc scanner) (domain.Task, error) {
	var t domain.Task
	var status, agreementJSON, extJSON, createdAt, updatedAt string
	var readyAt, acceptedAt sql.NullString
	err := sc.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.BusinessSymptom, &t.AgreementVersion, &agreementJSON,
		&status, &extJSON, &createdAt, &readyAt, &acceptedAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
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
	t.CreatedAt = parseTime(createdAt)
	t.ReadyForAcceptAt = parseNullTime(readyAt)
	t.AcceptedAt = parseNullTime(acceptedAt)
	t.UpdatedAt = parseTime(updatedAt)
	return t, nil
}

func (s *Store) AppendBreakpointEvent(ctx context.Context, ev domain.BreakpointEvent) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO breakpoint_events (id, task_id, run_id, node_key, kind, summary, detail, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.TaskID, ev.RunID, ev.NodeKey, string(ev.Kind), ev.Summary, ev.Detail, ev.DurationMS, formatTime(ev.CreatedAt),
	)
	return err
}

func (s *Store) ListBreakpointEvents(ctx context.Context, taskID string) ([]domain.BreakpointEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, node_key, kind, summary, detail, duration_ms, created_at
		FROM breakpoint_events WHERE task_id = ? ORDER BY created_at ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.BreakpointEvent
	for rows.Next() {
		var ev domain.BreakpointEvent
		var kind, createdAt string
		if err := rows.Scan(&ev.ID, &ev.TaskID, &ev.RunID, &ev.NodeKey, &kind, &ev.Summary, &ev.Detail, &ev.DurationMS, &createdAt); err != nil {
			return nil, err
		}
		ev.Kind = domain.BreakpointKind(kind)
		ev.CreatedAt = parseTime(createdAt)
		out = append(out, ev)
	}
	return out, rows.Err()
}
