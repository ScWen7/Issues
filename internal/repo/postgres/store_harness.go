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

func (s *Store) CreateHarnessAsset(ctx context.Context, a domain.HarnessAsset) error {
	bundleJSON := mustJSON(a.DraftBundle)
	_, err := s.db.Exec(ctx, `
		INSERT INTO harness_assets (
			id, project_id, kind, slug, name, description, draft_bundle_json, draft_sha256,
			published_version_id, published_version_no, published_sha256, archived_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		a.ID, strings.TrimSpace(a.ProjectID), string(a.Kind), strings.TrimSpace(a.Slug), strings.TrimSpace(a.Name),
		strings.TrimSpace(a.Description), bundleJSON, a.DraftSHA256,
		a.PublishedVersionID, a.PublishedVersionNo, a.PublishedSHA256,
		a.ArchivedAt, a.CreatedAt, a.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateHarnessAsset(ctx context.Context, a domain.HarnessAsset) error {
	bundleJSON := mustJSON(a.DraftBundle)
	res, err := s.db.Exec(ctx, `
		UPDATE harness_assets
		SET name = $1, description = $2, slug = $3, draft_bundle_json = $4, draft_sha256 = $5,
			published_version_id = $6, published_version_no = $7, published_sha256 = $8,
			archived_at = $9, updated_at = $10
		WHERE id = $11`,
		strings.TrimSpace(a.Name), strings.TrimSpace(a.Description), strings.TrimSpace(a.Slug),
		bundleJSON, a.DraftSHA256,
		a.PublishedVersionID, a.PublishedVersionNo, a.PublishedSHA256,
		a.ArchivedAt, a.UpdatedAt, a.ID,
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

func (s *Store) GetHarnessAsset(ctx context.Context, id string) (domain.HarnessAsset, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, project_id, kind, slug, name, description, draft_bundle_json, draft_sha256,
			published_version_id, published_version_no, published_sha256, archived_at, created_at, updated_at
		FROM harness_assets WHERE id = $1`, id)
	return scanHarnessAsset(row)
}

