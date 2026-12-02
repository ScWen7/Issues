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

func (s *Store) CreateChatSession(ctx context.Context, sess domain.ChatSession) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO chat_sessions (
			id, project_id, title, pinned, agent_id, model_alias, cli_provider, cli_session_id,
			promoted_task_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		sess.ID, sess.ProjectID, sess.Title, sess.Pinned, sess.AgentID, sess.ModelAlias, sess.CLIProvider,
		sess.CLISessionID, sess.PromotedTaskID, sess.CreatedAt, sess.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateChatSession(ctx context.Context, sess domain.ChatSession) error {
	res, err := s.db.Exec(ctx, `
		UPDATE chat_sessions SET
			title = $1, pinned = $2, agent_id = $3, model_alias = $4, cli_provider = $5, cli_session_id = $6,
			promoted_task_id = $7, updated_at = $8
		WHERE id = $9`,
		sess.Title, sess.Pinned, sess.AgentID, sess.ModelAlias, sess.CLIProvider, sess.CLISessionID,
		sess.PromotedTaskID, sess.UpdatedAt, sess.ID,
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

// UpdateChatSessionMeta updates only user-editable metadata columns so concurrent CLI turns never clobber renames/pins.
func (s *Store) UpdateChatSessionMeta(ctx context.Context, id string, title *string, pinned *bool, modelAlias *string, agentID *string) (domain.ChatSession, error) {
	sets := []string{"updated_at = $1"}
	args := []any{time.Now().UTC()}
	if title != nil {
		sets = append(sets, fmt.Sprintf("title = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(*title))
	}
	if pinned != nil {
		sets = append(sets, fmt.Sprintf("pinned = $%d", len(args)+1))
		args = append(args, *pinned)
	}
	if modelAlias != nil {
		sets = append(sets, fmt.Sprintf("model_alias = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(*modelAlias))
	}
	if agentID != nil {
		sets = append(sets, fmt.Sprintf("agent_id = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(*agentID))
	}
	args = append(args, id)
	res, err := s.db.Exec(ctx, `UPDATE chat_sessions SET `+strings.Join(sets, ", ")+fmt.Sprintf(` WHERE id = $%d`, len(args)), args...)
	if err != nil {
		return domain.ChatSession{}, err
	}
	n := res.RowsAffected()
	if n == 0 {
		return domain.ChatSession{}, repo.ErrNotFound
	}
	return s.GetChatSession(ctx, id)
}

// UpdateChatSessionCLI updates only the CLI resume credentials and updated_at, never touching title/pinned/promotedTaskId.
func (s *Store) UpdateChatSessionCLI(ctx context.Context, id, provider, cliSessionID string) error {
	res, err := s.db.Exec(ctx, `
		UPDATE chat_sessions SET cli_provider = $1, cli_session_id = $2, updated_at = $3
		WHERE id = $4`,
		provider, cliSessionID, time.Now().UTC(), id,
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

func (s *Store) GetChatSession(ctx context.Context, id string) (domain.ChatSession, error) {
	query := `
		SELECT id, project_id, title, pinned, agent_id, model_alias, cli_provider, cli_session_id,
			promoted_task_id, created_at, updated_at
		FROM chat_sessions WHERE id = $1`
	if _, inTx := s.db.(pgx.Tx); inTx {
		query += " FOR UPDATE"
	}
	return scanChatSession(s.db.QueryRow(ctx, query, id))
}

func (s *Store) ListChatSessions(ctx context.Context, projectID string) ([]domain.ChatSession, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if projectID != "" {
		rows, err = s.db.Query(ctx, `
			SELECT id, project_id, title, pinned, agent_id, model_alias, cli_provider, cli_session_id,
				promoted_task_id, created_at, updated_at
			FROM chat_sessions WHERE project_id = $1 ORDER BY pinned DESC, updated_at DESC`, projectID)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT id, project_id, title, pinned, agent_id, model_alias, cli_provider, cli_session_id,
				promoted_task_id, created_at, updated_at
			FROM chat_sessions ORDER BY pinned DESC, updated_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ChatSession
	for rows.Next() {
		sess, err := scanChatSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *Store) DeleteChatSession(ctx context.Context, id string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM chat_sessions WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func scanChatSession(sc scanner) (domain.ChatSession, error) {
	var sess domain.ChatSession
	var pinned bool
	var createdAt, updatedAt time.Time
	err := sc.Scan(
		&sess.ID, &sess.ProjectID, &sess.Title, &pinned, &sess.AgentID, &sess.ModelAlias,
		&sess.CLIProvider, &sess.CLISessionID, &sess.PromotedTaskID,
		&createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return sess, repo.ErrNotFound
	}
	if err != nil {
		return sess, err
	}
	sess.Pinned = pinned
	sess.CreatedAt = createdAt
	sess.UpdatedAt = updatedAt
	return sess, nil
}

type userTurnContext struct {
	WorkspacePath string            `json:"workspacePath"`
	Steps         []domain.ChatStep `json:"steps,omitempty"`
}

func chatStepsJSON(m domain.ChatMessage) string {
	if m.Role == "user" && m.WorkspacePath != "" {
		return mustJSON(userTurnContext{WorkspacePath: m.WorkspacePath, Steps: m.Steps})
	}
	if len(m.Steps) == 0 {
		return "[]"
	}
	return mustJSON(m.Steps)
}

func (s *Store) CreateChatMessage(ctx context.Context, m domain.ChatMessage) error {
	if m.Version <= 0 {
		m.Version = 1
	}
	stepsJSON := chatStepsJSON(m)
	usageJSON := ""
	if len(m.Usage) > 0 {
		usageJSON = mustJSON(m.Usage)
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO chat_messages (
			id, session_id, role, content, steps_json, usage_json, model_alias, provider, model,
			status, error_message, duration_ms, version, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		m.ID, m.SessionID, m.Role, m.Content, stepsJSON, usageJSON, m.ModelAlias, m.Provider, m.Model,
		string(m.Status), m.ErrorMessage, m.DurationMS, m.Version, m.CreatedAt,
	)
	return err
}

func (s *Store) UpdateChatMessage(ctx context.Context, m domain.ChatMessage) error {
	if m.Version <= 0 {
		m.Version = 1
	}
	stepsJSON := chatStepsJSON(m)
	usageJSON := ""
	if len(m.Usage) > 0 {
		usageJSON = mustJSON(m.Usage)
	}
	res, err := s.db.Exec(ctx, `
		UPDATE chat_messages SET
			content = $1, steps_json = $2, usage_json = $3, model_alias = $4, provider = $5, model = $6,
			status = $7, error_message = $8, duration_ms = $9, version = $10
		WHERE id = $11`,
		m.Content, stepsJSON, usageJSON, m.ModelAlias, m.Provider, m.Model,
		string(m.Status), m.ErrorMessage, m.DurationMS, m.Version, m.ID,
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

func (s *Store) DeleteChatMessage(ctx context.Context, sessionID, messageID string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM chat_messages WHERE id = $1 AND session_id = $2`, messageID, sessionID)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) ListChatMessages(ctx context.Context, sessionID string) ([]domain.ChatMessage, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, session_id, role, content, steps_json, usage_json, model_alias, provider, model,
			status, error_message, duration_ms, version, created_at
		FROM chat_messages WHERE session_id = $1 ORDER BY created_at ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ChatMessage
	for rows.Next() {
		var m domain.ChatMessage
		var status, stepsJSON, usageJSON string
		var createdAt time.Time
		if err := rows.Scan(
			&m.ID, &m.SessionID, &m.Role, &m.Content, &stepsJSON, &usageJSON,
			&m.ModelAlias, &m.Provider, &m.Model, &status, &m.ErrorMessage,
			&m.DurationMS, &m.Version, &createdAt,
		); err != nil {
			return nil, err
		}
		m.Status = domain.ChatMessageStatus(status)
		if m.Role == "user" && strings.HasPrefix(stepsJSON, "{") {
			var turn userTurnContext
			if err := json.Unmarshal([]byte(stepsJSON), &turn); err != nil {
				return nil, err
			}
			m.WorkspacePath, m.Steps = turn.WorkspacePath, turn.Steps
		} else if stepsJSON != "" && stepsJSON != "[]" {
			_ = json.Unmarshal([]byte(stepsJSON), &m.Steps)
		}
		if usageJSON != "" {
			_ = json.Unmarshal([]byte(usageJSON), &m.Usage)
		}
		m.CreatedAt = createdAt
		out = append(out, m)
	}
	return out, rows.Err()
}
