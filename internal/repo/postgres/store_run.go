package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// --- Runs ---

func (s *Store) CreateRun(ctx context.Context, r domain.Run) error {
	overrides := r.ModelOverrides
	if overrides == nil {
		overrides = map[string]domain.ModelSpec{}
	}
	repoWorkspaces := r.RepoWorkspaces
	if repoWorkspaces == nil {
		repoWorkspaces = map[string]domain.RepoWorkspace{}
	}
	var flowSnapJSON string
	if r.FlowSnapshot != nil {
		flowSnapJSON = mustJSON(r.FlowSnapshot)
	}
	humanTakeoverJSON := "null"
	if r.HumanTakeover != nil {
		humanTakeoverJSON = mustJSON(r.HumanTakeover)
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO runs (
			id, task_id, project_id, workflow_template_id, template_snapshot_json, flow_snapshot_json,
			workspace_mode, workspace_path, repo_workspaces_json, worktree_branch, base_commit, current_head_commit,
			model_overrides_json, human_takeover_json, status, created_at, updated_at, completed_at, runner_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`,
		r.ID, r.TaskID, r.ProjectID, r.WorkflowTemplateID, mustJSON(r.TemplateSnapshot), flowSnapJSON,
		string(r.WorkspaceMode), r.WorkspacePath, mustJSON(repoWorkspaces), r.WorktreeBranch, r.BaseCommit, r.CurrentHeadCommit,
		mustJSON(overrides), humanTakeoverJSON, string(r.Status), r.CreatedAt, r.UpdatedAt,
		r.CompletedAt, r.RunnerID,
	)
	return err
}

func (s *Store) UpdateRun(ctx context.Context, r domain.Run) error {
	overrides := r.ModelOverrides
	if overrides == nil {
		overrides = map[string]domain.ModelSpec{}
	}
	repoWorkspaces := r.RepoWorkspaces
	if repoWorkspaces == nil {
		repoWorkspaces = map[string]domain.RepoWorkspace{}
	}
	var flowSnapJSON string
	if r.FlowSnapshot != nil {
		flowSnapJSON = mustJSON(r.FlowSnapshot)
	}
	humanTakeoverJSON := "null"
	if r.HumanTakeover != nil {
		humanTakeoverJSON = mustJSON(r.HumanTakeover)
	}
	res, err := s.db.Exec(ctx, `
		UPDATE runs SET
			workflow_template_id = $1, template_snapshot_json = $2, flow_snapshot_json = $3,
			workspace_mode = $4, workspace_path = $5, repo_workspaces_json = $6, worktree_branch = $7, base_commit = $8, current_head_commit = $9,
			model_overrides_json = $10, human_takeover_json = $11, status = $12, updated_at = $13, completed_at = $14, runner_id = $15
		WHERE id = $16`,
		r.WorkflowTemplateID, mustJSON(r.TemplateSnapshot), flowSnapJSON,
		string(r.WorkspaceMode), r.WorkspacePath, mustJSON(repoWorkspaces), r.WorktreeBranch, r.BaseCommit, r.CurrentHeadCommit,
		mustJSON(overrides), humanTakeoverJSON, string(r.Status), r.UpdatedAt, r.CompletedAt, r.RunnerID,
		r.ID,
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

func (s *Store) GetRun(ctx context.Context, id string) (domain.Run, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, task_id, project_id, workflow_template_id, template_snapshot_json, flow_snapshot_json,
			workspace_mode, workspace_path, repo_workspaces_json, worktree_branch, base_commit, current_head_commit,
			model_overrides_json, human_takeover_json::text, status, created_at, updated_at, completed_at, runner_id, last_event_seq
		FROM runs WHERE id = $1`, id)
	return scanRun(row)
}

func (s *Store) ListRunsByTask(ctx context.Context, taskID string) ([]domain.Run, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, task_id, project_id, workflow_template_id, template_snapshot_json, flow_snapshot_json,
			workspace_mode, workspace_path, repo_workspaces_json, worktree_branch, base_commit, current_head_commit,
			model_overrides_json, human_takeover_json::text, status, created_at, updated_at, completed_at, runner_id, last_event_seq
		FROM runs WHERE task_id = $1 ORDER BY created_at DESC`, taskID)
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
	var snapJSON, flowSnapJSON, workspaceMode, repoWorkspacesJSON, overridesJSON, humanTakeoverJSON, status string
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	err := sc.Scan(
		&r.ID, &r.TaskID, &r.ProjectID, &r.WorkflowTemplateID, &snapJSON, &flowSnapJSON,
		&workspaceMode, &r.WorkspacePath, &repoWorkspacesJSON, &r.WorktreeBranch, &r.BaseCommit, &r.CurrentHeadCommit,
		&overridesJSON, &humanTakeoverJSON, &status, &createdAt, &updatedAt, &completedAt, &r.RunnerID, &r.LastEventSeq,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, repo.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.WorkspaceMode = domain.WorkspaceMode(strings.TrimSpace(workspaceMode))
	_ = json.Unmarshal([]byte(snapJSON), &r.TemplateSnapshot)
	if flowSnapJSON != "" && flowSnapJSON != "null" && flowSnapJSON != "{}" {
		var flow domain.DeliveryFlow
		if json.Unmarshal([]byte(flowSnapJSON), &flow) == nil && len(flow.Stages) > 0 {
			r.FlowSnapshot = &flow
		}
	}
	if repoWorkspacesJSON != "" && repoWorkspacesJSON != "null" && repoWorkspacesJSON != "{}" {
		_ = json.Unmarshal([]byte(repoWorkspacesJSON), &r.RepoWorkspaces)
	}
	if overridesJSON != "" {
		_ = json.Unmarshal([]byte(overridesJSON), &r.ModelOverrides)
	}
	if humanTakeoverJSON != "" && humanTakeoverJSON != "null" && humanTakeoverJSON != "{}" {
		var ht domain.HumanTakeoverState
		if json.Unmarshal([]byte(humanTakeoverJSON), &ht) == nil && ht.Active {
			r.HumanTakeover = &ht
		}
	}
	r.Status = domain.RunStatus(status)
	r.CreatedAt = createdAt
	r.UpdatedAt = updatedAt
	r.CompletedAt = completedAt
	return r, nil
}

// --- NodeActivations ---

func (s *Store) CreateNodeActivation(ctx context.Context, a domain.NodeActivation) error {
	if a.BranchKey == "" {
		a.BranchKey = "main"
	}
	var sopSnapJSON, execPlanJSON, subSOPsJSON string
	if a.SOPSnapshot != nil {
		sopSnapJSON = mustJSON(a.SOPSnapshot)
	}
	if a.ExecutionPlan != nil {
		execPlanJSON = mustJSON(a.ExecutionPlan)
	}
	if len(a.SubSOPSnapshots) > 0 {
		subSOPsJSON = mustJSON(a.SubSOPSnapshots)
	}
	var harnessSnapJSON string
	if a.HarnessSnapshot != nil && len(a.HarnessSnapshot.Steps) > 0 {
		harnessSnapJSON = mustJSON(a.HarnessSnapshot)
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO node_activations (
			id, run_id, node_key, stage_key, sop_snapshot_json, execution_plan_json, sub_sops_snapshot_json, harness_snapshot_json,
			branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		a.ID, a.RunID, a.NodeKey, string(a.StageKey), sopSnapJSON, execPlanJSON, subSOPsJSON, harnessSnapJSON,
		a.BranchKey, a.WorkspacePath, a.Round,
		string(a.Status), a.TriggeredBy, a.CreatedAt, a.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateNodeActivation(ctx context.Context, a domain.NodeActivation) error {
	var sopSnapJSON, execPlanJSON, subSOPsJSON, harnessSnapJSON string
	if a.SOPSnapshot != nil {
		sopSnapJSON = mustJSON(a.SOPSnapshot)
	}
	if a.ExecutionPlan != nil {
		execPlanJSON = mustJSON(a.ExecutionPlan)
	}
	if len(a.SubSOPSnapshots) > 0 {
		subSOPsJSON = mustJSON(a.SubSOPSnapshots)
	}
	if a.HarnessSnapshot != nil && len(a.HarnessSnapshot.Steps) > 0 {
		harnessSnapJSON = mustJSON(a.HarnessSnapshot)
	}
	res, err := s.db.Exec(ctx, `
		UPDATE node_activations SET stage_key = $1, sop_snapshot_json = $2, execution_plan_json = $3, sub_sops_snapshot_json = $4, harness_snapshot_json = $5,
			workspace_path = $6, status = $7, updated_at = $8
		WHERE id = $9`,
		string(a.StageKey), sopSnapJSON, execPlanJSON, subSOPsJSON, harnessSnapJSON, a.WorkspacePath, string(a.Status), a.UpdatedAt, a.ID,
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

func (s *Store) GetNodeActivation(ctx context.Context, id string) (domain.NodeActivation, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, run_id, node_key, stage_key, sop_snapshot_json, execution_plan_json, sub_sops_snapshot_json, harness_snapshot_json,
			branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
		FROM node_activations WHERE id = $1`, id)
	return scanNodeActivation(row)
}

