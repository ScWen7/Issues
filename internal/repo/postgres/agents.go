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

func (s *Store) CreateAgent(ctx context.Context, a domain.Agent) error {
	extra := a.ExtraArgs
	if extra == nil {
		extra = []string{}
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO agents (
			id, project_id, name, role, model_alias, provider, model, thinking_level, system_prompt,
			sandbox_mode, allow_platform_tools, extra_args_json, built_in, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		a.ID, a.ProjectID, a.Name, a.Role, a.ModelAlias, a.Provider, a.Model, a.ThinkingLevel, a.SystemPrompt,
		a.SandboxMode, a.AllowPlatformTools, mustJSON(extra), a.BuiltIn,
		a.CreatedAt, a.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateAgent(ctx context.Context, a domain.Agent) error {
	extra := a.ExtraArgs
	if extra == nil {
		extra = []string{}
	}
	res, err := s.db.Exec(ctx, `
		UPDATE agents SET
			project_id = $1, name = $2, role = $3, model_alias = $4, provider = $5, model = $6, thinking_level = $7, system_prompt = $8,
			sandbox_mode = $9, allow_platform_tools = $10, extra_args_json = $11, updated_at = $12
		WHERE id = $13`,
		a.ProjectID, a.Name, a.Role, a.ModelAlias, a.Provider, a.Model, a.ThinkingLevel, a.SystemPrompt,
		a.SandboxMode, a.AllowPlatformTools, mustJSON(extra), a.UpdatedAt, a.ID,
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

func (s *Store) GetAgent(ctx context.Context, id string) (domain.Agent, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, project_id, name, role, model_alias, provider, model, thinking_level, system_prompt,
			sandbox_mode, allow_platform_tools, extra_args_json, built_in, created_at, updated_at
		FROM agents WHERE id = $1`, id)
	return scanAgent(row)
}

// ListAgents returns project-scoped agents (when projectID != "") together with global agents,
// ordered with project-specific agents first, then built-ins and creation order.
func (s *Store) ListAgents(ctx context.Context, projectID string) ([]domain.Agent, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.Query(ctx, `
			SELECT id, project_id, name, role, model_alias, provider, model, thinking_level, system_prompt,
				sandbox_mode, allow_platform_tools, extra_args_json, built_in, created_at, updated_at
			FROM agents WHERE project_id = $1 OR project_id = ''
			ORDER BY CASE WHEN project_id != '' THEN 0 ELSE 1 END, built_in DESC, created_at ASC`, projectID)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT id, project_id, name, role, model_alias, provider, model, thinking_level, system_prompt,
				sandbox_mode, allow_platform_tools, extra_args_json, built_in, created_at, updated_at
			FROM agents ORDER BY CASE WHEN project_id != '' THEN 0 ELSE 1 END, built_in DESC, created_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	a, err := s.GetAgent(ctx, id)
	if err != nil {
		return err
	}
	if a.BuiltIn {
		return fmt.Errorf("不能删除内置 Agent %q", id)
	}
	res, err := s.db.Exec(ctx, `DELETE FROM agents WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func scanAgent(sc scanner) (domain.Agent, error) {
	var a domain.Agent
	var allowTools, builtIn bool
	var extraJSON string
	var createdAt, updatedAt time.Time
	err := sc.Scan(
		&a.ID, &a.ProjectID, &a.Name, &a.Role, &a.ModelAlias, &a.Provider, &a.Model, &a.ThinkingLevel, &a.SystemPrompt,
		&a.SandboxMode, &allowTools, &extraJSON, &builtIn, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, repo.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.AllowPlatformTools = allowTools
	a.BuiltIn = builtIn
	if extraJSON != "" && extraJSON != "[]" {
		_ = json.Unmarshal([]byte(extraJSON), &a.ExtraArgs)
	}
	a.CreatedAt = createdAt
	a.UpdatedAt = updatedAt
	return a, nil
}
