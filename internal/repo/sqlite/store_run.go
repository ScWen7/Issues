package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// --- Runs ---

func (s *Store) CreateRun(ctx context.Context, r domain.Run) error {
	overrides := r.ModelOverrides
	if overrides == nil {
		overrides = map[string]domain.ModelSpec{}
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO runs (
			id, task_id, project_id, workflow_template_id, template_snapshot_json,
			workspace_path, worktree_branch, base_commit, current_head_commit,
			model_overrides_json, status, created_at, updated_at, completed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TaskID, r.ProjectID, r.WorkflowTemplateID, mustJSON(r.TemplateSnapshot),
		r.WorkspacePath, r.WorktreeBranch, r.BaseCommit, r.CurrentHeadCommit,
		mustJSON(overrides), string(r.Status), formatTime(r.CreatedAt), formatTime(r.UpdatedAt),
		formatNullTime(r.CompletedAt),
	)
	return err
}

func (s *Store) UpdateRun(ctx context.Context, r domain.Run) error {
	overrides := r.ModelOverrides
	if overrides == nil {
		overrides = map[string]domain.ModelSpec{}
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE runs SET
			workspace_path = ?, worktree_branch = ?, base_commit = ?, current_head_commit = ?,
			model_overrides_json = ?, status = ?, updated_at = ?, completed_at = ?
		WHERE id = ?`,
		r.WorkspacePath, r.WorktreeBranch, r.BaseCommit, r.CurrentHeadCommit,
		mustJSON(overrides), string(r.Status), formatTime(r.UpdatedAt), formatNullTime(r.CompletedAt),
		r.ID,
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

func (s *Store) GetRun(ctx context.Context, id string) (domain.Run, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, task_id, project_id, workflow_template_id, template_snapshot_json,
			workspace_path, worktree_branch, base_commit, current_head_commit,
			model_overrides_json, status, created_at, updated_at, completed_at
		FROM runs WHERE id = ?`, id)
	return scanRun(row)
}

func (s *Store) ListRunsByTask(ctx context.Context, taskID string) ([]domain.Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, project_id, workflow_template_id, template_snapshot_json,
			workspace_path, worktree_branch, base_commit, current_head_commit,
			model_overrides_json, status, created_at, updated_at, completed_at
		FROM runs WHERE task_id = ? ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanRun(sc scanner) (domain.Run, error) {
	var r domain.Run
	var snapJSON, overridesJSON, status, createdAt, updatedAt string
	var completedAt sql.NullString
	err := sc.Scan(
		&r.ID, &r.TaskID, &r.ProjectID, &r.WorkflowTemplateID, &snapJSON,
		&r.WorkspacePath, &r.WorktreeBranch, &r.BaseCommit, &r.CurrentHeadCommit,
		&overridesJSON, &status, &createdAt, &updatedAt, &completedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return r, repo.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	_ = json.Unmarshal([]byte(snapJSON), &r.TemplateSnapshot)
	if overridesJSON != "" {
		_ = json.Unmarshal([]byte(overridesJSON), &r.ModelOverrides)
	}
	r.Status = domain.RunStatus(status)
	r.CreatedAt = parseTime(createdAt)
	r.UpdatedAt = parseTime(updatedAt)
	r.CompletedAt = parseNullTime(completedAt)
	return r, nil
}

// --- NodeActivations ---

func (s *Store) CreateNodeActivation(ctx context.Context, a domain.NodeActivation) error {
	if a.BranchKey == "" {
		a.BranchKey = "main"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO node_activations (
			id, run_id, node_key, branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.RunID, a.NodeKey, a.BranchKey, a.WorkspacePath, a.Round,
		string(a.Status), a.TriggeredBy, formatTime(a.CreatedAt), formatTime(a.UpdatedAt),
	)
	return err
}

func (s *Store) UpdateNodeActivation(ctx context.Context, a domain.NodeActivation) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE node_activations SET workspace_path = ?, status = ?, updated_at = ?
		WHERE id = ?`,
		a.WorkspacePath, string(a.Status), formatTime(a.UpdatedAt), a.ID,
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

func (s *Store) GetNodeActivation(ctx context.Context, id string) (domain.NodeActivation, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, run_id, node_key, branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
		FROM node_activations WHERE id = ?`, id)
	return scanNodeActivation(row)
}

func (s *Store) ListNodeActivations(ctx context.Context, runID string) ([]domain.NodeActivation, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, run_id, node_key, branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
		FROM node_activations WHERE run_id = ? ORDER BY created_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.NodeActivation
	for rows.Next() {
		a, err := scanNodeActivation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func scanNodeActivation(sc scanner) (domain.NodeActivation, error) {
	var a domain.NodeActivation
	var status, createdAt, updatedAt string
	err := sc.Scan(
		&a.ID, &a.RunID, &a.NodeKey, &a.BranchKey, &a.WorkspacePath,
		&a.Round, &status, &a.TriggeredBy, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return a, repo.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.Status = domain.NodeStatus(status)
	a.CreatedAt = parseTime(createdAt)
	a.UpdatedAt = parseTime(updatedAt)
	return a, nil
}

// --- NodeAttempts ---

func (s *Store) CreateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error {
	var usageJSON string
	if len(a.Usage) > 0 {
		usageJSON = mustJSON(a.Usage)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO node_attempts (
			id, activation_id, run_id, task_id, node_key, attempt_number,
			agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
			prompt_override, input_override_json, session_id, status,
			gate_tool, gate_verdict, gate_payload_json, artifacts_json, error_message,
			gate_retry_count, duration_ms, usage_json, stale, stale_reason, started_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.ActivationID, a.RunID, a.TaskID, a.NodeKey, a.AttemptNumber,
		a.AgreementVersion, a.HeadCommit, a.ModelAlias, a.ResolvedProvider, a.ResolvedModel,
		a.PromptOverride, a.InputOverrideJSON, a.SessionID, string(a.Status),
		a.GateTool, a.GateVerdict, a.GatePayloadJSON, a.ArtifactsJSON, a.ErrorMessage,
		a.GateRetryCount, a.DurationMS, usageJSON, boolToInt(a.Stale), a.StaleReason, formatTime(a.StartedAt), formatNullTime(a.FinishedAt),
	)
	return err
}

func (s *Store) UpdateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error {
	var usageJSON string
	if len(a.Usage) > 0 {
		usageJSON = mustJSON(a.Usage)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE node_attempts SET
			agreement_version = ?, head_commit = ?, resolved_provider = ?, resolved_model = ?, session_id = ?,
			status = ?, gate_verdict = ?, gate_payload_json = ?, artifacts_json = ?,
			error_message = ?, gate_retry_count = ?, duration_ms = ?, usage_json = ?,
			stale = ?, stale_reason = ?, finished_at = ?
		WHERE id = ?`,
		a.AgreementVersion, a.HeadCommit, a.ResolvedProvider, a.ResolvedModel, a.SessionID,
		string(a.Status), a.GateVerdict, a.GatePayloadJSON, a.ArtifactsJSON,
		a.ErrorMessage, a.GateRetryCount, a.DurationMS, usageJSON,
		boolToInt(a.Stale), a.StaleReason, formatNullTime(a.FinishedAt),
		a.ID,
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

func (s *Store) GetNodeAttempt(ctx context.Context, id string) (domain.NodeAttempt, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, activation_id, run_id, task_id, node_key, attempt_number,
			agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
			prompt_override, input_override_json, session_id, status,
			gate_tool, gate_verdict, gate_payload_json, artifacts_json, error_message,
			gate_retry_count, duration_ms, usage_json, stale, stale_reason, started_at, finished_at
		FROM node_attempts WHERE id = ?`, id)
	return scanNodeAttempt(row)
}

func (s *Store) ListNodeAttempts(ctx context.Context, runID string) ([]domain.NodeAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, activation_id, run_id, task_id, node_key, attempt_number,
			agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
			prompt_override, input_override_json, session_id, status,
			gate_tool, gate_verdict, gate_payload_json, artifacts_json, error_message,
			gate_retry_count, duration_ms, usage_json, stale, stale_reason, started_at, finished_at
		FROM node_attempts WHERE run_id = ? ORDER BY started_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.NodeAttempt
	for rows.Next() {
		a, err := scanNodeAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) MarkAttemptsStale(ctx context.Context, runID string, nodeKeys []string, reason string) error {
	if len(nodeKeys) == 0 {
		_, err := s.db.ExecContext(ctx, `
			UPDATE node_attempts SET stale = 1, stale_reason = ?
			WHERE run_id = ? AND stale = 0`, reason, runID)
		return err
	}
	placeholders := make([]string, len(nodeKeys))
	args := make([]any, 0, len(nodeKeys)+2)
	args = append(args, reason, runID)
	for i, k := range nodeKeys {
		placeholders[i] = "?"
		args = append(args, k)
	}
	q := `UPDATE node_attempts SET stale = 1, stale_reason = ? WHERE run_id = ? AND stale = 0 AND node_key IN (` + strings.Join(placeholders, ",") + `)`
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

func scanNodeAttempt(sc scanner) (domain.NodeAttempt, error) {
	var a domain.NodeAttempt
	var status, usageJSON, startedAt string
	var stale int
	var finishedAt sql.NullString
	err := sc.Scan(
		&a.ID, &a.ActivationID, &a.RunID, &a.TaskID, &a.NodeKey, &a.AttemptNumber,
		&a.AgreementVersion, &a.HeadCommit, &a.ModelAlias, &a.ResolvedProvider, &a.ResolvedModel,
		&a.PromptOverride, &a.InputOverrideJSON, &a.SessionID, &status,
		&a.GateTool, &a.GateVerdict, &a.GatePayloadJSON, &a.ArtifactsJSON, &a.ErrorMessage,
		&a.GateRetryCount, &a.DurationMS, &usageJSON, &stale, &a.StaleReason, &startedAt, &finishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return a, repo.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.Status = domain.NodeStatus(status)
	a.Stale = stale != 0
	if usageJSON != "" {
		_ = json.Unmarshal([]byte(usageJSON), &a.Usage)
	}
	a.StartedAt = parseTime(startedAt)
	a.FinishedAt = parseNullTime(finishedAt)
	return a, nil
}

// --- Attempt Events ---

func (s *Store) AppendAttemptEvent(ctx context.Context, ev domain.AttemptEvent) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO attempt_events (id, attempt_id, run_id, seq, type, payload_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.AttemptID, ev.RunID, ev.Seq, string(ev.Type), ev.PayloadJSON, formatTime(ev.CreatedAt),
	)
	return err
}

func (s *Store) ListAttemptEvents(ctx context.Context, attemptID string, afterSeq int64) ([]domain.AttemptEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, attempt_id, run_id, seq, type, payload_json, created_at
		FROM attempt_events WHERE attempt_id = ? AND seq > ? ORDER BY seq ASC`, attemptID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttemptEvents(rows)
}

func (s *Store) ListRunEvents(ctx context.Context, runID string, afterSeq int64) ([]domain.AttemptEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, attempt_id, run_id, seq, type, payload_json, created_at
		FROM attempt_events WHERE run_id = ? AND seq > ? ORDER BY created_at ASC, seq ASC`, runID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttemptEvents(rows)
}

func scanAttemptEvents(rows *sql.Rows) ([]domain.AttemptEvent, error) {
	var out []domain.AttemptEvent
	for rows.Next() {
		var ev domain.AttemptEvent
		var typ, createdAt string
		if err := rows.Scan(&ev.ID, &ev.AttemptID, &ev.RunID, &ev.Seq, &typ, &ev.PayloadJSON, &createdAt); err != nil {
			return nil, err
		}
		ev.Type = domain.AttemptEventType(typ)
		ev.CreatedAt = parseTime(createdAt)
		out = append(out, ev)
	}
	return out, rows.Err()
}