func (s *Store) ListNodeActivations(ctx context.Context, runID string) ([]domain.NodeActivation, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, run_id, node_key, stage_key, sop_snapshot_json, execution_plan_json, sub_sops_snapshot_json, harness_snapshot_json,
			branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
		FROM node_activations WHERE run_id = $1 ORDER BY created_at ASC`, runID)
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

func (s *Store) DeleteNodeActivation(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM stage_plan_nodes WHERE activation_id = $1", id); err != nil {
			return err
		}
		res, err := tx.Exec(ctx, "DELETE FROM node_activations WHERE id = $1", id)
		if err != nil {
			return err
		}
		if res.RowsAffected() == 0 {
			return repo.ErrNotFound
		}
		return nil
	})
}

func (s *Store) DeleteNodeAttempt(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM human_gates WHERE attempt_id = $1", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM attempt_events WHERE attempt_id = $1", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM context_receipts WHERE attempt_id = $1", id); err != nil {
			return err
		}
		res, err := tx.Exec(ctx, "DELETE FROM node_attempts WHERE id = $1", id)
		if err != nil {
			return err
		}
		if res.RowsAffected() == 0 {
			return repo.ErrNotFound
		}
		return nil
	})
}

func scanNodeActivation(sc scanner) (domain.NodeActivation, error) {
	var a domain.NodeActivation
	var stageKey, sopSnapJSON, execPlanJSON, subSOPsJSON, harnessSnapJSON, status string
	var createdAt, updatedAt time.Time
	err := sc.Scan(
		&a.ID, &a.RunID, &a.NodeKey, &stageKey, &sopSnapJSON, &execPlanJSON, &subSOPsJSON, &harnessSnapJSON,
		&a.BranchKey, &a.WorkspacePath,
		&a.Round, &status, &a.TriggeredBy, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, repo.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.StageKey = domain.StageKey(stageKey)
	if sopSnapJSON != "" && sopSnapJSON != "null" && sopSnapJSON != "{}" {
		var sop domain.StageSOP
		if json.Unmarshal([]byte(sopSnapJSON), &sop) == nil && len(sop.Steps) > 0 {
			a.SOPSnapshot = &sop
		}
	}
	if execPlanJSON != "" && execPlanJSON != "null" && execPlanJSON != "{}" {
		var ep domain.ExecutionPlan
		if json.Unmarshal([]byte(execPlanJSON), &ep) == nil && len(ep.Nodes) > 0 {
			a.ExecutionPlan = &ep
		}
	}
	if subSOPsJSON != "" && subSOPsJSON != "null" && subSOPsJSON != "{}" {
		var subs map[string]domain.StageSOP
		if json.Unmarshal([]byte(subSOPsJSON), &subs) == nil && len(subs) > 0 {
			a.SubSOPSnapshots = subs
		}
	}
	if harnessSnapJSON != "" && harnessSnapJSON != "null" && harnessSnapJSON != "{}" {
		var hs domain.HarnessSnapshot
		if json.Unmarshal([]byte(harnessSnapJSON), &hs) == nil && len(hs.Steps) > 0 {
			a.HarnessSnapshot = &hs
		}
	}
	a.Status = domain.NodeStatus(status)
	a.CreatedAt = createdAt
	a.UpdatedAt = updatedAt
	return a, nil
}

// --- NodeAttempts ---

func (s *Store) CreateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error {
	var usageJSON string
	if len(a.Usage) > 0 {
		usageJSON = mustJSON(a.Usage)
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO node_attempts (
			id, activation_id, run_id, task_id, node_key, stage_key, plan_node_id, step_key, step_kind, attempt_number,
			agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
			prompt_override, input_override_json, session_id, status,
			gate_tool, gate_verdict, gate_payload_json, artifacts_json, error_message,
			gate_retry_count, duration_ms, usage_json, stale, stale_reason, started_at, finished_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31)`,
		a.ID, a.ActivationID, a.RunID, a.TaskID, a.NodeKey, string(a.StageKey), a.PlanNodeID, a.StepKey, string(a.StepKind), a.AttemptNumber,
		a.AgreementVersion, a.HeadCommit, a.ModelAlias, a.ResolvedProvider, a.ResolvedModel,
		a.PromptOverride, a.InputOverrideJSON, a.SessionID, string(a.Status),
		a.GateTool, a.GateVerdict, a.GatePayloadJSON, a.ArtifactsJSON, a.ErrorMessage,
		a.GateRetryCount, a.DurationMS, usageJSON, a.Stale, a.StaleReason, a.StartedAt, a.FinishedAt,
	)
	return err
}

