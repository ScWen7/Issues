package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// LockUsers serializes account changes inside a transaction, including first-user setup.
func (s *Store) LockUsers(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, u domain.User) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO users (id, username, display_name, email, role, title, disabled, password_hash, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		u.ID, strings.ToLower(strings.TrimSpace(u.Username)), u.DisplayName, u.Email,
		string(u.Role), u.Title, u.Disabled, u.PasswordHash, u.CreatedAt, u.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateUser(ctx context.Context, u domain.User) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		res, err := tx.Exec(ctx, `
		UPDATE users SET
			display_name = $1, email = $2, role = $3, title = $4, disabled = $5, password_hash = $6, updated_at = $7
		WHERE id = $8`,
			u.DisplayName, u.Email, string(u.Role), u.Title, u.Disabled, u.PasswordHash, u.UpdatedAt, u.ID,
		)
		if err != nil {
			return err
		}
		if res.RowsAffected() == 0 {
			return repo.ErrNotFound
		}
		if u.Disabled {
			_, err = tx.Exec(ctx, `UPDATE user_runner_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, u.ID)
		}
		return err
	})
}

func (s *Store) GetUser(ctx context.Context, id string) (domain.User, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, username, display_name, email, role, title, disabled, password_hash, created_at, updated_at
		FROM users WHERE id = $1`, id)
	return scanUser(row)
}

// GetUserByUsername holds a shared row lock in the login transaction until its session is persisted.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (domain.User, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, username, display_name, email, role, title, disabled, password_hash, created_at, updated_at
		FROM users WHERE username = $1 FOR SHARE`, strings.ToLower(strings.TrimSpace(username)))
	return scanUser(row)
}

func (s *Store) ListUsers(ctx context.Context) ([]domain.User, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, username, display_name, email, role, title, disabled, password_hash, created_at, updated_at
		FROM users ORDER BY disabled ASC, CASE WHEN role = 'admin' THEN 0 ELSE 1 END, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func scanUser(sc scanner) (domain.User, error) {
	var u domain.User
	var role string
	err := sc.Scan(
		&u.ID, &u.Username, &u.DisplayName, &u.Email, &role, &u.Title, &u.Disabled,
		&u.PasswordHash, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, repo.ErrNotFound
	}
	if err != nil {
		return u, err
	}
	u.Role = domain.UserRole(role)
	return u, nil
}

func (s *Store) CreateUserSession(ctx context.Context, sess domain.UserSession) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO user_sessions (token_hash, user_id, expires_at, created_at, last_seen_at)
		VALUES ($1, $2, $3, $4, $5)`,
		sess.TokenHash, sess.UserID, sess.ExpiresAt, sess.CreatedAt, sess.LastSeenAt,
	)
	return err
}

func (s *Store) GetUserSession(ctx context.Context, tokenHash string) (domain.UserSession, error) {
	var sess domain.UserSession
	err := s.db.QueryRow(ctx, `
		SELECT token_hash, user_id, expires_at, created_at, last_seen_at
		FROM user_sessions WHERE token_hash = $1`, tokenHash).
		Scan(&sess.TokenHash, &sess.UserID, &sess.ExpiresAt, &sess.CreatedAt, &sess.LastSeenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return sess, repo.ErrNotFound
	}
	return sess, err
}

func (s *Store) TouchUserSession(ctx context.Context, tokenHash string, lastSeenAt time.Time) error {
	_, err := s.db.Exec(ctx, `UPDATE user_sessions SET last_seen_at = $1 WHERE token_hash = $2`, lastSeenAt, tokenHash)
	return err
}