func (s *Store) GetHarnessAssetBySlug(ctx context.Context, projectID string, kind domain.HarnessKind, slug string) (domain.HarnessAsset, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, project_id, kind, slug, name, description, draft_bundle_json, draft_sha256,
			published_version_id, published_version_no, published_sha256, archived_at, created_at, updated_at
		FROM harness_assets WHERE project_id = $1 AND kind = $2 AND slug = $3`,
		strings.TrimSpace(projectID), string(kind), strings.TrimSpace(slug))
	return scanHarnessAsset(row)
}

func (s *Store) ListHarnessAssets(ctx context.Context, filter repo.HarnessAssetFilter) ([]domain.HarnessAsset, error) {
	var (
		clauses []string
		args    []any
	)
	switch strings.TrimSpace(filter.Scope) {
	case "team":
		clauses = append(clauses, "project_id = ''")
	case "project":
		if strings.TrimSpace(filter.ProjectID) != "" {
			clauses = append(clauses, fmt.Sprintf("project_id = $%d", len(args)+1))
			args = append(args, strings.TrimSpace(filter.ProjectID))
		} else {
			clauses = append(clauses, "project_id <> ''")
		}
	default:
		if strings.TrimSpace(filter.ProjectID) != "" {
			clauses = append(clauses, fmt.Sprintf("(project_id = '' OR project_id = $%d)", len(args)+1))
			args = append(args, strings.TrimSpace(filter.ProjectID))
		}
	}
	if filter.Kind != "" {
		clauses = append(clauses, fmt.Sprintf("kind = $%d", len(args)+1))
		args = append(args, string(filter.Kind))
	}
	if !filter.IncludeArchived {
		clauses = append(clauses, "archived_at IS NULL")
	}

	q := `
		SELECT id, project_id, kind, slug, name, description, draft_bundle_json, draft_sha256,
			published_version_id, published_version_no, published_sha256, archived_at, created_at, updated_at
		FROM harness_assets`
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY CASE WHEN project_id = '' THEN 0 ELSE 1 END ASC, kind ASC, name ASC, created_at ASC"

	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.HarnessAsset
	for rows.Next() {
		a, err := scanHarnessAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) PublishHarnessAsset(ctx context.Context, assetID, releaseNote string, versionID string, publishedAtUnixNano int64) (domain.HarnessAsset, domain.HarnessVersion, bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row := tx.QueryRow(ctx, `
		SELECT id, project_id, kind, slug, name, description, draft_bundle_json, draft_sha256,
			published_version_id, published_version_no, published_sha256, archived_at, created_at, updated_at
		FROM harness_assets WHERE id = $1 FOR UPDATE`, assetID)
	asset, err := scanHarnessAsset(row)
	if err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, err
	}

	canonBundle, canonSHA, err := domain.CanonicalizeHarnessBundle(asset.Kind, asset.DraftBundle)
	if err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, err
	}

	// Idempotent: if current published version already matches draft SHA-256, return existing version.
	if asset.PublishedVersionID != "" && asset.PublishedSHA256 == canonSHA {
		vRow := tx.QueryRow(ctx, `
			SELECT id, asset_id, version_no, content_sha256, bundle_json, release_note, published_at
			FROM harness_versions WHERE id = $1`, asset.PublishedVersionID)
		ver, vErr := scanHarnessVersion(vRow)
		if vErr == nil {
			asset.DraftBundle = canonBundle
			asset.DraftSHA256 = canonSHA
			asset.HasUnpublishedChanges = false
			if cErr := tx.Commit(ctx); cErr != nil {
				return domain.HarnessAsset{}, domain.HarnessVersion{}, false, cErr
			}
			return asset, ver, false, nil
		}
	}

	var maxVer int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version_no), 0) FROM harness_versions WHERE asset_id = $1`, asset.ID).Scan(&maxVer); err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, err
	}
	nextVerNo := asset.PublishedVersionNo + 1
	if maxVer+1 > nextVerNo {
		nextVerNo = maxVer + 1
	}

	now := time.Now().UTC()
	if publishedAtUnixNano > 0 {
		now = time.Unix(0, publishedAtUnixNano).UTC()
	}

	ver := domain.HarnessVersion{
		ID:            versionID,
		AssetID:       asset.ID,
		VersionNo:     nextVerNo,
		ContentSHA256: canonSHA,
		Bundle:        canonBundle,
		ReleaseNote:   strings.TrimSpace(releaseNote),
		PublishedAt:   now,
	}
	verBundleJSON := mustJSON(canonBundle)
	if _, err := tx.Exec(ctx, `
		INSERT INTO harness_versions (id, asset_id, version_no, content_sha256, bundle_json, release_note, published_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		ver.ID, ver.AssetID, ver.VersionNo, ver.ContentSHA256, verBundleJSON, ver.ReleaseNote, ver.PublishedAt,
	); err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, fmt.Errorf("insert harness version: %w", err)
	}

	asset.DraftBundle = canonBundle
	asset.DraftSHA256 = canonSHA
	asset.PublishedVersionID = ver.ID
	asset.PublishedVersionNo = ver.VersionNo
	asset.PublishedSHA256 = ver.ContentSHA256
	asset.HasUnpublishedChanges = false
	asset.UpdatedAt = now

	if _, err := tx.Exec(ctx, `
		UPDATE harness_assets
		SET draft_bundle_json = $1, draft_sha256 = $2, published_version_id = $3, published_version_no = $4,
			published_sha256 = $5, updated_at = $6
		WHERE id = $7`,
		verBundleJSON, asset.DraftSHA256, asset.PublishedVersionID, asset.PublishedVersionNo,
		asset.PublishedSHA256, asset.UpdatedAt, asset.ID,
	); err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, fmt.Errorf("update published pointer: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, err
	}
	return asset, ver, true, nil
}

func (s *Store) GetHarnessVersion(ctx context.Context, id string) (domain.HarnessVersion, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, asset_id, version_no, content_sha256, bundle_json, release_note, published_at
		FROM harness_versions WHERE id = $1`, id)
	return scanHarnessVersion(row)
}