func (s *Store) UpdateNodeAttempt(ctx context.Context, a domain.NodeAttempt) error {
	var usageJSON string
	if len(a.Usage) > 0 {
		usageJSON = mustJSON(a.Usage)
	}
	res, err := s.db.Exec(ctx, `
		UPDATE node_attempts SET
			stage_key = $1, plan_node_id = $2, step_key = $3, step_kind = $4,
			agreement_version = $5, head_commit = $6, resolved_provider = $7, resolved_model = $8, session_id = $9,
			status = $10, gate_verdict = $11, gate_payload_json = $12, artifacts_json = $13,
			error_message = $14, gate_retry_count = $15, duration_ms = $16, usage_json = $17,
			stale = $18 OR ($5::bigint > 0 AND $5::bigint < t.agreement_version),
			stale_reason = CASE WHEN NOT $18 AND $5::bigint > 0 AND $5::bigint < t.agreement_version
                THEN COALESCE(NULLIF(stale_reason, ''), '工作约定已更新') ELSE $19 END, finished_at = $20
        FROM tasks t WHERE node_attempts.id = $21 AND t.id = node_attempts.task_id`,
		string(a.StageKey), a.PlanNodeID, a.StepKey, string(a.StepKind),
		a.AgreementVersion, a.HeadCommit, a.ResolvedProvider, a.ResolvedModel, a.SessionID,
		string(a.Status), a.GateVerdict, a.GatePayloadJSON, a.ArtifactsJSON,
		a.ErrorMessage, a.GateRetryCount, a.DurationMS, usageJSON,
		a.Stale, a.StaleReason, a.FinishedAt,
		a.ID,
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

func (s *Store) GetNodeAttempt(ctx context.Context, id string) (domain.NodeAttempt, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, activation_id, run_id, task_id, node_key, stage_key, plan_node_id, step_key, step_kind, attempt_number,
			agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
			prompt_override, input_override_json, session_id, status,
			gate_tool, gate_verdict, gate_payload_json, artifacts_json, error_message,
			gate_retry_count, duration_ms, usage_json, stale, stale_reason, started_at, finished_at
		FROM node_attempts WHERE id = $1`, id)
	return scanNodeAttempt(row)
}

func (s *Store) ListNodeAttempts(ctx context.Context, runID string) ([]domain.NodeAttempt, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, activation_id, run_id, task_id, node_key, stage_key, plan_node_id, step_key, step_kind, attempt_number,
			agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
			prompt_override, input_override_json, session_id, status,
			gate_tool, gate_verdict, gate_payload_json, artifacts_json, error_message,
			gate_retry_count, duration_ms, usage_json, stale, stale_reason, started_at, finished_at
		FROM node_attempts WHERE run_id = $1 ORDER BY started_at ASC`, runID)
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
		_, err := s.db.Exec(ctx, `
			UPDATE node_attempts SET stale = TRUE, stale_reason = $1
			WHERE run_id = $2 AND stale = FALSE`, reason, runID)
		return err
	}
	placeholders := make([]string, len(nodeKeys))
	args := make([]any, 0, len(nodeKeys)+2)
	args = append(args, reason, runID)
	for i, k := range nodeKeys {
		placeholders[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, k)
	}
	inList := strings.Join(placeholders, ",")
	q := `UPDATE node_attempts SET stale = TRUE, stale_reason = $1 WHERE run_id = $2 AND stale = FALSE AND (node_key IN (` + inList + `) OR stage_key IN (` + inList + `))`
	_, err := s.db.Exec(ctx, q, args...)
	return err
}