func (s *Store) DeleteUserSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM user_sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *Store) DeleteUserSessionsByUser(ctx context.Context, userID string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM user_sessions WHERE user_id = $1`, userID)
	return err
}

// Serialize issuance against disabling the owner so re-enabling an account cannot revive an old token.
func (s *Store) CreateRunnerToken(ctx context.Context, tok domain.RunnerToken) error {
	res, err := s.db.Exec(ctx, `INSERT INTO user_runner_tokens (token_sha256, token_prefix, user_id, label, created_at, revoked_at)
		SELECT $1, $2, id, $4, $5, $6 FROM users WHERE id = $3 AND NOT disabled FOR SHARE`,
		tok.TokenSHA256, tok.TokenPrefix, tok.UserID, tok.Label, tok.CreatedAt, tok.RevokedAt)
	if err == nil && res.RowsAffected() == 0 {
		return repo.ErrNotFound
	}
	return err
}

func (s *Store) ListRunnerTokensByUser(ctx context.Context, userID string) ([]domain.RunnerToken, error) {
	rows, err := s.db.Query(ctx, `SELECT token_sha256, token_prefix, user_id, label, created_at, revoked_at
		FROM user_runner_tokens WHERE user_id = $1 ORDER BY created_at DESC, token_sha256`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.RunnerToken])
}

func (s *Store) RevokeRunnerToken(ctx context.Context, userID, prefixOrDigest string) error {
	res, err := s.db.Exec(ctx, `UPDATE user_runner_tokens SET revoked_at = COALESCE(revoked_at, now())
		WHERE user_id = $1 AND (token_prefix = $2 OR token_sha256 = $2)`, userID, prefixOrDigest)
	if err == nil && res.RowsAffected() == 0 {
		return repo.ErrNotFound
	}
	return err
}

func (s *Store) AuthenticateRunnerToken(ctx context.Context, rawToken string) (domain.User, domain.RunnerToken, error) {
	var u domain.User
	var tok domain.RunnerToken
	err := s.db.QueryRow(ctx, `SELECT u.id, u.username, u.display_name, u.email, u.role, u.title, u.disabled, u.created_at, u.updated_at,
		t.token_sha256, t.token_prefix, t.user_id, t.label, t.created_at, t.revoked_at
		FROM user_runner_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_sha256 = $1 AND t.revoked_at IS NULL AND NOT u.disabled`, domain.RunnerTokenDigest(rawToken)).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.Role, &u.Title, &u.Disabled, &u.CreatedAt, &u.UpdatedAt,
			&tok.TokenSHA256, &tok.TokenPrefix, &tok.UserID, &tok.Label, &tok.CreatedAt, &tok.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, tok, repo.ErrNotFound
	}
	return u, tok, err
}

func (s *Store) CreateTaskAssignmentEvent(ctx context.Context, ev domain.TaskAssignmentEvent) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO task_assignment_events (
			id, task_id, project_id, stage_key, from_assignee_id, to_assignee_id, assigned_by_id, reason, note, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		ev.ID, ev.TaskID, ev.ProjectID, string(ev.StageKey), ev.FromAssigneeID, ev.ToAssigneeID,
		ev.AssignedByID, string(ev.Reason), ev.Note, ev.CreatedAt,
	)
	return err
}

func (s *Store) ListTaskAssignmentEvents(ctx context.Context, taskID string) ([]domain.TaskAssignmentEvent, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, task_id, project_id, stage_key, from_assignee_id, to_assignee_id, assigned_by_id, reason, note, created_at
		FROM task_assignment_events WHERE task_id = $1 ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.TaskAssignmentEvent
	for rows.Next() {
		var ev domain.TaskAssignmentEvent
		var stageKey, reason string
		if err := rows.Scan(
			&ev.ID, &ev.TaskID, &ev.ProjectID, &stageKey, &ev.FromAssigneeID, &ev.ToAssigneeID,
			&ev.AssignedByID, &reason, &ev.Note, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		ev.StageKey = domain.StageKey(stageKey)
		ev.Reason = domain.AssignmentReason(reason)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) CreateNotification(ctx context.Context, n domain.Notification) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO notifications (id, user_id, task_id, project_id, kind, title, body, actor_id, read_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		n.ID, n.UserID, n.TaskID, n.ProjectID, string(n.Kind), n.Title, n.Body, n.ActorID, n.ReadAt, n.CreatedAt,
	)
	return err
}

func (s *Store) ListNotifications(ctx context.Context, userID string, unreadOnly bool, limit int) ([]domain.Notification, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	query := `
		SELECT id, user_id, task_id, project_id, kind, title, body, actor_id, read_at, created_at
		FROM notifications WHERE user_id = $1`
	if unreadOnly {
		query += ` AND read_at IS NULL`
	}
	query += ` ORDER BY created_at DESC LIMIT $2`
	rows, err := s.db.Query(ctx, query, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Notification
	for rows.Next() {
		var n domain.Notification
		var kind string
		if err := rows.Scan(
			&n.ID, &n.UserID, &n.TaskID, &n.ProjectID, &kind, &n.Title, &n.Body, &n.ActorID, &n.ReadAt, &n.CreatedAt,
		); err != nil {
			return nil, err
		}
		n.Kind = domain.NotificationKind(kind)
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) CountUnreadNotifications(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND read_at IS NULL`, userID).Scan(&n)
	return n, err
}

func (s *Store) MarkNotificationRead(ctx context.Context, userID, notificationID string, readAt time.Time) error {
	res, err := s.db.Exec(ctx, `
		UPDATE notifications SET read_at = COALESCE(read_at, $1)
		WHERE id = $2 AND user_id = $3`, readAt, notificationID, userID)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) MarkAllNotificationsRead(ctx context.Context, userID string, readAt time.Time) error {
	_, err := s.db.Exec(ctx, `
		UPDATE notifications SET read_at = $1
		WHERE user_id = $2 AND read_at IS NULL`, readAt, userID)
	return err
}