func (s *Store) ListHarnessVersions(ctx context.Context, assetID string) ([]domain.HarnessVersion, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, asset_id, version_no, content_sha256, bundle_json, release_note, published_at
		FROM harness_versions WHERE asset_id = $1 ORDER BY version_no DESC`, assetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.HarnessVersion
	for rows.Next() {
		v, err := scanHarnessVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) CreateHarnessBinding(ctx context.Context, b domain.HarnessBinding) error {
	mode := string(b.EffectiveMode())
	_, err := s.db.Exec(ctx, `
		INSERT INTO harness_bindings (
			id, project_id, asset_id, repo_key, stage_key, sop_key, step_key, mode, replaces_asset_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		b.ID, strings.TrimSpace(b.ProjectID), strings.TrimSpace(b.AssetID),
		strings.TrimSpace(b.RepoKey), string(b.StageKey), strings.TrimSpace(b.SOPKey), strings.TrimSpace(b.StepKey),
		mode, strings.TrimSpace(b.ReplacesAssetID), b.CreatedAt, b.UpdatedAt,
	)
	return err
}

func (s *Store) GetHarnessBinding(ctx context.Context, id string) (domain.HarnessBinding, error) {
	row := s.db.QueryRow(ctx, `
		SELECT id, project_id, asset_id, repo_key, stage_key, sop_key, step_key, mode, replaces_asset_id, created_at, updated_at
		FROM harness_bindings WHERE id = $1`, id)
	return scanHarnessBinding(row)
}

