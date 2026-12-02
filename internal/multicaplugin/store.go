package multicaplugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

var ErrNotFound = errors.New("governance record not found")

const pluginSchemaSQL = `
CREATE TABLE IF NOT EXISTS plugin_issues (
	issue_id TEXT PRIMARY KEY,
	identifier TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	project_id TEXT NOT NULL DEFAULT '',
	multica_status TEXT NOT NULL DEFAULT '',
	revision INTEGER NOT NULL DEFAULT 0,
	last_checked_revision INTEGER NOT NULL DEFAULT 0,
	repo_path TEXT NOT NULL DEFAULT '',
	base_ref TEXT NOT NULL DEFAULT '',
	prd_version INTEGER NOT NULL DEFAULT 0,
	tech_plan_version INTEGER NOT NULL DEFAULT 0,
	stage_sops_json TEXT NOT NULL DEFAULT '{}',
	active_run_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plugin_artifact_drafts (
	issue_id TEXT NOT NULL,
	artifact_type TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL DEFAULT '',
	content_hash TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'agent_draft',
	author TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY(issue_id, artifact_type)
);

CREATE TABLE IF NOT EXISTS plugin_sop_evidence (
	issue_id TEXT NOT NULL,
	stage TEXT NOT NULL,
	sop_id TEXT NOT NULL DEFAULT '',
	evidence_json TEXT NOT NULL DEFAULT '[]',
	updated_at TEXT NOT NULL,
	PRIMARY KEY(issue_id, stage)
);

CREATE TABLE IF NOT EXISTS plugin_artifact_versions (
	id TEXT PRIMARY KEY,
	issue_id TEXT NOT NULL,
	artifact_type TEXT NOT NULL,
	version INTEGER NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL DEFAULT '',
	content_hash TEXT NOT NULL DEFAULT '',
	frozen_by TEXT NOT NULL DEFAULT '',
	stale INTEGER NOT NULL DEFAULT 0,
	stale_reason TEXT NOT NULL DEFAULT '',
	bound_prd_version INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	UNIQUE(issue_id, artifact_type, version)
);
CREATE INDEX IF NOT EXISTS idx_pav_issue_type ON plugin_artifact_versions(issue_id, artifact_type, version DESC);

CREATE TABLE IF NOT EXISTS plugin_verification_runs (
	id TEXT PRIMARY KEY,
	issue_id TEXT NOT NULL,
	status TEXT NOT NULL,
	trigger_src TEXT NOT NULL DEFAULT '',
	entry_revision INTEGER NOT NULL DEFAULT 0,
	prd_version INTEGER NOT NULL DEFAULT 0,
	tech_plan_version INTEGER NOT NULL DEFAULT 0,
	repo_path TEXT NOT NULL DEFAULT '',
	base_ref TEXT NOT NULL DEFAULT '',
	head_commit TEXT NOT NULL DEFAULT '',
	checker_passed INTEGER NOT NULL DEFAULT 0,
	checker_report_json TEXT NOT NULL DEFAULT '',
	diff_snippet TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	finished_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_pvr_issue ON plugin_verification_runs(issue_id, started_at DESC);

CREATE TABLE IF NOT EXISTS plugin_delivery_receipts (
	id TEXT PRIMARY KEY,
	issue_id TEXT NOT NULL,
	run_id TEXT NOT NULL DEFAULT '',
	prd_version INTEGER NOT NULL DEFAULT 0,
	tech_plan_version INTEGER NOT NULL DEFAULT 0,
	commit_sha TEXT NOT NULL DEFAULT '',
	verdict TEXT NOT NULL DEFAULT '',
	accepted INTEGER NOT NULL DEFAULT 0,
	accepted_by TEXT NOT NULL DEFAULT '',
	accepted_at TEXT,
	reject_reason TEXT NOT NULL DEFAULT '',
	stale INTEGER NOT NULL DEFAULT 0,
	stale_reason TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	checker_report_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_pdr_issue ON plugin_delivery_receipts(issue_id, created_at DESC);
`

// LedgerStore persists Multica-keyed governance state in SQLite.
type LedgerStore struct {
	db *sql.DB
	// Close cancels and drains verification workers before closing their database.
	workerMu      sync.Mutex
	workers       sync.WaitGroup
	workerCtx     context.Context
	cancelWorkers context.CancelFunc
}