func (s *Store) MarkAttemptsStaleByStages(ctx context.Context, runID string, stages []domain.StageKey, reason string) error {
	if len(stages) == 0 {
		return nil
	}
	stagePlaceholders := make([]string, len(stages))
	legacyKeys := make([]string, 0, len(stages)+2)
	args := make([]any, 0, len(stages)*2+4)
	args = append(args, reason, runID)
	for i, sk := range stages {
		stagePlaceholders[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, string(sk))
		legacyKeys = append(legacyKeys, string(sk))
		if sk == domain.StageImplement {
			legacyKeys = append(legacyKeys, "check", "review")
		}
	}
	legacyPlaceholders := make([]string, len(legacyKeys))
	for i, lk := range legacyKeys {
		legacyPlaceholders[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, lk)
	}
	stageIn := strings.Join(stagePlaceholders, ",")
	legacyIn := strings.Join(legacyPlaceholders, ",")
	q := `UPDATE node_attempts SET stale = TRUE, stale_reason = $1 WHERE run_id = $2 AND stale = FALSE AND (stage_key IN (` + stageIn + `) OR (stage_key = '' AND node_key IN (` + legacyIn + `)))`
	_, err := s.db.Exec(ctx, q, args...)
	return err
}

func (s *Store) ListRunProgressInputs(ctx context.Context, runIDs []string) (map[string]repo.RunProgressBatchData, error) {
	out := make(map[string]repo.RunProgressBatchData, len(runIDs))
	if len(runIDs) == 0 {
		return out, nil
	}
	unique := make([]string, 0, len(runIDs))
	seen := make(map[string]bool, len(runIDs))
	for _, id := range runIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
			out[id] = repo.RunProgressBatchData{}
		}
	}
	if len(unique) == 0 {
		return out, nil
	}

	const chunkSize = 200
	for start := 0; start < len(unique); start += chunkSize {
		end := start + chunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			ph[i] = fmt.Sprintf("$%d", i+1)
			args[i] = id
		}
		inClause := strings.Join(ph, ",")

		// 1. Activations
		actRows, err := s.db.Query(ctx, `
			SELECT id, run_id, node_key, stage_key, sop_snapshot_json, execution_plan_json, sub_sops_snapshot_json, harness_snapshot_json,
				branch_key, workspace_path, round, status, triggered_by, created_at, updated_at
			FROM node_activations WHERE run_id IN (`+inClause+`) ORDER BY created_at ASC`, args...)
		if err != nil {
			return nil, err
		}
		for actRows.Next() {
			a, err := scanNodeActivation(actRows)
			if err != nil {
				actRows.Close()
				return nil, err
			}
			d := out[a.RunID]
			d.Activations = append(d.Activations, a)
			out[a.RunID] = d
		}
		if err := actRows.Err(); err != nil {
			actRows.Close()
			return nil, err
		}
		actRows.Close()

		// 2. Lightweight NodeAttempts (omit bulky prompt/input_override & clarify/plan markdown payloads).
		attRows, err := s.db.Query(ctx, `
			SELECT id, activation_id, run_id, task_id, node_key, stage_key, plan_node_id, step_key, step_kind, attempt_number,
				agreement_version, head_commit, model_alias, resolved_provider, resolved_model,
				'', '', session_id, status,
				gate_tool, gate_verdict,
				CASE WHEN step_kind = 'review' OR node_key = 'distill' OR step_key = 'distill' THEN gate_payload_json ELSE '' END,
				CASE WHEN step_kind = 'check' OR node_key = 'distill' OR step_key = 'distill' THEN artifacts_json ELSE '' END,
				error_message, gate_retry_count, duration_ms, '', stale, stale_reason, started_at, finished_at
			FROM node_attempts WHERE run_id IN (`+inClause+`) ORDER BY started_at ASC`, args...)
		if err != nil {
			return nil, err
		}
		for attRows.Next() {
			a, err := scanNodeAttempt(attRows)
			if err != nil {
				attRows.Close()
				return nil, err
			}
			d := out[a.RunID]
			d.Attempts = append(d.Attempts, a)
			out[a.RunID] = d
		}
		if err := attRows.Err(); err != nil {
			attRows.Close()
			return nil, err
		}
		attRows.Close()

		// 3. Pending HumanGates
		gateRows, err := s.db.Query(ctx, `
			SELECT id, task_id, run_id, node_key, attempt_id, title, summary, questions_json, status, resolves_agreement, created_at, resolved_at, resolved_by
			FROM human_gates WHERE run_id IN (`+inClause+`) AND status = 'pending' ORDER BY created_at DESC`, args...)
		if err != nil {
			return nil, err
		}
		for gateRows.Next() {
			g, err := scanHumanGate(gateRows)
			if err != nil {
				gateRows.Close()
				return nil, err
			}
			d := out[g.RunID]
			d.HumanGates = append(d.HumanGates, g)
			out[g.RunID] = d
		}
		if err := gateRows.Err(); err != nil {
			gateRows.Close()
			return nil, err
		}
		gateRows.Close()

		// 4. DeliveryReceipts
		rcRows, err := s.db.Query(ctx, `
			SELECT id, task_id, run_id, attempt_id, agreement_version, head_commit, verifiable_version,
				experience_entry, review_summary, change_scope_json, '', checker_passed,
				'[]', '[]', '[]', '[]', waived_reviews_json, repo_snapshots_json, stale, stale_reason, created_at
			FROM delivery_receipts WHERE run_id IN (`+inClause+`) ORDER BY created_at DESC`, args...)
		if err != nil {
			return nil, err
		}
		for rcRows.Next() {
			r, err := scanDeliveryReceipt(rcRows)
			if err != nil {
				rcRows.Close()
				return nil, err
			}
			d := out[r.RunID]
			d.Receipts = append(d.Receipts, r)
			out[r.RunID] = d
		}
		if err := rcRows.Err(); err != nil {
			rcRows.Close()
			return nil, err
		}
		rcRows.Close()

		// 5. StagePlanNodes
		pnRows, err := s.db.Query(ctx, `
			SELECT id, activation_id, run_id, stage_key, node_key, parent_node_key, item_index, item_key,
				item_payload_json, spec_json, batch_index, status, pass_count, pass_history_json,
				'', human_signal_json, error_message, started_at, finished_at, created_at, updated_at, source_plan_node_id
			FROM stage_plan_nodes WHERE run_id IN (`+inClause+`)
			ORDER BY batch_index ASC, item_index ASC, created_at ASC`, args...)
		if err != nil {
			return nil, err
		}
		for pnRows.Next() {
			pn, err := scanStagePlanNode(pnRows)
			if err != nil {
				pnRows.Close()
				return nil, err
			}
			d := out[pn.RunID]
			d.PlanNodes = append(d.PlanNodes, pn)
			out[pn.RunID] = d
		}
		if err := pnRows.Err(); err != nil {
			pnRows.Close()
			return nil, err
		}
		pnRows.Close()
	}
	return out, nil
}