func (s *Store) DeleteHarnessBinding(ctx context.Context, id string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM harness_bindings WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func (s *Store) ListHarnessBindings(ctx context.Context, filter repo.HarnessBindingFilter) ([]domain.HarnessBinding, error) {
	var (
		clauses []string
		args    []any
	)
	pid := strings.TrimSpace(filter.ProjectID)
	if pid != "" {
		if filter.IncludeTeamDefaults {
			clauses = append(clauses, fmt.Sprintf("(project_id = '' OR project_id = $%d)", len(args)+1))
			args = append(args, pid)
		} else {
			clauses = append(clauses, fmt.Sprintf("project_id = $%d", len(args)+1))
			args = append(args, pid)
		}
	} else if !filter.IncludeTeamDefaults && strings.TrimSpace(filter.AssetID) == "" {
		clauses = append(clauses, "project_id = ''")
	}
	if strings.TrimSpace(filter.AssetID) != "" {
		clauses = append(clauses, fmt.Sprintf("asset_id = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(filter.AssetID))
	}

	q := `
		SELECT id, project_id, asset_id, repo_key, stage_key, sop_key, step_key, mode, replaces_asset_id, created_at, updated_at
		FROM harness_bindings`
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY CASE WHEN project_id = '' THEN 0 ELSE 1 END ASC, created_at ASC"

	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.HarnessBinding
	for rows.Next() {
		b, err := scanHarnessBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) ListHarnessSyncFiles(ctx context.Context, projectID, repoKey, targetFormat string) ([]domain.HarnessSyncFile, error) {
	var (
		clauses []string
		args    []any
	)
	if strings.TrimSpace(projectID) != "" {
		clauses = append(clauses, fmt.Sprintf("project_id = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(projectID))
	}
	if strings.TrimSpace(repoKey) != "" {
		clauses = append(clauses, fmt.Sprintf("repo_key = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(repoKey))
	}
	if strings.TrimSpace(targetFormat) != "" {
		clauses = append(clauses, fmt.Sprintf("target_format = $%d", len(args)+1))
		args = append(args, strings.TrimSpace(targetFormat))
	}
	q := `
		SELECT id, project_id, repo_key, checkout_root, rel_path, target_format, asset_id, version_id, file_sha256, synced_at
		FROM harness_sync_files`
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY rel_path ASC"

	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.HarnessSyncFile
	for rows.Next() {
		var f domain.HarnessSyncFile
		var syncedAt time.Time
		if err := rows.Scan(&f.ID, &f.ProjectID, &f.RepoKey, &f.CheckoutRoot, &f.RelPath, &f.TargetFormat, &f.AssetID, &f.VersionID, &f.FileSHA256, &syncedAt); err != nil {
			return nil, err
		}
		f.SyncedAt = syncedAt
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) UpsertHarnessSyncFile(ctx context.Context, f domain.HarnessSyncFile) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO harness_sync_files (
			id, project_id, repo_key, checkout_root, rel_path, target_format, asset_id, version_id, file_sha256, synced_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT(checkout_root, rel_path) DO UPDATE SET
			project_id = excluded.project_id,
			repo_key = excluded.repo_key,
			target_format = excluded.target_format,
			asset_id = excluded.asset_id,
			version_id = excluded.version_id,
			file_sha256 = excluded.file_sha256,
			synced_at = excluded.synced_at`,
		f.ID, f.ProjectID, f.RepoKey, f.CheckoutRoot, f.RelPath, f.TargetFormat, f.AssetID, f.VersionID, f.FileSHA256, f.SyncedAt,
	)
	return err
}

func (s *Store) DeleteHarnessSyncFile(ctx context.Context, id string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM harness_sync_files WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n := res.RowsAffected()
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func scanHarnessAsset(sc scanner) (domain.HarnessAsset, error) {
	var a domain.HarnessAsset
	var kind, bundleJSON string
	var createdAt, updatedAt time.Time
	var archivedAt *time.Time
	err := sc.Scan(
		&a.ID, &a.ProjectID, &kind, &a.Slug, &a.Name, &a.Description, &bundleJSON, &a.DraftSHA256,
		&a.PublishedVersionID, &a.PublishedVersionNo, &a.PublishedSHA256, &archivedAt, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, repo.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.Kind = domain.HarnessKind(kind)
	if strings.TrimSpace(bundleJSON) != "" {
		_ = json.Unmarshal([]byte(bundleJSON), &a.DraftBundle)
	}
	a.ArchivedAt = archivedAt
	a.CreatedAt = createdAt
	a.UpdatedAt = updatedAt
	a.HasUnpublishedChanges = a.ComputeUnpublishedChanges()
	return a, nil
}

func scanHarnessVersion(sc scanner) (domain.HarnessVersion, error) {
	var v domain.HarnessVersion
	var bundleJSON string
	var publishedAt time.Time
	err := sc.Scan(&v.ID, &v.AssetID, &v.VersionNo, &v.ContentSHA256, &bundleJSON, &v.ReleaseNote, &publishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, repo.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	if strings.TrimSpace(bundleJSON) != "" {
		_ = json.Unmarshal([]byte(bundleJSON), &v.Bundle)
	}
	v.PublishedAt = publishedAt
	return v, nil
}

func scanHarnessBinding(sc scanner) (domain.HarnessBinding, error) {
	var b domain.HarnessBinding
	var stageKey, mode string
	var createdAt, updatedAt time.Time
	err := sc.Scan(
		&b.ID, &b.ProjectID, &b.AssetID, &b.RepoKey, &stageKey, &b.SOPKey, &b.StepKey, &mode, &b.ReplacesAssetID, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, repo.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	b.StageKey = domain.StageKey(stageKey)
	b.Mode = domain.HarnessBindingMode(mode)
	b.CreatedAt = createdAt
	b.UpdatedAt = updatedAt
	return b, nil
}