// OpenLedgerStore opens (or creates) the SQLite database and applies the governance schema + migrations.
func OpenLedgerStore(ctx context.Context, dbPath string) (*LedgerStore, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create ledger dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite ledger: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
	}
	if _, err := db.ExecContext(ctx, pluginSchemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply governance ledger schema: %w", err)
	}
	// Idempotent additive migrations for existing local SQLite databases.
	migrations := []string{
		"ALTER TABLE plugin_issues ADD COLUMN revision INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE plugin_issues ADD COLUMN last_checked_revision INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE plugin_verification_runs ADD COLUMN entry_revision INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE plugin_verification_runs ADD COLUMN diff_snippet TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE plugin_verification_runs ADD COLUMN summary TEXT NOT NULL DEFAULT ''",
	}
	for _, stmt := range migrations {
		if _, mErr := db.ExecContext(ctx, stmt); mErr != nil && !strings.Contains(strings.ToLower(mErr.Error()), "duplicate column") {
			_ = db.Close()
			return nil, fmt.Errorf("migrate ledger schema (%s): %w", stmt, mErr)
		}
	}
	workerCtx, cancel := context.WithCancel(context.Background())
	return &LedgerStore{db: db, workerCtx: workerCtx, cancelWorkers: cancel}, nil
}

func (s *LedgerStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.workerMu.Lock()
	s.cancelWorkers()
	s.workerMu.Unlock()
	s.workers.Wait()
	return s.db.Close()
}

func (s *LedgerStore) UpsertIssue(ctx context.Context, item GovernedIssue) error {
	if len(item.StageSOPs) == 0 {
		item.StageSOPs = DefaultStageSOPSelection()
	}
	sopsRaw, _ := json.Marshal(item.StageSOPs)
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	item.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
INSERT INTO plugin_issues (
	issue_id, identifier, title, workspace_id, project_id, multica_status,
	revision, last_checked_revision, repo_path, base_ref, prd_version, tech_plan_version,
	stage_sops_json, active_run_id, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(issue_id) DO UPDATE SET
	identifier = CASE WHEN excluded.identifier <> '' THEN excluded.identifier ELSE plugin_issues.identifier END,
	title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE plugin_issues.title END,
	workspace_id = CASE WHEN excluded.workspace_id <> '' THEN excluded.workspace_id ELSE plugin_issues.workspace_id END,
	project_id = CASE WHEN excluded.project_id <> '' THEN excluded.project_id ELSE plugin_issues.project_id END,
	multica_status = CASE WHEN excluded.multica_status <> '' THEN excluded.multica_status ELSE plugin_issues.multica_status END,
	revision = CASE WHEN excluded.revision > 0 THEN excluded.revision ELSE plugin_issues.revision END,
	last_checked_revision = MAX(plugin_issues.last_checked_revision, excluded.last_checked_revision),
	repo_path = CASE WHEN excluded.repo_path <> '' THEN excluded.repo_path ELSE plugin_issues.repo_path END,
	base_ref = CASE WHEN excluded.base_ref <> '' THEN excluded.base_ref ELSE plugin_issues.base_ref END,
	prd_version = excluded.prd_version,
	tech_plan_version = excluded.tech_plan_version,
	stage_sops_json = excluded.stage_sops_json,
	updated_at = excluded.updated_at
`,
		item.IssueID, item.Identifier, item.Title, item.WorkspaceID, item.ProjectID, item.MulticaStatus,
		item.Revision, item.LastCheckedRevision, item.RepoPath, item.BaseRef, item.PRDVersion, item.TechPlanVersion,
		string(sopsRaw), item.ActiveRunID, item.CreatedAt.Format(time.RFC3339Nano), item.UpdatedAt.Format(time.RFC3339Nano),
	)
	return err
}

// TryClaimAutoCheck atomically claims an auto_check run for (issueID, revision)
// so duplicate status_changed deliveries cannot spawn concurrent checks for the same entry.
func (s *LedgerStore) TryClaimAutoCheck(ctx context.Context, issueID string, revision int64) (bool, error) {
	if revision <= 0 {
		return true, nil
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE plugin_issues
SET last_checked_revision = ?
WHERE issue_id = ? AND last_checked_revision < ?`, revision, issueID, revision)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *LedgerStore) GetIssue(ctx context.Context, issueID string) (GovernedIssue, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT issue_id, identifier, title, workspace_id, project_id, multica_status,
	revision, last_checked_revision, repo_path, base_ref, prd_version, tech_plan_version,
	stage_sops_json, active_run_id, created_at, updated_at
FROM plugin_issues WHERE issue_id = ?`, issueID)
	return scanGovernedIssue(row)
}

func (s *LedgerStore) ListIssues(ctx context.Context) ([]GovernedIssue, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT issue_id, identifier, title, workspace_id, project_id, multica_status,
	revision, last_checked_revision, repo_path, base_ref, prd_version, tech_plan_version,
	stage_sops_json, active_run_id, created_at, updated_at
FROM plugin_issues ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GovernedIssue
	for rows.Next() {
		item, err := scanGovernedIssue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanGovernedIssue(rs rowScanner) (GovernedIssue, error) {
	var item GovernedIssue
	var sopsRaw, createdStr, updatedStr string
	err := rs.Scan(
		&item.IssueID, &item.Identifier, &item.Title, &item.WorkspaceID, &item.ProjectID, &item.MulticaStatus,
		&item.Revision, &item.LastCheckedRevision, &item.RepoPath, &item.BaseRef, &item.PRDVersion, &item.TechPlanVersion,
		&sopsRaw, &item.ActiveRunID, &createdStr, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return GovernedIssue{}, ErrNotFound
	}
	if err != nil {
		return GovernedIssue{}, err
	}
	item.StageSOPs = DefaultStageSOPSelection()
	if sopsRaw != "" {
		var parsed map[string]string
		if json.Unmarshal([]byte(sopsRaw), &parsed) == nil {
			for k, v := range parsed {
				if v != "" {
					item.StageSOPs[k] = v
				}
			}
		}
	}
	item.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	item.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return item, nil
}

func (s *LedgerStore) UpsertDraft(ctx context.Context, d ArtifactDraft) error {
	if d.UpdatedAt.IsZero() {
		d.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO plugin_artifact_drafts (issue_id, artifact_type, summary, content, content_hash, source, author, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(issue_id, artifact_type) DO UPDATE SET
	summary = excluded.summary,
	content = excluded.content,
	content_hash = excluded.content_hash,
	source = excluded.source,
	author = excluded.author,
	updated_at = excluded.updated_at`,
		d.IssueID, string(d.ArtifactType), d.Summary, d.Content, d.ContentHash, d.Source, d.Author, d.UpdatedAt.Format(time.RFC3339Nano),
	)
	return err
}

