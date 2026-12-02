package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/cases"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func jsonArray[T any](values []T) string {
	if values == nil {
		values = []T{}
	}
	return mustJSON(values)
}

// --- Human Gates ---

func (s *Store) CreateHumanGate(ctx context.Context, g domain.HumanGate) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO human_gates (
			id, task_id, run_id, node_key, attempt_id, title, summary,
			questions_json, status, resolves_agreement, created_at, resolved_at, resolved_by
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		g.ID, g.TaskID, g.RunID, g.NodeKey, g.AttemptID, g.Title, g.Summary,
		jsonArray(g.Questions), string(g.Status), g.ResolvesAgreement,
		g.CreatedAt, g.ResolvedAt, g.ResolvedBy,
	)
	return err
}

func (s *Store) UpdateHumanGate(ctx context.Context, g domain.HumanGate) error {
	res, err := s.db.Exec(ctx, `
		UPDATE human_gates SET questions_json = $1, status = $2, resolved_at = $3, resolved_by = $4
		WHERE id = $5`,
		jsonArray(g.Questions), string(g.Status), g.ResolvedAt, g.ResolvedBy, g.ID,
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

func (s *Store) GetHumanGate(ctx context.Context, id string) (domain.HumanGate, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, task_id, run_id, node_key, attempt_id, title, summary,
			questions_json, status, resolves_agreement, created_at, resolved_at, resolved_by
		FROM human_gates WHERE id = $1`, id)
	return scanHumanGate(row)
}

func (s *Store) ListHumanGatesByRun(ctx context.Context, runID string) ([]domain.HumanGate, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, task_id, run_id, node_key, attempt_id, title, summary,
			questions_json, status, resolves_agreement, created_at, resolved_at, resolved_by
		FROM human_gates WHERE run_id = $1 ORDER BY created_at DESC`, runID)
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
	var questionsJSON, status string
	var createdAt time.Time
	var resolvesAgreement bool
	var resolvedAt *time.Time
	err := sc.Scan(
		&g.ID, &g.TaskID, &g.RunID, &g.NodeKey, &g.AttemptID, &g.Title, &g.Summary,
		&questionsJSON, &status, &resolvesAgreement, &createdAt, &resolvedAt, &g.ResolvedBy,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, repo.ErrNotFound
	}
	if err != nil {
		return g, err
	}
	_ = json.Unmarshal([]byte(questionsJSON), &g.Questions)
	g.Status = domain.HumanGateStatus(status)
	g.ResolvesAgreement = resolvesAgreement
	g.CreatedAt = createdAt
	g.ResolvedAt = resolvedAt
	return g, nil
}

// --- Delivery Receipts ---

func (s *Store) CreateDeliveryReceipt(ctx context.Context, r domain.DeliveryReceipt) error {
	repoSnaps := r.RepoSnapshots
	if repoSnaps == nil {
		repoSnaps = map[string]string{}
	}
	waived := r.WaivedReviews
	if waived == nil {
		waived = []domain.WaivedReviewRecord{}
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO delivery_receipts (
			id, task_id, run_id, attempt_id, agreement_version, head_commit,
			verifiable_version, experience_entry, review_summary, change_scope_json,
			checker_results_json, checker_passed, ac_coverage_json, security_checks_json,
			found_but_untouched_json, manual_confirm_items_json, waived_reviews_json, repo_snapshots_json,
			stale, stale_reason, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
		r.ID, r.TaskID, r.RunID, r.AttemptID, r.AgreementVersion, r.HeadCommit,
		r.VerifiableVersion, r.ExperienceEntry, r.ReviewSummary, jsonArray(r.ChangeScope),
		r.CheckerResultsJSON, r.CheckerPassed, jsonArray(r.ACCoverage), jsonArray(r.SecurityChecks),
		jsonArray(r.FoundButUntouched), jsonArray(r.ManualConfirmItems), mustJSON(waived), mustJSON(repoSnaps),
		r.Stale, r.StaleReason, r.CreatedAt,
	)
	return err
}

func (s *Store) UpdateDeliveryReceipt(ctx context.Context, r domain.DeliveryReceipt) error {
	res, err := s.db.Exec(ctx, `
		UPDATE delivery_receipts SET
			ac_coverage_json = $1, stale = $2, stale_reason = $3
		WHERE id = $4`,
		jsonArray(r.ACCoverage), r.Stale, r.StaleReason, r.ID,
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

func (s *Store) GetDeliveryReceipt(ctx context.Context, id string) (domain.DeliveryReceipt, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, task_id, run_id, attempt_id, agreement_version, head_commit,
			verifiable_version, experience_entry, review_summary, change_scope_json,
			checker_results_json, checker_passed, ac_coverage_json, security_checks_json,
			found_but_untouched_json, manual_confirm_items_json, waived_reviews_json, repo_snapshots_json,
			stale, stale_reason, created_at
		FROM delivery_receipts WHERE id = $1`, id)
	return scanDeliveryReceipt(row)
}

func (s *Store) ListDeliveryReceiptsByTask(ctx context.Context, taskID string) ([]domain.DeliveryReceipt, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, task_id, run_id, attempt_id, agreement_version, head_commit,
			verifiable_version, experience_entry, review_summary, change_scope_json,
			checker_results_json, checker_passed, ac_coverage_json, security_checks_json,
			found_but_untouched_json, manual_confirm_items_json, waived_reviews_json, repo_snapshots_json,
			stale, stale_reason, created_at
		FROM delivery_receipts WHERE task_id = $1 ORDER BY created_at DESC`, taskID)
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
	var scopeJSON, acJSON, secJSON, untouchedJSON, manualJSON, waivedJSON, repoSnapsJSON string
	var createdAt time.Time
	var checkerPassed, stale bool
	err := sc.Scan(
		&r.ID, &r.TaskID, &r.RunID, &r.AttemptID, &r.AgreementVersion, &r.HeadCommit,
		&r.VerifiableVersion, &r.ExperienceEntry, &r.ReviewSummary, &scopeJSON,
		&r.CheckerResultsJSON, &checkerPassed, &acJSON, &secJSON,
		&untouchedJSON, &manualJSON, &waivedJSON, &repoSnapsJSON, &stale, &r.StaleReason, &createdAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, repo.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.CheckerPassed = checkerPassed
	r.Stale = stale
	_ = json.Unmarshal([]byte(scopeJSON), &r.ChangeScope)
	_ = json.Unmarshal([]byte(acJSON), &r.ACCoverage)
	_ = json.Unmarshal([]byte(secJSON), &r.SecurityChecks)
	_ = json.Unmarshal([]byte(untouchedJSON), &r.FoundButUntouched)
	_ = json.Unmarshal([]byte(manualJSON), &r.ManualConfirmItems)
	if waivedJSON != "" && waivedJSON != "[]" && waivedJSON != "null" {
		_ = json.Unmarshal([]byte(waivedJSON), &r.WaivedReviews)
	}
	if repoSnapsJSON != "" && repoSnapsJSON != "{}" && repoSnapsJSON != "null" {
		_ = json.Unmarshal([]byte(repoSnapsJSON), &r.RepoSnapshots)
	}
	r.CreatedAt = createdAt
	return r, nil
}

// --- Acceptance Decisions ---

func (s *Store) CreateAcceptanceDecision(ctx context.Context, d domain.AcceptanceDecision) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO acceptance_decisions (
			id, task_id, run_id, delivery_receipt_id, agreement_version, head_commit,
			outcome, reason, target_rework_node, decided_by, created_at, decided_by_user_id, confirmed_ac_ids_json, confirmed_manual_items_json
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		d.ID, d.TaskID, d.RunID, d.DeliveryReceiptID, d.AgreementVersion, d.HeadCommit,
		string(d.Outcome), d.Reason, d.TargetReworkNode, d.DecidedBy, d.CreatedAt, d.DecidedByUserID, mustJSON(d.ConfirmedACIDs), mustJSON(d.ConfirmedManualItems),
	)
	return err
}

func (s *Store) ListAcceptanceDecisionsByTask(ctx context.Context, taskID string) ([]domain.AcceptanceDecision, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, task_id, run_id, delivery_receipt_id, agreement_version, head_commit,
			outcome, reason, target_rework_node, decided_by, created_at, decided_by_user_id, confirmed_ac_ids_json, confirmed_manual_items_json
		FROM acceptance_decisions WHERE task_id = $1 ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.AcceptanceDecision
	for rows.Next() {
		var d domain.AcceptanceDecision
		var outcome string
		var createdAt time.Time
		if err := rows.Scan(
			&d.ID, &d.TaskID, &d.RunID, &d.DeliveryReceiptID, &d.AgreementVersion, &d.HeadCommit,
			&outcome, &d.Reason, &d.TargetReworkNode, &d.DecidedBy, &createdAt, &d.DecidedByUserID, &d.ConfirmedACIDs, &d.ConfirmedManualItems,
		); err != nil {
			return nil, err
		}
		d.Outcome = domain.AcceptanceOutcome(outcome)
		d.CreatedAt = createdAt
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- Knowledge Items & Context Receipts ---

const knowledgeColumns = "id, project_id, tags_json, kind, title, content, evidence_anchor, confidence, ttl_days, status, negative_feedback_count, version, expires_at, created_at, updated_at, source_type, source_task_id, source_run_id, promoted_rule_asset_id, flag_reason, reviewed_at"

// Clients use the promotion link to decide whether a rule draft can be created.
// Resolve old links on read as well, including assets archived before slug reuse.
var knowledgeReadColumns = strings.Replace(knowledgeColumns, "promoted_rule_asset_id",
	`CASE WHEN promoted_rule_asset_id <> '' AND EXISTS (
		SELECT 1 FROM harness_assets a WHERE a.id = promoted_rule_asset_id AND a.archived_at IS NOT NULL
	) THEN '' ELSE promoted_rule_asset_id END AS promoted_rule_asset_id`, 1)

func knowledgeValues(item domain.KnowledgeItem) []any {
	return []any{item.ID, item.ProjectID, jsonArray(item.Tags), string(item.Kind), item.Title, item.Content, item.EvidenceAnchor, item.Confidence, item.TTLDays, string(item.Status), item.NegativeFeedbackCount, item.Version, item.ExpiresAt, item.CreatedAt, item.UpdatedAt, item.SourceType, item.SourceTaskID, item.SourceRunID, item.PromotedRuleAssetID, item.FlagReason, item.ReviewedAt}
}

type existingKnowledgeItem struct {
	item domain.KnowledgeItem
}

func (e *existingKnowledgeItem) Error() string { return "同名知识已存在" }

func (e *existingKnowledgeItem) ExistingKnowledgeItem() domain.KnowledgeItem { return e.item }

func (s *Store) CreateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	if item.Status != domain.KnowledgeStatusCandidate {
		return s.insertKnowledgeItem(ctx, item)
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		normalize := func(title string) string {
			return cases.Fold().String(strings.Join(strings.Fields(title), " "))
		}
		title := normalize(item.Title)
		key := mustJSON([]string{item.ProjectID, string(item.Kind), title})
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", key); err != nil {
			return err
		}
		// Compare in Go so stored titles use the same Unicode case and whitespace folding as the lock key.
		rows, err := tx.Query(ctx, "SELECT id,title FROM knowledge_items WHERE project_id=$1 AND kind=$2 AND status IN ('candidate','active') ORDER BY updated_at DESC,id", item.ProjectID, item.Kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		var existingID string
		for rows.Next() {
			var id, priorTitle string
			if err := rows.Scan(&id, &priorTitle); err != nil {
				return err
			}
			if normalize(priorTitle) == title {
				existingID = id
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		store := &Store{db: tx}
		if existingID != "" {
			prior, err := store.GetKnowledgeItem(ctx, existingID)
			if err != nil {
				return err
			}
			return &existingKnowledgeItem{item: prior}
		}
		return store.insertKnowledgeItem(ctx, item)
	})
}

func (s *Store) insertKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	if item.Version <= 0 {
		item.Version = 1
	}
	if item.SourceType == "" {
		item.SourceType = "human"
	}
	_, err := s.db.Exec(ctx, "INSERT INTO knowledge_items ("+knowledgeColumns+") VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)", knowledgeValues(item)...)
	return err
}

func (s *Store) UpdateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	columns := strings.Split(knowledgeColumns, ", ")
	assignments := make([]string, 0, len(columns)-1)
	for i, column := range columns[1:] {
		assignments = append(assignments, fmt.Sprintf("%s = $%d", column, i+2))
	}
	result, err := s.db.Exec(ctx, "UPDATE knowledge_items SET "+strings.Join(assignments, ", ")+" WHERE id = $1", knowledgeValues(item)...)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) GetKnowledgeItem(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	query := "SELECT " + knowledgeReadColumns + " FROM knowledge_items WHERE id = $1"
	if _, inTransaction := s.db.(pgx.Tx); inTransaction {
		query += " FOR UPDATE"
	}
	return scanKnowledgeItem(s.db.QueryRow(ctx, query, id))
}

func (s *Store) ListKnowledgeItems(ctx context.Context, filter repo.KnowledgeFilter) ([]domain.KnowledgeItem, error) {
	var conds []string
	var args []any
	add := func(expression string, value any) {
		args = append(args, value)
		conds = append(conds, fmt.Sprintf(expression, len(args)))
	}
	switch filter.Scope {
	case "", "all":
	case "team":
		conds = append(conds, "project_id = ''")
	case "project":
		if filter.ProjectID == "" {
			return []domain.KnowledgeItem{}, nil
		}
		add("project_id = $%d", filter.ProjectID)
	case "effective":
		add("(project_id = '' OR project_id = $%d)", filter.ProjectID)
	default:
		return nil, fmt.Errorf("invalid knowledge scope %q", filter.Scope)
	}
	if len(filter.Statuses) > 0 {
		statuses := make([]string, len(filter.Statuses))
		for i, status := range filter.Statuses {
			statuses[i] = string(status)
		}
		add("status = ANY($%d)", statuses)
	}
	if len(filter.Kinds) > 0 {
		kinds := make([]string, len(filter.Kinds))
		for i, kind := range filter.Kinds {
			kinds[i] = string(kind)
		}
		add("kind = ANY($%d)", kinds)
	}
	if len(filter.Tags) > 0 {
		add("tags_json ?| $%d", filter.Tags)
	}
	query := "SELECT " + knowledgeReadColumns + " FROM knowledge_items"
	if filter.Query != "" {
		// Keep literal substring semantics for tags while giving the title/content
		// branch the exact expression covered by idx_knowledge_items_trgm.
		escaped := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(filter.Query)
		args = append(args, "%"+escaped+"%")
		pattern := fmt.Sprintf("$%d", len(args))
		textMatch := "(title || ' ' || content) ILIKE " + pattern
		query = "SELECT " + knowledgeReadColumns + " FROM (" +
			"SELECT * FROM knowledge_items WHERE " + textMatch +
			" UNION ALL SELECT * FROM knowledge_items WHERE (tags_json::text ILIKE " + pattern +
			" OR evidence_anchor ILIKE " + pattern + ")" +
			" AND NOT (" + textMatch + ")) matches"
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY updated_at DESC, id"
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.KnowledgeItem{}
	for rows.Next() {
		item, err := scanKnowledgeItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanKnowledgeItem(sc scanner) (domain.KnowledgeItem, error) {
	var item domain.KnowledgeItem
	var tagsJSON string
	err := sc.Scan(&item.ID, &item.ProjectID, &tagsJSON, &item.Kind, &item.Title, &item.Content, &item.EvidenceAnchor, &item.Confidence, &item.TTLDays, &item.Status, &item.NegativeFeedbackCount, &item.Version, &item.ExpiresAt, &item.CreatedAt, &item.UpdatedAt, &item.SourceType, &item.SourceTaskID, &item.SourceRunID, &item.PromotedRuleAssetID, &item.FlagReason, &item.ReviewedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, repo.ErrNotFound
	}
	if err != nil {
		return item, err
	}
	if err := json.Unmarshal([]byte(tagsJSON), &item.Tags); err != nil {
		return item, err
	}
	return item, nil
}

func (s *Store) CreateContextReceipt(ctx context.Context, cr domain.ContextReceipt) error {
	_, err := s.db.Exec(ctx, `INSERT INTO context_receipts (id, task_id, run_id, attempt_id, node_key, injected_items_json, created_at, searched_queries_json, read_items_json, flagged_items_json) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, cr.ID, cr.TaskID, cr.RunID, cr.AttemptID, cr.NodeKey, jsonArray(cr.InjectedItems), cr.CreatedAt, jsonArray(cr.SearchedQueries), jsonArray(cr.ReadItems), jsonArray(cr.FlaggedItems))
	return err
}

func (s *Store) ListContextReceiptsByRun(ctx context.Context, runID string) ([]domain.ContextReceipt, error) {
	rows, err := s.db.Query(ctx, `SELECT id, task_id, run_id, attempt_id, node_key, injected_items_json, created_at, searched_queries_json, read_items_json, flagged_items_json FROM context_receipts WHERE run_id = $1 ORDER BY created_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.ContextReceipt{}
	for rows.Next() {
		var cr domain.ContextReceipt
		var injected, searched, read, flagged string
		if err := rows.Scan(&cr.ID, &cr.TaskID, &cr.RunID, &cr.AttemptID, &cr.NodeKey, &injected, &cr.CreatedAt, &searched, &read, &flagged); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(injected), &cr.InjectedItems); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(searched), &cr.SearchedQueries); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(read), &cr.ReadItems); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(flagged), &cr.FlaggedItems); err != nil {
			return nil, err
		}
		out = append(out, cr)
	}
	return out, rows.Err()
}

func (s *Store) CreateKnowledgeAccessLogs(ctx context.Context, logs []domain.KnowledgeAccessLog) error {
	batch := &pgx.Batch{}
	for _, log := range logs {
		batch.Queue(`INSERT INTO knowledge_access_logs (id,project_id,task_id,run_id,attempt_id,session_id,node_key,actor,action,query,knowledge_item_id,knowledge_version,hit_count,reason,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, log.ID, log.ProjectID, log.TaskID, log.RunID, log.AttemptID, log.SessionID, log.NodeKey, log.Actor, log.Action, log.Query, log.KnowledgeItemID, log.KnowledgeVersion, log.HitCount, log.Reason, log.CreatedAt)
	}
	if batch.Len() == 0 {
		return nil
	}
	return s.db.SendBatch(ctx, batch).Close()
}

func (s *Store) ListKnowledgeAccessLogs(ctx context.Context, filter repo.KnowledgeAccessLogFilter) ([]domain.KnowledgeAccessLog, error) {
	var conds []string
	var args []any
	for _, entry := range []struct{ column, value string }{{"project_id", filter.ProjectID}, {"run_id", filter.RunID}, {"task_id", filter.TaskID}, {"knowledge_item_id", filter.KnowledgeItemID}, {"action", filter.Action}} {
		if entry.value != "" {
			args = append(args, entry.value)
			conds = append(conds, fmt.Sprintf("%s = $%d", entry.column, len(args)))
		}
	}
	if filter.Since != nil {
		args = append(args, *filter.Since)
		conds = append(conds, fmt.Sprintf("created_at >= $%d", len(args)))
	}
	query := `SELECT id,project_id,task_id,run_id,attempt_id,session_id,node_key,actor,action,query,knowledge_item_id,knowledge_version,hit_count,reason,created_at FROM knowledge_access_logs`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC, id"
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.KnowledgeAccessLog{}
	for rows.Next() {
		var log domain.KnowledgeAccessLog
		if err := rows.Scan(&log.ID, &log.ProjectID, &log.TaskID, &log.RunID, &log.AttemptID, &log.SessionID, &log.NodeKey, &log.Actor, &log.Action, &log.Query, &log.KnowledgeItemID, &log.KnowledgeVersion, &log.HitCount, &log.Reason, &log.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, log)
	}
	return out, rows.Err()
}
