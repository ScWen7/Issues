package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func (s *Store) seedBuiltInStageSOPs(ctx context.Context) error {
	for _, sop := range domain.DefaultStageSOPs() {
		_, err := s.GetStageSOPByKey(ctx, "", sop.StageKey, domain.SOPKeyDefault)
		if errors.Is(err, repo.ErrNotFound) {
			if err := s.UpsertStageSOP(ctx, sop); err != nil {
				return fmt.Errorf("seed built-in stage SOP %s: %w", sop.StageKey, err)
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

// UpsertStageSOP inserts or updates a StageSOP keyed by unique (project_id, stage_key, sop_key).
func (s *Store) UpsertStageSOP(ctx context.Context, sop domain.StageSOP) error {
	sopKey := sop.EffectiveSOPKey()
	sop.SOPKey = sopKey
	if sop.ID == "" {
		if sop.ProjectID == "" {
			sop.ID = domain.DefaultStageSOPID(sop.StageKey)
		} else {
			sop.ID = domain.ProjectStageSOPID(sop.ProjectID, sop.StageKey, sopKey)
		}
	}
	now := time.Now().UTC()
	if sop.CreatedAt.IsZero() {
		sop.CreatedAt = now
	}
	if sop.UpdatedAt.IsZero() {
		sop.UpdatedAt = now
	}
	steps := sop.Steps
	if steps == nil {
		steps = []domain.StepSpec{}
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO stage_sops (id, project_id, stage_key, sop_key, when_to_use, target_repo, name, description, built_in, steps_json, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT(project_id, stage_key, sop_key) DO UPDATE SET
			when_to_use = excluded.when_to_use,
			target_repo = excluded.target_repo,
			name = excluded.name,
			description = excluded.description,
			built_in = excluded.built_in,
			steps_json = excluded.steps_json,
			updated_at = excluded.updated_at`,
		sop.ID, sop.ProjectID, string(sop.StageKey), sopKey, sop.WhenToUse, sop.TargetRepo,
		sop.Name, sop.Description, sop.BuiltIn, mustJSON(steps), sop.CreatedAt, sop.UpdatedAt,
	)
	return err
}

// GetStageSOP reads the default StageSOP (sop_key='default') for exact (projectID, stageKey).
func (s *Store) GetStageSOP(ctx context.Context, projectID string, stageKey domain.StageKey) (domain.StageSOP, error) {
	return s.GetStageSOPByKey(ctx, projectID, stageKey, domain.SOPKeyDefault)
}

// GetStageSOPByKey reads a specific StageSOP keyed by (projectID, stageKey, sopKey).
func (s *Store) GetStageSOPByKey(ctx context.Context, projectID string, stageKey domain.StageKey, sopKey string) (domain.StageSOP, error) {
	if sopKey == "" {
		sopKey = domain.SOPKeyDefault
	}
	row := s.db.QueryRow(ctx, `
		SELECT id, project_id, stage_key, sop_key, when_to_use, target_repo, name, description, built_in, steps_json, created_at, updated_at
		FROM stage_sops WHERE project_id = $1 AND stage_key = $2 AND sop_key = $3`, projectID, string(stageKey), sopKey)
	return scanStageSOP(row)
}

// ListStageSOPs lists platform defaults plus (when projectID != "") project overrides/sub-SOPs,
// ordered project overrides first, then default -> named sub-SOPs -> _final_gate.
func (s *Store) ListStageSOPs(ctx context.Context, projectID string) ([]domain.StageSOP, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.Query(ctx, `
			SELECT id, project_id, stage_key, sop_key, when_to_use, target_repo, name, description, built_in, steps_json, created_at, updated_at
			FROM stage_sops WHERE project_id = '' OR project_id = $1
			ORDER BY CASE WHEN project_id != '' THEN 0 ELSE 1 END,
				stage_key ASC,
				CASE WHEN sop_key = 'default' THEN 0 WHEN sop_key = '_final_gate' THEN 2 ELSE 1 END,
				sop_key ASC`, projectID)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT id, project_id, stage_key, sop_key, when_to_use, target_repo, name, description, built_in, steps_json, created_at, updated_at
			FROM stage_sops WHERE project_id = ''
			ORDER BY stage_key ASC, sop_key ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.StageSOP
	for rows.Next() {
		sop, err := scanStageSOP(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sop)
	}
	return out, rows.Err()
}

// ListStageSOPsByStage lists all SOP templates available for one stage in a project
// (project sub-SOPs + fallback platform default if the project hasn't overridden sopKey='default').
func (s *Store) ListStageSOPsByStage(ctx context.Context, projectID string, stageKey domain.StageKey) ([]domain.StageSOP, error) {
	all, err := s.ListStageSOPs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var out []domain.StageSOP
	hasDefaultOverride := false
	for _, sop := range all {
		if sop.StageKey != stageKey {
			continue
		}
		if sop.ProjectID == projectID && projectID != "" {
			out = append(out, sop)
			if sop.EffectiveSOPKey() == domain.SOPKeyDefault {
				hasDefaultOverride = true
			}
		}
	}
	if projectID == "" || !hasDefaultOverride {
		for _, sop := range all {
			if sop.StageKey == stageKey && sop.ProjectID == "" {
				out = append([]domain.StageSOP{sop}, out...)
				break
			}
		}
	}
	return out, nil
}

// DeleteStageSOP deletes a project-scoped default StageSOP override; named sub-SOPs are preserved.
func (s *Store) DeleteStageSOP(ctx context.Context, projectID string, stageKey domain.StageKey) error {
	return s.DeleteStageSOPByKey(ctx, projectID, stageKey, domain.SOPKeyDefault)
}

// DeleteStageSOPByKey deletes one project-scoped StageSOP keyed by (projectID, stageKey, sopKey).
func (s *Store) DeleteStageSOPByKey(ctx context.Context, projectID string, stageKey domain.StageKey, sopKey string) error {
	if projectID == "" {
		return fmt.Errorf("cannot delete platform default stage SOP %q", stageKey)
	}
	if sopKey == "" {
		sopKey = domain.SOPKeyDefault
	}
	res, err := s.db.Exec(ctx, `DELETE FROM stage_sops WHERE project_id = $1 AND stage_key = $2 AND sop_key = $3`, projectID, string(stageKey), sopKey)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func scanStageSOP(sc scanner) (domain.StageSOP, error) {
	var sop domain.StageSOP
	var stageKey, stepsJSON string
	var createdAt, updatedAt time.Time
	var builtIn bool
	err := sc.Scan(
		&sop.ID, &sop.ProjectID, &stageKey, &sop.SOPKey, &sop.WhenToUse, &sop.TargetRepo,
		&sop.Name, &sop.Description, &builtIn, &stepsJSON, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return sop, repo.ErrNotFound
	}
	if err != nil {
		return sop, err
	}
	sop.StageKey = domain.StageKey(stageKey)
	if sop.SOPKey == "" {
		sop.SOPKey = domain.SOPKeyDefault
	}
	sop.BuiltIn = builtIn
	if stepsJSON != "" {
		_ = json.Unmarshal([]byte(stepsJSON), &sop.Steps)
	}
	sop.CreatedAt = createdAt
	sop.UpdatedAt = updatedAt
	return sop, nil
}

// --- Stage Plan Nodes ---

func (s *Store) CreateStagePlanNode(ctx context.Context, n domain.StagePlanNode) error {
	passHist := n.PassHistory
	if passHist == nil {
		passHist = []domain.NodePassRecord{}
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO stage_plan_nodes (
			id, activation_id, run_id, stage_key, node_key, parent_node_key, item_index, item_key,
			item_payload_json, spec_json, batch_index, status, pass_count, pass_history_json,
			output_json, human_signal_json, error_message, started_at, finished_at, created_at, updated_at, source_plan_node_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)`,
		n.ID, n.ActivationID, n.RunID, string(n.StageKey), n.NodeKey, n.ParentNodeKey, n.ItemIndex, n.ItemKey,
		n.ItemPayloadJSON, mustJSON(n.Spec), n.BatchIndex, string(n.Status), n.PassCount, mustJSON(passHist),
		n.OutputJSON, n.HumanSignalJSON, n.ErrorMessage, n.StartedAt, n.FinishedAt,
		n.CreatedAt, n.UpdatedAt, n.SourcePlanNodeID,
	)
	return err
}

func (s *Store) UpdateStagePlanNode(ctx context.Context, n domain.StagePlanNode) error {
	passHist := n.PassHistory
	if passHist == nil {
		passHist = []domain.NodePassRecord{}
	}
	res, err := s.db.Exec(ctx, `
		UPDATE stage_plan_nodes SET
			spec_json = $1, batch_index = $2, status = $3, pass_count = $4, pass_history_json = $5,
			output_json = $6, human_signal_json = $7, error_message = $8,
			started_at = $9, finished_at = $10, updated_at = $11, source_plan_node_id = $13
		WHERE id = $12`,
		mustJSON(n.Spec), n.BatchIndex, string(n.Status), n.PassCount, mustJSON(passHist),
		n.OutputJSON, n.HumanSignalJSON, n.ErrorMessage,
		n.StartedAt, n.FinishedAt, n.UpdatedAt,
		n.ID, n.SourcePlanNodeID,
	)
	if err != nil {
		return err
	}
	affected := res.RowsAffected()
	if affected == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) GetStagePlanNodeByKey(ctx context.Context, activationID, nodeKey string) (domain.StagePlanNode, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, activation_id, run_id, stage_key, node_key, parent_node_key, item_index, item_key,
			item_payload_json, spec_json, batch_index, status, pass_count, pass_history_json,
			output_json, human_signal_json, error_message, started_at, finished_at, created_at, updated_at, source_plan_node_id
		FROM stage_plan_nodes WHERE activation_id = $1 AND node_key = $2`, activationID, nodeKey)
	return scanStagePlanNode(row)
}

func (s *Store) ListStagePlanNodes(ctx context.Context, activationID string) ([]domain.StagePlanNode, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, activation_id, run_id, stage_key, node_key, parent_node_key, item_index, item_key,
			item_payload_json, spec_json, batch_index, status, pass_count, pass_history_json,
			output_json, human_signal_json, error_message, started_at, finished_at, created_at, updated_at, source_plan_node_id
		FROM stage_plan_nodes WHERE activation_id = $1
		ORDER BY batch_index ASC, item_index ASC, created_at ASC`, activationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.StagePlanNode
	for rows.Next() {
		pn, err := scanStagePlanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, pn)
	}
	return out, rows.Err()
}

func (s *Store) ListStagePlanNodesByRun(ctx context.Context, runID string) ([]domain.StagePlanNode, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, activation_id, run_id, stage_key, node_key, parent_node_key, item_index, item_key,
			item_payload_json, spec_json, batch_index, status, pass_count, pass_history_json,
			output_json, human_signal_json, error_message, started_at, finished_at, created_at, updated_at, source_plan_node_id
		FROM stage_plan_nodes WHERE run_id = $1
		ORDER BY batch_index ASC, item_index ASC, created_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.StagePlanNode
	for rows.Next() {
		pn, err := scanStagePlanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, pn)
	}
	return out, rows.Err()
}

func scanStagePlanNode(sc scanner) (domain.StagePlanNode, error) {
	var n domain.StagePlanNode
	var stageKey, specJSON, status, passHistoryJSON string
	var createdAt, updatedAt time.Time
	var startedAt, finishedAt *time.Time
	err := sc.Scan(
		&n.ID, &n.ActivationID, &n.RunID, &stageKey, &n.NodeKey, &n.ParentNodeKey, &n.ItemIndex, &n.ItemKey,
		&n.ItemPayloadJSON, &specJSON, &n.BatchIndex, &status, &n.PassCount, &passHistoryJSON,
		&n.OutputJSON, &n.HumanSignalJSON, &n.ErrorMessage, &startedAt, &finishedAt, &createdAt, &updatedAt, &n.SourcePlanNodeID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return n, repo.ErrNotFound
	}
	if err != nil {
		return n, err
	}
	n.StageKey = domain.StageKey(stageKey)
	n.Status = domain.PlanNodeStatus(status)
	if specJSON != "" && specJSON != "{}" && specJSON != "null" {
		_ = json.Unmarshal([]byte(specJSON), &n.Spec)
	}
	if passHistoryJSON != "" && passHistoryJSON != "[]" && passHistoryJSON != "null" {
		_ = json.Unmarshal([]byte(passHistoryJSON), &n.PassHistory)
	}
	n.StartedAt = startedAt
	n.FinishedAt = finishedAt
	n.CreatedAt = createdAt
	n.UpdatedAt = updatedAt
	return n, nil
}
