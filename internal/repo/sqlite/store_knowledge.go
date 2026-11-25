package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// --- Human Gates ---

func (s *Store) CreateHumanGate(ctx context.Context, g domain.HumanGate) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO human_gates (
			id, task_id, run_id, node_key, attempt_id, title, summary,
			questions_json, status, resolves_agreement, created_at, resolved_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.TaskID, g.RunID, g.NodeKey, g.AttemptID, g.Title, g.Summary,
		mustJSON(g.Questions), string(g.Status), boolToInt(g.ResolvesAgreement),
		formatTime(g.CreatedAt), formatNullTime(g.ResolvedAt),
	)
	return err
}

func (s *Store) UpdateHumanGate(ctx context.Context, g domain.HumanGate) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE human_gates SET questions_json = ?, status = ?, resolved_at = ?
		WHERE id = ?`,
		mustJSON(g.Questions), string(g.Status), formatNullTime(g.ResolvedAt), g.ID,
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

func (s *Store) GetHumanGate(ctx context.Context, id string) (domain.HumanGate, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, task_id, run_id, node_key, attempt_id, title, summary,
			questions_json, status, resolves_agreement, created_at, resolved_at
		FROM human_gates WHERE id = ?`, id)
	return scanHumanGate(row)
}

func (s *Store) ListHumanGatesByRun(ctx context.Context, runID string) ([]domain.HumanGate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, node_key, attempt_id, title, summary,
			questions_json, status, resolves_agreement, created_at, resolved_at
		FROM human_gates WHERE run_id = ? ORDER BY created_at DESC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.HumanGate
	for rows.Next() {
		g, err := scanHumanGate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func scanHumanGate(sc scanner) (domain.HumanGate, error) {
	var g domain.HumanGate
	var questionsJSON, status, createdAt string
	var resolvesAgreement int
	var resolvedAt sql.NullString
	err := sc.Scan(
		&g.ID, &g.TaskID, &g.RunID, &g.NodeKey, &g.AttemptID, &g.Title, &g.Summary,
		&questionsJSON, &status, &resolvesAgreement, &createdAt, &resolvedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return g, repo.ErrNotFound
	}
	if err != nil {
		return g, err
	}
	_ = json.Unmarshal([]byte(questionsJSON), &g.Questions)
	g.Status = domain.HumanGateStatus(status)
	g.ResolvesAgreement = resolvesAgreement != 0
	g.CreatedAt = parseTime(createdAt)
	g.ResolvedAt = parseNullTime(resolvedAt)
	return g, nil
}

// --- Delivery Receipts ---

func (s *Store) CreateDeliveryReceipt(ctx context.Context, r domain.DeliveryReceipt) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO delivery_receipts (
			id, task_id, run_id, attempt_id, agreement_version, head_commit,
			verifiable_version, experience_entry, review_summary, change_scope_json,
			checker_results_json, checker_passed, ac_coverage_json, security_checks_json,
			found_but_untouched_json, manual_confirm_items_json, stale, stale_reason, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TaskID, r.RunID, r.AttemptID, r.AgreementVersion, r.HeadCommit,
		r.VerifiableVersion, r.ExperienceEntry, r.ReviewSummary, mustJSON(r.ChangeScope),
		r.CheckerResultsJSON, boolToInt(r.CheckerPassed), mustJSON(r.ACCoverage), mustJSON(r.SecurityChecks),
		mustJSON(r.FoundButUntouched), mustJSON(r.ManualConfirmItems), boolToInt(r.Stale), r.StaleReason, formatTime(r.CreatedAt),
	)
	return err
}

func (s *Store) UpdateDeliveryReceipt(ctx context.Context, r domain.DeliveryReceipt) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE delivery_receipts SET
			ac_coverage_json = ?, stale = ?, stale_reason = ?
		WHERE id = ?`,
		mustJSON(r.ACCoverage), boolToInt(r.Stale), r.StaleReason, r.ID,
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

func (s *Store) GetDeliveryReceipt(ctx context.Context, id string) (domain.DeliveryReceipt, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, task_id, run_id, attempt_id, agreement_version, head_commit,
			verifiable_version, experience_entry, review_summary, change_scope_json,
			checker_results_json, checker_passed, ac_coverage_json, security_checks_json,
			found_but_untouched_json, manual_confirm_items_json, stale, stale_reason, created_at
		FROM delivery_receipts WHERE id = ?`, id)
	return scanDeliveryReceipt(row)
}