func (s *LedgerStore) GetDraft(ctx context.Context, issueID string, artType ArtifactType) (*ArtifactDraft, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT issue_id, artifact_type, summary, content, content_hash, source, author, updated_at
FROM plugin_artifact_drafts WHERE issue_id = ? AND artifact_type = ?`, issueID, string(artType))
	var d ArtifactDraft
	var tStr, upd string
	err := row.Scan(&d.IssueID, &tStr, &d.Summary, &d.Content, &d.ContentHash, &d.Source, &d.Author, &upd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.ArtifactType = ArtifactType(tStr)
	d.UpdatedAt, _ = time.Parse(time.RFC3339Nano, upd)
	return &d, nil
}

func (s *LedgerStore) DeleteDraft(ctx context.Context, issueID string, artType ArtifactType) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM plugin_artifact_drafts WHERE issue_id = ? AND artifact_type = ?`, issueID, string(artType))
	return err
}

func (s *LedgerStore) UpsertSOPEvidence(ctx context.Context, issueID, stage, sopID string, items []ChecklistEvidenceItem) error {
	raw, _ := json.Marshal(items)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO plugin_sop_evidence (issue_id, stage, sop_id, evidence_json, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(issue_id, stage) DO UPDATE SET
	sop_id = excluded.sop_id,
	evidence_json = excluded.evidence_json,
	updated_at = excluded.updated_at`,
		issueID, stage, sopID, string(raw), time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *LedgerStore) ListSOPEvidence(ctx context.Context, issueID string) (map[string][]ChecklistEvidenceItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT stage, evidence_json FROM plugin_sop_evidence WHERE issue_id = ?`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]ChecklistEvidenceItem)
	for rows.Next() {
		var stage, raw string
		if err := rows.Scan(&stage, &raw); err != nil {
			return nil, err
		}
		var items []ChecklistEvidenceItem
		if json.Unmarshal([]byte(raw), &items) == nil {
			out[stage] = items
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *LedgerStore) InsertArtifactVersion(ctx context.Context, v ArtifactVersion) error {
	if v.CreatedAt.IsZero() {
		v.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO plugin_artifact_versions (
	id, issue_id, artifact_type, version, summary, content, content_hash,
	frozen_by, stale, stale_reason, bound_prd_version, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.IssueID, string(v.ArtifactType), v.Version, v.Summary, v.Content, v.ContentHash,
		v.FrozenBy, boolToInt(v.Stale), v.StaleReason, v.BoundPRDVer, v.CreatedAt.Format(time.RFC3339Nano),
	)
	return err
}

func (s *LedgerStore) ListArtifactVersions(ctx context.Context, issueID string, artType ArtifactType) ([]ArtifactVersion, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, issue_id, artifact_type, version, summary, content, content_hash,
	frozen_by, stale, stale_reason, bound_prd_version, created_at
FROM plugin_artifact_versions
WHERE issue_id = ? AND artifact_type = ?
ORDER BY version DESC`, issueID, string(artType))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtifactVersion
	for rows.Next() {
		var v ArtifactVersion
		var tStr, createdStr string
		var staleInt int
		if err := rows.Scan(
			&v.ID, &v.IssueID, &tStr, &v.Version, &v.Summary, &v.Content, &v.ContentHash,
			&v.FrozenBy, &staleInt, &v.StaleReason, &v.BoundPRDVer, &createdStr,
		); err != nil {
			return nil, err
		}
		v.ArtifactType = ArtifactType(tStr)
		v.Stale = staleInt != 0
		v.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *LedgerStore) MarkTechPlansStale(ctx context.Context, issueID string, newPRDVersion int, reason string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE plugin_artifact_versions
SET stale = 1, stale_reason = ?
WHERE issue_id = ? AND artifact_type = 'tech_plan' AND bound_prd_version < ? AND stale = 0`,
		reason, issueID, newPRDVersion)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *LedgerStore) UpsertVerificationRun(ctx context.Context, r VerificationRun) error {
	return s.saveVerificationRun(ctx, r, nil)
}

// Publish the run, its active marker and its optional final receipt together.
func (s *LedgerStore) saveVerificationRun(ctx context.Context, r VerificationRun, receipt *DeliveryReceipt) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if r.StartedAt.IsZero() {
		r.StartedAt = time.Now().UTC()
	}
	var reportJSON string
	if r.CheckerReport != nil {
		b, _ := json.Marshal(r.CheckerReport)
		reportJSON = string(b)
	}
	var finishedStr sql.NullString
	if r.FinishedAt != nil {
		finishedStr = sql.NullString{String: r.FinishedAt.UTC().Format(time.RFC3339Nano), Valid: true}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO plugin_verification_runs (
	id, issue_id, status, trigger_src, entry_revision, prd_version, tech_plan_version,
	repo_path, base_ref, head_commit, checker_passed, checker_report_json, diff_snippet,
	summary, error_message, started_at, finished_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	status = excluded.status,
	head_commit = excluded.head_commit,
	checker_passed = excluded.checker_passed,
	checker_report_json = excluded.checker_report_json,
	diff_snippet = excluded.diff_snippet,
	summary = excluded.summary,
	error_message = excluded.error_message,
	finished_at = excluded.finished_at`,
		r.ID, r.IssueID, r.Status, r.Trigger, r.EntryRevision, r.PRDVersion, r.TechPlanVersion,
		r.RepoPath, r.BaseRef, r.HeadCommit, boolToInt(r.CheckerPassed), reportJSON, r.DiffSnippet,
		r.Summary, r.ErrorMessage, r.StartedAt.UTC().Format(time.RFC3339Nano), finishedStr,
	)
	if err != nil {
		return err
	}
	if r.Status == "running" {
		_, err = tx.ExecContext(ctx, "UPDATE plugin_issues SET active_run_id = ?, repo_path = ?, base_ref = ? WHERE issue_id = ?", r.ID, r.RepoPath, r.BaseRef, r.IssueID)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE plugin_issues SET active_run_id = '' WHERE issue_id = ? AND active_run_id = ?", r.IssueID, r.ID)
	}
	if err != nil {
		return err
	}
	if receipt != nil {
		if err := upsertDeliveryReceipt(ctx, tx, *receipt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LedgerStore) ListVerificationRuns(ctx context.Context, issueID string) ([]VerificationRun, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, issue_id, status, trigger_src, entry_revision, prd_version, tech_plan_version,
	repo_path, base_ref, head_commit, checker_passed, checker_report_json, diff_snippet,
	summary, error_message, started_at, finished_at
FROM plugin_verification_runs
WHERE issue_id = ?
ORDER BY started_at DESC LIMIT 20`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VerificationRun
	for rows.Next() {
		var r VerificationRun
		var passedInt int
		var reportJSON, startedStr string
		var finishedStr sql.NullString
		if err := rows.Scan(
			&r.ID, &r.IssueID, &r.Status, &r.Trigger, &r.EntryRevision, &r.PRDVersion, &r.TechPlanVersion,
			&r.RepoPath, &r.BaseRef, &r.HeadCommit, &passedInt, &reportJSON, &r.DiffSnippet,
			&r.Summary, &r.ErrorMessage, &startedStr, &finishedStr,
		); err != nil {
			return nil, err
		}
		r.CheckerPassed = passedInt != 0
		if reportJSON != "" {
			var rep domain.CheckerReport
			if json.Unmarshal([]byte(reportJSON), &rep) == nil {
				r.CheckerReport = &rep
			}
		}
		r.StartedAt, _ = time.Parse(time.RFC3339Nano, startedStr)
		if finishedStr.Valid && finishedStr.String != "" {
			t, _ := time.Parse(time.RFC3339Nano, finishedStr.String)
			r.FinishedAt = &t
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *LedgerStore) UpsertDeliveryReceipt(ctx context.Context, rec DeliveryReceipt) error {
	return upsertDeliveryReceipt(ctx, s.db, rec)
}

func upsertDeliveryReceipt(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, rec DeliveryReceipt) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	var reportJSON string
	if rec.CheckerReport != nil {
		b, _ := json.Marshal(rec.CheckerReport)
		reportJSON = string(b)
	}
	var acceptedAt sql.NullString
	if rec.AcceptedAt != nil {
		acceptedAt = sql.NullString{String: rec.AcceptedAt.UTC().Format(time.RFC3339Nano), Valid: true}
	}
	_, err := db.ExecContext(ctx, `
INSERT INTO plugin_delivery_receipts (
	id, issue_id, run_id, prd_version, tech_plan_version, commit_sha, verdict,
	accepted, accepted_by, accepted_at, reject_reason, stale, stale_reason,
	summary, checker_report_json, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	verdict = excluded.verdict,
	accepted = excluded.accepted,
	accepted_by = excluded.accepted_by,
	accepted_at = excluded.accepted_at,
	reject_reason = excluded.reject_reason,
	stale = excluded.stale,
	stale_reason = excluded.stale_reason`,
		rec.ID, rec.IssueID, rec.RunID, rec.PRDVersion, rec.TechPlanVersion, rec.CommitSHA, rec.Verdict,
		boolToInt(rec.Accepted), rec.AcceptedBy, acceptedAt, rec.RejectReason, boolToInt(rec.Stale), rec.StaleReason,
		rec.Summary, reportJSON, rec.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *LedgerStore) ListDeliveryReceipts(ctx context.Context, issueID string) ([]DeliveryReceipt, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, issue_id, run_id, prd_version, tech_plan_version, commit_sha, verdict,
	accepted, accepted_by, accepted_at, reject_reason, stale, stale_reason,
	summary, checker_report_json, created_at
FROM plugin_delivery_receipts
WHERE issue_id = ?
ORDER BY created_at DESC LIMIT 20`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeliveryReceipt
	for rows.Next() {
		var rec DeliveryReceipt
		var acceptedInt, staleInt int
		var acceptedAt sql.NullString
		var reportJSON, createdStr string
		if err := rows.Scan(
			&rec.ID, &rec.IssueID, &rec.RunID, &rec.PRDVersion, &rec.TechPlanVersion, &rec.CommitSHA, &rec.Verdict,
			&acceptedInt, &rec.AcceptedBy, &acceptedAt, &rec.RejectReason, &staleInt, &rec.StaleReason,
			&rec.Summary, &reportJSON, &createdStr,
		); err != nil {
			return nil, err
		}
		rec.Accepted = acceptedInt != 0
		rec.Stale = staleInt != 0
		if acceptedAt.Valid && acceptedAt.String != "" {
			t, _ := time.Parse(time.RFC3339Nano, acceptedAt.String)
			rec.AcceptedAt = &t
		}
		if reportJSON != "" {
			var rep domain.CheckerReport
			if json.Unmarshal([]byte(reportJSON), &rep) == nil {
				rec.CheckerReport = &rep
			}
		}
		rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *LedgerStore) MarkReceiptsStale(ctx context.Context, issueID, reason string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE plugin_delivery_receipts
SET stale = 1, stale_reason = ?
WHERE issue_id = ? AND stale = 0`, reason, issueID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