// MarkAttemptsStaleByPlanNode marks all step attempts belonging to one StagePlanNode as stale
// and refreshes their stale_reason to the latest invalidation reason.
func (s *Store) MarkAttemptsStaleByPlanNode(ctx context.Context, activationID string, planNodeID string, reason string) error {
	_, err := s.db.Exec(ctx, `
		UPDATE node_attempts SET stale = TRUE, stale_reason = $1
		WHERE activation_id = $2 AND plan_node_id = $3`,
		reason, activationID, planNodeID)
	return err
}

func (s *Store) MarkAttemptsStaleByActivation(ctx context.Context, activationID string, stepKeys []string, reason string) error {
	if len(stepKeys) == 0 {
		_, err := s.db.Exec(ctx, `
			UPDATE node_attempts SET stale = TRUE, stale_reason = $1
			WHERE activation_id = $2`, reason, activationID)
		return err
	}
	placeholders := make([]string, len(stepKeys))
	args := make([]any, 0, len(stepKeys)+2)
	args = append(args, reason, activationID)
	for i, k := range stepKeys {
		placeholders[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, k)
	}
	inList := strings.Join(placeholders, ",")
	q := `UPDATE node_attempts SET stale = TRUE, stale_reason = $1 WHERE activation_id = $2 AND (step_key IN (` + inList + `) OR (step_key = '' AND node_key IN (` + inList + `)))`
	_, err := s.db.Exec(ctx, q, args...)
	return err
}