func (s *Store) ListDeliveryReceiptsByTask(ctx context.Context, taskID string) ([]domain.DeliveryReceipt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, attempt_id, agreement_version, head_commit,
			verifiable_version, experience_entry, review_summary, change_scope_json,
			checker_results_json, checker_passed, ac_coverage_json, security_checks_json,
			found_but_untouched_json, manual_confirm_items_json, stale, stale_reason, created_at
		FROM delivery_receipts WHERE task_id = ? ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.DeliveryReceipt
	for rows.Next() {
		r, err := scanDeliveryReceipt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) MarkDeliveryReceiptsStale(ctx context.Context, taskID string, currentAgreementVersion int, currentHeadCommit string, reason string) error {
	receipts, err := s.ListDeliveryReceiptsByTask(ctx, taskID)
	if err != nil {
		return err
	}
	for _, r := range receipts {
		stale, evalReason := r.EvaluateStale(currentAgreementVersion, currentHeadCommit)
		if !stale {
			continue
		}
		if reason != "" {
			evalReason = reason
		}
		r.Stale = true
		r.StaleReason = evalReason
		for i := range r.ACCoverage {
			if r.ACCoverage[i].Status == domain.ACStatusVerified && r.ACCoverage[i].VerifiedInVersion < currentAgreementVersion {
				r.ACCoverage[i].Status = domain.ACStatusStale
			}
		}
		if err := s.UpdateDeliveryReceipt(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func scanDeliveryReceipt(sc scanner) (domain.DeliveryReceipt, error) {
	var r domain.DeliveryReceipt
	var scopeJSON, acJSON, secJSON, untouchedJSON, manualJSON, createdAt string
	var checkerPassed, stale int
	err := sc.Scan(
		&r.ID, &r.TaskID, &r.RunID, &r.AttemptID, &r.AgreementVersion, &r.HeadCommit,
		&r.VerifiableVersion, &r.ExperienceEntry, &r.ReviewSummary, &scopeJSON,
		&r.CheckerResultsJSON, &checkerPassed, &acJSON, &secJSON,
		&untouchedJSON, &manualJSON, &stale, &r.StaleReason, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return r, repo.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.CheckerPassed = checkerPassed != 0
	r.Stale = stale != 0
	_ = json.Unmarshal([]byte(scopeJSON), &r.ChangeScope)
	_ = json.Unmarshal([]byte(acJSON), &r.ACCoverage)
	_ = json.Unmarshal([]byte(secJSON), &r.SecurityChecks)
	_ = json.Unmarshal([]byte(untouchedJSON), &r.FoundButUntouched)
	_ = json.Unmarshal([]byte(manualJSON), &r.ManualConfirmItems)
	r.CreatedAt = parseTime(createdAt)
	return r, nil
}

// --- Acceptance Decisions ---

func (s *Store) CreateAcceptanceDecision(ctx context.Context, d domain.AcceptanceDecision) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO acceptance_decisions (
			id, task_id, run_id, delivery_receipt_id, agreement_version, head_commit,
			outcome, reason, target_rework_node, decided_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.TaskID, d.RunID, d.DeliveryReceiptID, d.AgreementVersion, d.HeadCommit,
		string(d.Outcome), d.Reason, d.TargetReworkNode, d.DecidedBy, formatTime(d.CreatedAt),
	)
	return err
}

func (s *Store) ListAcceptanceDecisionsByTask(ctx context.Context, taskID string) ([]domain.AcceptanceDecision, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, delivery_receipt_id, agreement_version, head_commit,
			outcome, reason, target_rework_node, decided_by, created_at
		FROM acceptance_decisions WHERE task_id = ? ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.AcceptanceDecision
	for rows.Next() {
		var d domain.AcceptanceDecision
		var outcome, createdAt string
		if err := rows.Scan(
			&d.ID, &d.TaskID, &d.RunID, &d.DeliveryReceiptID, &d.AgreementVersion, &d.HeadCommit,
			&outcome, &d.Reason, &d.TargetReworkNode, &d.DecidedBy, &createdAt,
		); err != nil {
			return nil, err
		}
		d.Outcome = domain.AcceptanceOutcome(outcome)
		d.CreatedAt = parseTime(createdAt)
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- Knowledge Items & Context Receipts ---

func (s *Store) CreateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	if item.Version <= 0 {
		item.Version = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO knowledge_items (
			id, project_id, repo, tags_json, kind, title, content, evidence_anchor,
			confidence, ttl_days, status, negative_feedback_count, version, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.ProjectID, item.Repo, mustJSON(item.Tags), string(item.Kind),
		item.Title, item.Content, item.EvidenceAnchor, item.Confidence, item.TTLDays,
		string(item.Status), item.NegativeFeedbackCount, item.Version,
		formatNullTime(item.ExpiresAt), formatTime(item.CreatedAt), formatTime(item.UpdatedAt),
	)
	return err
}

func (s *Store) UpdateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE knowledge_items SET
			repo = ?, tags_json = ?, kind = ?, title = ?, content = ?, evidence_anchor = ?,
			confidence = ?, ttl_days = ?, status = ?, negative_feedback_count = ?,
			version = ?, expires_at = ?, updated_at = ?
		WHERE id = ?`,
		item.Repo, mustJSON(item.Tags), string(item.Kind), item.Title, item.Content, item.EvidenceAnchor,
		item.Confidence, item.TTLDays, string(item.Status), item.NegativeFeedbackCount,
		item.Version, formatNullTime(item.ExpiresAt), formatTime(item.UpdatedAt), item.ID,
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

func (s *Store) GetKnowledgeItem(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, project_id, repo, tags_json, kind, title, content, evidence_anchor,
			confidence, ttl_days, status, negative_feedback_count, version, expires_at, created_at, updated_at
		FROM knowledge_items WHERE id = ?`, id)
	return scanKnowledgeItem(row)
}

func (s *Store) ListKnowledgeItems(ctx context.Context, filter repo.KnowledgeFilter) ([]domain.KnowledgeItem, error) {
	var conds []string
	var args []any
	if filter.ProjectID != "" {
		conds = append(conds, "project_id = ?")
		args = append(args, filter.ProjectID)
	}
	if filter.Repo != "" {
		conds = append(conds, "(repo = '' OR repo = ?)")
		args = append(args, filter.Repo)
	}
	if len(filter.Statuses) > 0 {
		ph := make([]string, len(filter.Statuses))
		for i, st := range filter.Statuses {
			ph[i] = "?"
			args = append(args, string(st))
		}
		conds = append(conds, "status IN ("+strings.Join(ph, ",")+")")
	}
	q := `SELECT id, project_id, repo, tags_json, kind, title, content, evidence_anchor,
			confidence, ttl_days, status, negative_feedback_count, version, expires_at, created_at, updated_at
		FROM knowledge_items`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY confidence DESC, updated_at DESC"

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItem(rows)
		if err != nil {
			return nil, err
		}
		if len(filter.Tags) > 0 {
			matched := false
			for _, want := range filter.Tags {
				if slices.Contains(item.Tags, want) {
					matched = true
					break
				}
			}
			if !matched && len(item.Tags) > 0 {
				continue
			}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanKnowledgeItem(sc scanner) (domain.KnowledgeItem, error) {
	var item domain.KnowledgeItem
	var tagsJSON, kind, status, createdAt, updatedAt string
	var expiresAt sql.NullString
	err := sc.Scan(
		&item.ID, &item.ProjectID, &item.Repo, &tagsJSON, &kind, &item.Title, &item.Content, &item.EvidenceAnchor,
		&item.Confidence, &item.TTLDays, &status, &item.NegativeFeedbackCount, &item.Version,
		&expiresAt, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return item, repo.ErrNotFound
	}
	if err != nil {
		return item, err
	}
	_ = json.Unmarshal([]byte(tagsJSON), &item.Tags)
	item.Kind = domain.KnowledgeKind(kind)
	item.Status = domain.KnowledgeStatus(status)
	item.ExpiresAt = parseNullTime(expiresAt)
	item.CreatedAt = parseTime(createdAt)
	item.UpdatedAt = parseTime(updatedAt)
	return item, nil
}

func (s *Store) CreateContextReceipt(ctx context.Context, cr domain.ContextReceipt) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO context_receipts (id, task_id, run_id, attempt_id, node_key, injected_items_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		cr.ID, cr.TaskID, cr.RunID, cr.AttemptID, cr.NodeKey, mustJSON(cr.InjectedItems), formatTime(cr.CreatedAt),
	)
	return err
}

func (s *Store) ListContextReceiptsByRun(ctx context.Context, runID string) ([]domain.ContextReceipt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, run_id, attempt_id, node_key, injected_items_json, created_at
		FROM context_receipts WHERE run_id = ? ORDER BY created_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ContextReceipt
	for rows.Next() {
		var cr domain.ContextReceipt
		var itemsJSON, createdAt string
		if err := rows.Scan(&cr.ID, &cr.TaskID, &cr.RunID, &cr.AttemptID, &cr.NodeKey, &itemsJSON, &createdAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(itemsJSON), &cr.InjectedItems)
		cr.CreatedAt = parseTime(createdAt)
		out = append(out, cr)
	}
	return out, rows.Err()
}