func scanNodeAttempt(sc scanner) (domain.NodeAttempt, error) {
	var a domain.NodeAttempt
	var stageKey, stepKind, status, usageJSON string
	var startedAt time.Time
	var stale bool
	var finishedAt *time.Time
	err := sc.Scan(
		&a.ID, &a.ActivationID, &a.RunID, &a.TaskID, &a.NodeKey, &stageKey, &a.PlanNodeID, &a.StepKey, &stepKind, &a.AttemptNumber,
		&a.AgreementVersion, &a.HeadCommit, &a.ModelAlias, &a.ResolvedProvider, &a.ResolvedModel,
		&a.PromptOverride, &a.InputOverrideJSON, &a.SessionID, &status,
		&a.GateTool, &a.GateVerdict, &a.GatePayloadJSON, &a.ArtifactsJSON, &a.ErrorMessage,
		&a.GateRetryCount, &a.DurationMS, &usageJSON, &stale, &a.StaleReason, &startedAt, &finishedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, repo.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.StageKey = domain.StageKey(stageKey)
	a.StepKind = domain.StepKind(stepKind)
	a.Status = domain.NodeStatus(status)
	a.Stale = stale
	if usageJSON != "" {
		_ = json.Unmarshal([]byte(usageJSON), &a.Usage)
	}
	a.StartedAt = startedAt
	a.FinishedAt = finishedAt
	return a, nil
}

// --- Attempt Events ---

func (s *Store) AppendAttemptEvent(ctx context.Context, ev domain.AttemptEvent) error {
	_, err := s.AppendRunEvent(ctx, ev)
	return err
}

// An empty ID identifies an unbound CLI step. ErrNotFound means the identity was never recorded.
func (s *Store) GetAttemptExecutionAgentID(ctx context.Context, attemptID string) (string, error) {
	var agentID string
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(payload_json #>> '{agent,id}', '') FROM attempt_events
		WHERE attempt_id = $1 AND type = 'system' AND payload_json->>'event' = 'execution_context'
		ORDER BY seq LIMIT 1`, attemptID).Scan(&agentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", repo.ErrNotFound
	}
	return agentID, err
}

func (s *Store) ListAttemptEvents(ctx context.Context, attemptID string, afterSeq int64) ([]domain.AttemptEvent, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, COALESCE(attempt_id,''), run_id, seq, type, payload_json, created_at
		FROM attempt_events WHERE attempt_id = $1 AND seq > $2 ORDER BY seq, created_at, id`, attemptID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttemptEvents(rows)
}

// LatestRunEventID captures the replay position before the workbench reads run state.
func (s *Store) LatestRunEventID(ctx context.Context, runID string) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, `SELECT id FROM attempt_events WHERE run_id = $1
		ORDER BY created_at DESC, seq DESC, id DESC LIMIT 1`, runID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (s *Store) ListRunEvents(ctx context.Context, runID string, afterSeq int64) ([]domain.AttemptEvent, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, COALESCE(attempt_id,''), run_id, seq, type, payload_json, created_at
		FROM attempt_events WHERE run_id = $1 AND seq > $2 ORDER BY seq, created_at, id`, runID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttemptEvents(rows)
}

// ListRunEventsAfterID uses the persisted event position, including after process restarts.
// A missing cursor replays the run so the client can recover and deduplicate its known IDs.
func (s *Store) ListRunEventsAfterID(ctx context.Context, runID, afterID string) ([]domain.AttemptEvent, error) {
	rows, err := s.db.Query(ctx, `
		WITH cursor AS (
			SELECT created_at, seq, id FROM attempt_events WHERE run_id = $1 AND id = $2
		)
		SELECT e.id, COALESCE(e.attempt_id,''), e.run_id, e.seq, e.type, e.payload_json, e.created_at
		FROM attempt_events e
		WHERE e.run_id = $1 AND (
			NOT EXISTS (SELECT 1 FROM cursor) OR
			(e.created_at, e.seq, e.id) > (SELECT created_at, seq, id FROM cursor)
		)
		ORDER BY e.created_at ASC, e.seq ASC, e.id ASC`, runID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttemptEvents(rows)
}

func scanAttemptEvents(rows pgx.Rows) ([]domain.AttemptEvent, error) {
	var out []domain.AttemptEvent
	for rows.Next() {
		var ev domain.AttemptEvent
		var typ string
		var createdAt time.Time
		if err := rows.Scan(&ev.ID, &ev.AttemptID, &ev.RunID, &ev.Seq, &typ, &ev.PayloadJSON, &createdAt); err != nil {
			return nil, err
		}
		ev.Type = domain.AttemptEventType(typ)
		ev.CreatedAt = createdAt
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) DeleteStagePlanNode(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM stage_plan_nodes WHERE id=$1", id)
	return err
}

// AppendRunEvent serializes cursor allocation with insertion so replay cannot skip a late commit.
func (s *Store) AppendRunEvent(ctx context.Context, ev domain.AttemptEvent) (int64, error) {
	if ev.PayloadJSON == "" {
		ev.PayloadJSON = "{}"
	}
	var seq int64
	err := s.db.QueryRow(ctx, `
        WITH cursor AS (
            UPDATE runs SET last_event_seq = GREATEST(last_event_seq + 1, $4)
            WHERE id = $3 RETURNING last_event_seq
        )
        INSERT INTO attempt_events (id, attempt_id, run_id, seq, type, payload_json, created_at)
        SELECT $1, NULLIF($2, ''), $3, last_event_seq, $5, $6, $7 FROM cursor
        RETURNING seq`,
		ev.ID, ev.AttemptID, ev.RunID, ev.Seq, ev.Type, ev.PayloadJSON, ev.CreatedAt).Scan(&seq)
	return seq, err
}

func (s *Store) ListRunningRunIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM runs WHERE status='running'
 UNION SELECT run_id FROM node_activations WHERE status='running'
 UNION SELECT run_id FROM node_attempts WHERE status='running'
 UNION SELECT run_id FROM stage_plan_nodes WHERE status='running'`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) MarkOlderAttemptsStale(ctx context.Context, taskID string, version int, exceptID, reason string) (bool, error) {
	res, err := s.db.Exec(ctx, `UPDATE node_attempts SET stale=TRUE,stale_reason=$4
 WHERE task_id=$1 AND agreement_version<$2 AND id<>$3 AND NOT stale`, taskID, version, exceptID, reason)
	return res.RowsAffected() > 0, err
}

func (s *Store) ResetCompletedPlanNodes(ctx context.Context, runID, reason string) error {
	_, err := s.db.Exec(ctx, `UPDATE stage_plan_nodes SET status='pending',error_message=$2,output_json='',human_signal_json='',started_at=NULL,finished_at=NULL,updated_at=now()
 WHERE run_id=$1 AND status IN ('succeeded','skipped')`, runID, reason)
	return err
}
