package harness

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

var (
	// ErrInvalid indicates bad Harness parameters or invariant violations (HTTP 400).
	ErrInvalid = errors.New("harness invalid")
	// ErrConflict indicates duplicate slug, archived asset, or unresolved scope collision (HTTP 409).
	ErrConflict = errors.New("harness conflict")
)

// Service manages Team & Project Harness Rules/Skills, scope resolution, activation freezing,
// and Markdown import.
type Service struct {
	store repo.Store
}

// NewService constructs a Harness domain service backed by Store.
func NewService(store repo.Store) *Service {
	return &Service{store: store}
}

// AssetDetail bundles a HarnessAsset with its immutable versions and active bindings.
type AssetDetail struct {
	Asset    domain.HarnessAsset     `json:"asset"`
	Versions []domain.HarnessVersion `json:"versions"`
	Bindings []domain.HarnessBinding `json:"bindings"`
}

// CreateAssetInput defines fields for creating a new Team or Project Harness asset draft.
type CreateAssetInput struct {
	ProjectID   string                `json:"projectId"`
	Kind        domain.HarnessKind    `json:"kind"`
	Slug        string                `json:"slug"`
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Bundle      *domain.HarnessBundle `json:"bundle,omitempty"`
	Content     string                `json:"content,omitempty"`
}

// CreateAsset validates, canonicalizes, and persists a new draft HarnessAsset.
func (s *Service) CreateAsset(ctx context.Context, in CreateAssetInput) (domain.HarnessAsset, error) {
	if err := domain.ValidateHarnessKind(in.Kind); err != nil {
		return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.HarnessAsset{}, fmt.Errorf("%w: 资产名称不能为空", ErrInvalid)
	}
	slug := strings.TrimSpace(in.Slug)
	if slug == "" {
		slug = domain.NormalizeHarnessSlug(name)
	}
	if err := domain.ValidateHarnessSlug(slug); err != nil {
		return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	projectID := strings.TrimSpace(in.ProjectID)
	if _, err := s.store.GetHarnessAssetBySlug(ctx, projectID, in.Kind, slug); err == nil {
		return domain.HarnessAsset{}, fmt.Errorf("%w: 同一归属范围下已存在标识为 %q 的 %s", ErrConflict, slug, in.Kind)
	} else if !errors.Is(err, repo.ErrNotFound) {
		return domain.HarnessAsset{}, err
	}

	rawBundle, err := resolveInputBundle(in.Kind, in.Bundle, in.Content)
	if err != nil {
		return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	canonBundle, canonSHA, err := domain.CanonicalizeHarnessBundle(in.Kind, rawBundle)
	if err != nil {
		return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	now := time.Now().UTC()
	asset := domain.HarnessAsset{
		ID:                    uuid.NewString(),
		ProjectID:             projectID,
		Kind:                  in.Kind,
		Slug:                  slug,
		Name:                  name,
		Description:           strings.TrimSpace(in.Description),
		DraftBundle:           canonBundle,
		DraftSHA256:           canonSHA,
		HasUnpublishedChanges: true,
		CreatedAt:             now,
		UpdatedAt:             now,
	}
	if err := s.store.CreateHarnessAsset(ctx, asset); err != nil {
		return domain.HarnessAsset{}, err
	}
	return asset, nil
}

// UpdateDraftInput mutates only the draft fields of an existing HarnessAsset.
type UpdateDraftInput struct {
	AssetID     string                `json:"assetId"`
	Name        *string               `json:"name,omitempty"`
	Description *string               `json:"description,omitempty"`
	Slug        *string               `json:"slug,omitempty"`
	Bundle      *domain.HarnessBundle `json:"bundle,omitempty"`
	Content     *string               `json:"content,omitempty"`
}

// UpdateDraft updates mutable draft metadata/files without altering published immutable versions.
func (s *Service) UpdateDraft(ctx context.Context, in UpdateDraftInput) (domain.HarnessAsset, error) {
	asset, err := s.store.GetHarnessAsset(ctx, strings.TrimSpace(in.AssetID))
	if err != nil {
		return domain.HarnessAsset{}, err
	}
	if asset.ArchivedAt != nil {
		return domain.HarnessAsset{}, fmt.Errorf("%w: 已归档资产不可继续编辑", ErrConflict)
	}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" {
			return domain.HarnessAsset{}, fmt.Errorf("%w: 资产名称不能为空", ErrInvalid)
		}
		asset.Name = n
	}
	if in.Description != nil {
		asset.Description = strings.TrimSpace(*in.Description)
	}
	if in.Slug != nil {
		newSlug := strings.TrimSpace(*in.Slug)
		if err := domain.ValidateHarnessSlug(newSlug); err != nil {
			return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if newSlug != asset.Slug {
			if existing, err := s.store.GetHarnessAssetBySlug(ctx, asset.ProjectID, asset.Kind, newSlug); err == nil && existing.ID != asset.ID {
				return domain.HarnessAsset{}, fmt.Errorf("%w: 标识 %q 已被同名资产占用", ErrConflict, newSlug)
			}
			asset.Slug = newSlug
		}
	}
	if in.Bundle != nil || in.Content != nil {
		rawBundle, err := resolveInputBundle(asset.Kind, in.Bundle, valueOrEmpty(in.Content))
		if err != nil {
			return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		canonBundle, canonSHA, err := domain.CanonicalizeHarnessBundle(asset.Kind, rawBundle)
		if err != nil {
			return domain.HarnessAsset{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		asset.DraftBundle = canonBundle
		asset.DraftSHA256 = canonSHA
	}
	asset.UpdatedAt = time.Now().UTC()
	asset.HasUnpublishedChanges = asset.ComputeUnpublishedChanges()
	if err := s.store.UpdateHarnessAsset(ctx, asset); err != nil {
		return domain.HarnessAsset{}, err
	}
	return s.store.GetHarnessAsset(ctx, asset.ID)
}

// PublishAsset commits the current draft bundle into a new immutable HarnessVersion
// (or idempotently returns the latest version if DraftSHA256 matches PublishedSHA256).
func (s *Service) PublishAsset(ctx context.Context, assetID, releaseNote string) (domain.HarnessAsset, domain.HarnessVersion, bool, error) {
	asset, err := s.store.GetHarnessAsset(ctx, strings.TrimSpace(assetID))
	if err != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, err
	}
	if asset.ArchivedAt != nil {
		return domain.HarnessAsset{}, domain.HarnessVersion{}, false, fmt.Errorf("%w: 已归档资产不可发布", ErrConflict)
	}
	return s.store.PublishHarnessAsset(ctx, asset.ID, releaseNote, uuid.NewString(), time.Now().UTC().UnixNano())
}

// ArchiveAsset soft-archives a HarnessAsset so future activations stop adopting it while historical versions remain readable.
func (s *Service) ArchiveAsset(ctx context.Context, assetID string) (domain.HarnessAsset, error) {
	asset, err := s.store.GetHarnessAsset(ctx, strings.TrimSpace(assetID))
	if err != nil {
		return domain.HarnessAsset{}, err
	}
	if asset.ArchivedAt != nil {
		return asset, nil
	}
	now := time.Now().UTC()
	asset.ArchivedAt = &now
	asset.UpdatedAt = now
	if err := s.store.UpdateHarnessAsset(ctx, asset); err != nil {
		return domain.HarnessAsset{}, err
	}
	return s.store.GetHarnessAsset(ctx, asset.ID)
}

// ListAssets lists team and/or project Harness assets matching filter.
func (s *Service) ListAssets(ctx context.Context, filter repo.HarnessAssetFilter) ([]domain.HarnessAsset, error) {
	return s.store.ListHarnessAssets(ctx, filter)
}

// GetAssetDetail fetches an asset along with its immutable version history and bindings.
func (s *Service) GetAssetDetail(ctx context.Context, assetID string) (AssetDetail, error) {
	asset, err := s.store.GetHarnessAsset(ctx, strings.TrimSpace(assetID))
	if err != nil {
		return AssetDetail{}, err
	}
	versions, err := s.store.ListHarnessVersions(ctx, asset.ID)
	if err != nil {
		return AssetDetail{}, err
	}
	bindings, err := s.store.ListHarnessBindings(ctx, repo.HarnessBindingFilter{ProjectID: asset.ProjectID, AssetID: asset.ID, IncludeTeamDefaults: true})
	if err != nil {
		return AssetDetail{}, err
	}
	return AssetDetail{
		Asset:    asset,
		Versions: nonNilVersions(versions),
		Bindings: nonNilBindings(bindings),
	}, nil
}

// MarkdownImportItem represents one Markdown source candidate submitted for import preview/apply.
type MarkdownImportItem struct {
	Filename    string             `json:"filename"`
	Content     string             `json:"content"`
	Kind        domain.HarnessKind `json:"kind,omitempty"`
	Slug        string             `json:"slug,omitempty"`
	Name        string             `json:"name,omitempty"`
	Description string             `json:"description,omitempty"`
}

// MarkdownImportPreviewItem reports parsed metadata, canonical SHA, and slug collisions before writing.
type MarkdownImportPreviewItem struct {
	Index             int                `json:"index"`
	Filename          string             `json:"filename"`
	Kind              domain.HarnessKind `json:"kind"`
	Slug              string             `json:"slug"`
	Name              string             `json:"name"`
	Description       string             `json:"description,omitempty"`
	Content           string             `json:"content"`
	SHA256            string             `json:"sha256,omitempty"`
	Conflict          bool               `json:"conflict"`
	ExistingAssetID   string             `json:"existingAssetId,omitempty"`
	ExistingAssetName string             `json:"existingAssetName,omitempty"`
	ValidationError   string             `json:"validationError,omitempty"`
}

// PreviewMarkdownImport parses Markdown files into candidate Rule/Skill drafts and detects collisions.
func (s *Service) PreviewMarkdownImport(ctx context.Context, projectID string, items []MarkdownImportItem) ([]MarkdownImportPreviewItem, error) {
	projectID = strings.TrimSpace(projectID)
	out := make([]MarkdownImportPreviewItem, 0, len(items))
	for i, it := range items {
		prev := markdownPreviewItem(i, it)
		if prev.ValidationError == "" {
			if existing, err := s.store.GetHarnessAssetBySlug(ctx, projectID, prev.Kind, prev.Slug); err == nil {
				prev.Conflict = true
				prev.ExistingAssetID = existing.ID
				prev.ExistingAssetName = existing.Name
			}
		}
		out = append(out, prev)
	}
	return out, nil
}

// MarkdownImportDecision combines a Markdown source item with user collision resolution.
type MarkdownImportDecision struct {
	MarkdownImportItem
	Action string `json:"action,omitempty"` // create | update_draft | copy | skip
}

// ApplyMarkdownImport persists validated Markdown candidates as unpublished drafts.
func (s *Service) ApplyMarkdownImport(ctx context.Context, projectID string, decisions []MarkdownImportDecision) ([]domain.HarnessAsset, error) {
	projectID = strings.TrimSpace(projectID)
	bundles := make([]BundleImportDecision, 0, len(decisions))
	for i, d := range decisions {
		if strings.EqualFold(strings.TrimSpace(d.Action), "skip") {
			continue
		}
		prev := markdownPreviewItem(i, d.MarkdownImportItem)
		if prev.ValidationError != "" {
			return nil, fmt.Errorf("%w: %s: %s", ErrInvalid, prev.Filename, prev.ValidationError)
		}
		entry := domain.HarnessRuleEntryFile
		if prev.Kind == domain.HarnessKindSkill {
			entry = domain.HarnessSkillEntryFile
		}
		bundles = append(bundles, BundleImportDecision{
			Kind: prev.Kind, Slug: prev.Slug, Name: prev.Name, Description: prev.Description,
			Action: d.Action, Bundle: domain.HarnessBundle{Files: []domain.HarnessFile{{Path: entry, Content: prev.Content}}},
		})
	}
	return s.ApplyBundleImport(ctx, projectID, bundles)
}

func markdownPreviewItem(idx int, it MarkdownImportItem) MarkdownImportPreviewItem {
	rawPath := strings.ReplaceAll(strings.TrimSpace(it.Filename), "\\", "/")
	base := path.Base(rawPath)
	if base == "." || base == "/" || base == "" {
		base = "imported-rule.md"
	}
	kind := it.Kind
	if kind == "" {
		if strings.EqualFold(base, domain.HarnessSkillEntryFile) {
			kind = domain.HarnessKindSkill
		} else {
			kind = domain.HarnessKindRule
		}
	}

	fmName, fmDesc := domain.ParseHarnessFrontmatter(it.Content)
	name := strings.TrimSpace(it.Name)
	if name == "" {
		name = fmName
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	if strings.EqualFold(base, domain.HarnessSkillEntryFile) {
		parent := path.Base(path.Dir(rawPath))
		if parent != "" && parent != "." && parent != "/" {
			stem = parent
		}
	}
	if name == "" {
		name = stem
	}
	slug := strings.TrimSpace(it.Slug)
	if slug == "" {
		slug = domain.NormalizeHarnessSlug(stem)
	}
	desc := strings.TrimSpace(it.Description)
	if desc == "" {
		desc = fmDesc
	}

	prev := MarkdownImportPreviewItem{
		Index:       idx,
		Filename:    base,
		Kind:        kind,
		Slug:        slug,
		Name:        name,
		Description: desc,
		Content:     it.Content,
	}
	if err := domain.ValidateHarnessKind(kind); err != nil {
		prev.ValidationError = err.Error()
		return prev
	}
	if err := domain.ValidateHarnessSlug(slug); err != nil {
		prev.ValidationError = err.Error()
		return prev
	}
	entryName := domain.HarnessRuleEntryFile
	if kind == domain.HarnessKindSkill {
		entryName = domain.HarnessSkillEntryFile
	}
	_, sha, err := domain.CanonicalizeHarnessBundle(kind, domain.HarnessBundle{
		Files: []domain.HarnessFile{{Path: entryName, Content: it.Content}},
	})
	if err != nil {
		prev.ValidationError = err.Error()
		return prev
	}
	prev.SHA256 = sha

	return prev
}

func (s *Service) findAvailableSlug(ctx context.Context, projectID string, kind domain.HarnessKind, baseSlug string) (string, error) {
	for n := 2; n <= 99; n++ {
		suffix := fmt.Sprintf("-%d", n)
		prefix := baseSlug
		if len(prefix)+len(suffix) > 64 {
			prefix = strings.TrimRight(prefix[:64-len(suffix)], "-_")
		}
		cand := prefix + suffix
		if _, err := s.store.GetHarnessAssetBySlug(ctx, projectID, kind, cand); errors.Is(err, repo.ErrNotFound) {
			return cand, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("%w: 无法为 %q 分配不冲突的新标识", ErrConflict, baseSlug)
}

// CreateBindingInput registers a deployment binding between an asset and an optional scope tuple.
type CreateBindingInput struct {
	ProjectID       string                    `json:"projectId"`
	AssetID         string                    `json:"assetId"`
	RepoKey         string                    `json:"repoKey,omitempty"`
	StageKey        domain.StageKey           `json:"stageKey,omitempty"`
	SOPKey          string                    `json:"sopKey,omitempty"`
	StepKey         string                    `json:"stepKey,omitempty"`
	Mode            domain.HarnessBindingMode `json:"mode,omitempty"`
	ReplacesAssetID string                    `json:"replacesAssetId,omitempty"`
}

// CreateBinding validates scope constraints, ownership, and replacement cycle invariants before saving.
func (s *Service) CreateBinding(ctx context.Context, in CreateBindingInput) (domain.HarnessBinding, error) {
	var binding domain.HarnessBinding
	err := s.store.WithTransaction(ctx, func(tx repo.Store) error {
		var err error
		binding, err = NewService(tx).createBinding(ctx, in)
		return err
	})
	if err != nil {
		return domain.HarnessBinding{}, err
	}
	return binding, nil
}

func (s *Service) createBinding(ctx context.Context, in CreateBindingInput) (domain.HarnessBinding, error) {
	asset, err := s.store.GetHarnessAsset(ctx, strings.TrimSpace(in.AssetID))
	if err != nil {
		return domain.HarnessBinding{}, err
	}
	if asset.ArchivedAt != nil {
		return domain.HarnessBinding{}, fmt.Errorf("%w: 已归档资产不能新增绑定", ErrConflict)
	}
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID != "" {
		if _, err := s.store.GetProject(ctx, projectID); err != nil {
			return domain.HarnessBinding{}, err
		}
	}
	if asset.ProjectID != "" && projectID != asset.ProjectID {
		return domain.HarnessBinding{}, fmt.Errorf("%w: 项目私有资产只能绑定到所属项目", ErrInvalid)
	}
	stageKey := domain.StageKey(strings.TrimSpace(string(in.StageKey)))
	if stageKey != "" && !domain.IsValidStageKey(stageKey) {
		return domain.HarnessBinding{}, fmt.Errorf("%w: 不合法的阶段标识 %q", ErrInvalid, stageKey)
	}
	stepKey := strings.TrimSpace(in.StepKey)
	if stepKey != "" && stageKey == "" {
		return domain.HarnessBinding{}, fmt.Errorf("%w: 绑定具体步骤时必须同时指定 stageKey", ErrInvalid)
	}
	mode := in.Mode
	if mode == "" {
		mode = domain.HarnessModeDefault
	}
	if mode != domain.HarnessModeDefault && mode != domain.HarnessModePinned {
		return domain.HarnessBinding{}, fmt.Errorf("%w: 不支持的绑定模式 %q", ErrInvalid, mode)
	}

	replacesID := strings.TrimSpace(in.ReplacesAssetID)
	if replacesID != "" {
		if replacesID == asset.ID {
			return domain.HarnessBinding{}, fmt.Errorf("%w: 资产不能替代自身", ErrInvalid)
		}
		target, err := s.store.GetHarnessAsset(ctx, replacesID)
		if err != nil {
			return domain.HarnessBinding{}, fmt.Errorf("%w: 被替代资产不存在: %v", ErrInvalid, err)
		}
		if target.ArchivedAt != nil {
			return domain.HarnessBinding{}, fmt.Errorf("%w: 被替代资产已归档", ErrConflict)
		}
		if target.ProjectID != "" && target.ProjectID != projectID {
			return domain.HarnessBinding{}, fmt.Errorf("%w: 被替代资产属于其他项目", ErrInvalid)
		}
		if target.Kind != asset.Kind {
			return domain.HarnessBinding{}, fmt.Errorf("%w: 只能替代同类型（%s）的资产", ErrInvalid, asset.Kind)
		}
	}

	now := time.Now().UTC()
	b := domain.HarnessBinding{
		ID:              uuid.NewString(),
		ProjectID:       projectID,
		AssetID:         asset.ID,
		RepoKey:         strings.TrimSpace(in.RepoKey),
		StageKey:        stageKey,
		SOPKey:          strings.TrimSpace(in.SOPKey),
		StepKey:         stepKey,
		Mode:            mode,
		ReplacesAssetID: replacesID,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	existing, err := s.store.ListHarnessBindings(ctx, repo.HarnessBindingFilter{ProjectID: projectID, IncludeTeamDefaults: true})
	if err != nil {
		return domain.HarnessBinding{}, err
	}
	for _, prior := range existing {
		if prior.ProjectID == b.ProjectID && prior.AssetID == b.AssetID && prior.RepoKey == b.RepoKey &&
			prior.StageKey == b.StageKey && prior.SOPKey == b.SOPKey && prior.StepKey == b.StepKey &&
			prior.EffectiveMode() == b.Mode && prior.ReplacesAssetID == b.ReplacesAssetID {
			return domain.HarnessBinding{}, fmt.Errorf("%w: 该作用范围已有相同绑定", ErrConflict)
		}
	}
	if replacesID != "" {
		if err := ensureNoReplaceCycle(existing, asset.ID, replacesID); err != nil {
			return domain.HarnessBinding{}, err
		}
	}
	if err := s.store.CreateHarnessBinding(ctx, b); err != nil {
		return domain.HarnessBinding{}, err
	}
	return b, nil
}

func ensureNoReplaceCycle(existing []domain.HarnessBinding, assetID, replacesID string) error {
	adj := make(map[string][]string)
	for _, b := range existing {
		if b.ReplacesAssetID != "" {
			adj[b.AssetID] = append(adj[b.AssetID], b.ReplacesAssetID)
		}
	}
	adj[assetID] = append(adj[assetID], replacesID)

	visited := make(map[string]bool)
	stack := []string{replacesID}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == assetID {
			return fmt.Errorf("%w: 检测到循环替代关系", ErrConflict)
		}
		if visited[cur] {
			continue
		}
		visited[cur] = true
		stack = append(stack, adj[cur]...)
	}
	return nil
}

// DeleteBinding removes one HarnessBinding by ID.
func (s *Service) DeleteBinding(ctx context.Context, id string) error {
	return s.store.DeleteHarnessBinding(ctx, strings.TrimSpace(id))
}

// ListBindings lists bindings filtered by project scope and/or asset.
func (s *Service) ListBindings(ctx context.Context, filter repo.HarnessBindingFilter) ([]domain.HarnessBinding, error) {
	return s.store.ListHarnessBindings(ctx, filter)
}

// ResolveInput identifies one exact execution step for Harness resolution.
type ResolveInput struct {
	ProjectID    string          `json:"projectId"`
	RepoKey      string          `json:"repoKey,omitempty"`
	StageKey     domain.StageKey `json:"stageKey,omitempty"`
	SOPKey       string          `json:"sopKey,omitempty"`
	StepKey      string          `json:"stepKey,omitempty"`
	NoCodeAccess bool            `json:"noCodeAccess,omitempty"`
}

// ResolveForScope resolves all active, published Harness assets applicable to the given scope,
// applies explicit replaces overrides, and reports any unresolved (Kind, Slug) collisions fail-closed.
func (s *Service) ResolveForScope(ctx context.Context, in ResolveInput) (domain.HarnessStepSnapshot, error) {
	snap := domain.HarnessStepSnapshot{
		StepKey: strings.TrimSpace(in.StepKey),
		RepoKey: strings.TrimSpace(in.RepoKey),
	}
	projectID := strings.TrimSpace(in.ProjectID)
	bindings, err := s.store.ListHarnessBindings(ctx, repo.HarnessBindingFilter{
		ProjectID:           projectID,
		IncludeTeamDefaults: true,
	})
	if err != nil {
		return snap, err
	}
	if len(bindings) == 0 {
		return snap, nil
	}

	assetCache := make(map[string]domain.HarnessAsset)
	versionCache := make(map[string]domain.HarnessVersion)
	loadAsset := func(id string) (domain.HarnessAsset, bool, error) {
		if a, ok := assetCache[id]; ok {
			return a, true, nil
		}
		a, err := s.store.GetHarnessAsset(ctx, id)
		if errors.Is(err, repo.ErrNotFound) {
			return domain.HarnessAsset{}, false, nil
		}
		if err != nil {
			return domain.HarnessAsset{}, false, err
		}
		assetCache[id] = a
		return a, true, nil
	}

	type accEntry struct {
		asset       domain.HarnessAsset
		version     domain.HarnessVersion
		mode        domain.HarnessBindingMode
		bindingIDs  []string
		labels      []string
		labelSeen   map[string]bool
		replacesIDs []string
		replaceSeen map[string]bool
	}
	byAsset := make(map[string]*accEntry)

	for _, b := range bindings {
		if !bindingMatchesScope(b, in) {
			continue
		}
		asset, ok, err := loadAsset(b.AssetID)
		if err != nil {
			return snap, err
		}
		if !ok || asset.ArchivedAt != nil || strings.TrimSpace(asset.PublishedVersionID) == "" {
			continue
		}
		ver, ok := versionCache[asset.PublishedVersionID]
		if !ok {
			ver, err = s.store.GetHarnessVersion(ctx, asset.PublishedVersionID)
			if errors.Is(err, repo.ErrNotFound) {
				continue
			}
			if err != nil {
				return snap, err
			}
			versionCache[ver.ID] = ver
		}
		if in.NoCodeAccess && bundleHasCodeAttachments(asset.Kind, ver.Bundle) {
			continue
		}

		ent, exists := byAsset[asset.ID]
		if !exists {
			ent = &accEntry{
				asset:       asset,
				version:     ver,
				mode:        b.EffectiveMode(),
				labelSeen:   make(map[string]bool),
				replaceSeen: make(map[string]bool),
			}
			byAsset[asset.ID] = ent
		}
		if b.EffectiveMode() == domain.HarnessModePinned {
			ent.mode = domain.HarnessModePinned
		}
		ent.bindingIDs = append(ent.bindingIDs, b.ID)
		lbl := formatBindingSourceLabel(b)
		if !ent.labelSeen[lbl] {
			ent.labelSeen[lbl] = true
			ent.labels = append(ent.labels, lbl)
		}
		if rep := strings.TrimSpace(b.ReplacesAssetID); rep != "" && !ent.replaceSeen[rep] {
			ent.replaceSeen[rep] = true
			ent.replacesIDs = append(ent.replacesIDs, rep)
		}
	}

	if len(byAsset) == 0 {
		return snap, nil
	}

	// Track explicit replacements across surviving candidate assets.
	replacedBy := make(map[string][]string)
	for assetID, ent := range byAsset {
		for _, targetID := range ent.replacesIDs {
			if target, ok := byAsset[targetID]; ok && target.asset.Kind == ent.asset.Kind {
				replacedBy[targetID] = append(replacedBy[targetID], assetID)
			}
		}
	}
	for targetID, replacers := range replacedBy {
		if len(replacers) > 1 {
			sort.Strings(replacers)
			target := byAsset[targetID].asset
			var labels []string
			for _, rid := range replacers {
				labels = append(labels, fmt.Sprintf("%s(%s)", byAsset[rid].asset.Name, strings.Join(byAsset[rid].labels, ",")))
			}
			snap.Conflicts = append(snap.Conflicts, domain.HarnessConflict{
				Kind:         target.Kind,
				Slug:         target.Slug,
				Reason:       fmt.Sprintf("多条规则同时声明替代 %q（%s）", target.Name, target.Slug),
				AssetIDs:     replacers,
				SourceLabels: labels,
			})
		}
	}

	// Filter out replaced targets (unless two competing replacers already errored above).
	surviving := make([]*accEntry, 0, len(byAsset))
	for assetID, ent := range byAsset {
		if len(replacedBy[assetID]) > 0 {
			continue
		}
		surviving = append(surviving, ent)
	}

	// Sort deterministically: Team before Project, Rule before Skill, Slug, AssetID.
	sort.Slice(surviving, func(i, j int) bool {
		ai, aj := surviving[i].asset, surviving[j].asset
		ti, tj := ai.ProjectID != "", aj.ProjectID != ""
		if ti != tj {
			return !ti
		}
		if ai.Kind != aj.Kind {
			return ai.Kind < aj.Kind
		}
		if ai.Slug != aj.Slug {
			return ai.Slug < aj.Slug
		}
		return ai.ID < aj.ID
	})

	// Detect unresolved (Kind, Slug) collisions across distinct assets.
	byKindSlug := make(map[string][]*accEntry)
	for _, ent := range surviving {
		ks := string(ent.asset.Kind) + ":" + ent.asset.Slug
		byKindSlug[ks] = append(byKindSlug[ks], ent)
	}
	for _, grp := range byKindSlug {
		if len(grp) <= 1 {
			continue
		}
		ids := make([]string, 0, len(grp))
		labels := make([]string, 0, len(grp))
		for _, ent := range grp {
			ids = append(ids, ent.asset.ID)
			origin := "团队"
			if ent.asset.ProjectID != "" {
				origin = "项目"
			}
			labels = append(labels, fmt.Sprintf("%s「%s」[%s]", origin, ent.asset.Name, strings.Join(ent.labels, ", ")))
		}
		snap.Conflicts = append(snap.Conflicts, domain.HarnessConflict{
			Kind:         grp[0].asset.Kind,
			Slug:         grp[0].asset.Slug,
			Reason:       fmt.Sprintf("存在同标识（%s:%s）资产冲突，请声明替代关系或调整作用域/标识", grp[0].asset.Kind, grp[0].asset.Slug),
			AssetIDs:     ids,
			SourceLabels: labels,
		})
	}

	for _, ent := range surviving {
		var replaced []string
		for _, tid := range ent.replacesIDs {
			if _, ok := byAsset[tid]; ok {
				replaced = append(replaced, tid)
			}
		}
		snap.Items = append(snap.Items, domain.HarnessResolvedItem{
			AssetID:          ent.asset.ID,
			VersionID:        ent.version.ID,
			VersionNo:        ent.version.VersionNo,
			Kind:             ent.asset.Kind,
			Slug:             ent.asset.Slug,
			Name:             ent.asset.Name,
			Description:      ent.asset.Description,
			ScopeProjectID:   ent.asset.ProjectID,
			ContentSHA256:    ent.version.ContentSHA256,
			Mode:             ent.mode,
			BindingIDs:       ent.bindingIDs,
			SourceLabels:     ent.labels,
			ReplacedAssetIDs: replaced,
		})
	}
	return snap, nil
}

// BuildStageSnapshot freezes Harness selections for every executable step inside a StageActivation.
// If any step encounters an unresolved conflict, it returns a descriptive error (fail-closed).
func (s *Service) BuildStageSnapshot(
	ctx context.Context,
	projectID string,
	stageKey domain.StageKey,
	defaultSOP domain.StageSOP,
	plan *domain.ExecutionPlan,
	subSOPs map[string]domain.StageSOP,
	repoKeyForNode func(spec domain.PlanNodeSpec) string,
) (*domain.HarnessSnapshot, error) {
	noCodeAccess := stageKey == domain.StageClarify
	stepsMap := make(map[string]domain.HarnessStepSnapshot)
	anyItem := false

	resolveStep := func(planNodeKey string, repoKey string, sopKey string, step domain.StepSpec) error {
		stSnap, err := s.ResolveForScope(ctx, ResolveInput{
			ProjectID:    projectID,
			RepoKey:      repoKey,
			StageKey:     stageKey,
			SOPKey:       sopKey,
			StepKey:      step.Key,
			NoCodeAccess: noCodeAccess,
		})
		if err != nil {
			return err
		}
		if len(stSnap.Conflicts) > 0 {
			c := stSnap.Conflicts[0]
			target := string(stageKey) + "/" + step.Key
			if planNodeKey != "" {
				target = planNodeKey + ":" + step.Key
			}
			return fmt.Errorf("%w: 步骤 %s 的 Harness 存在冲突：%s（涉及：%s）", ErrConflict, target, c.Reason, strings.Join(c.SourceLabels, " vs "))
		}
		if len(stSnap.Items) > 0 {
			stSnap.PlanNodeKey = planNodeKey
			stSnap.RepoKey = repoKey
			stepsMap[domain.HarnessStepSnapshotKey(planNodeKey, step.Key)] = stSnap
			anyItem = true
		}
		return nil
	}

	if stageKey == domain.StageImplement && plan != nil && len(plan.Nodes) > 0 {
		for _, pn := range plan.Nodes {
			sop := defaultSOP
			if pnSOPKey := pn.EffectiveSOPKey(); pnSOPKey != "" && pnSOPKey != domain.SOPKeyDefault {
				if sub, ok := subSOPs[pnSOPKey]; ok {
					sop = sub
				}
			}
			rk := ""
			if repoKeyForNode != nil {
				rk = strings.TrimSpace(repoKeyForNode(pn))
			}
			for _, st := range sop.Steps {
				if err := resolveStep(pn.ID, rk, sop.EffectiveSOPKey(), st); err != nil {
					return nil, err
				}
			}
		}
		if fg, hasFG := subSOPs[domain.SOPKeyFinalGate]; hasFG {
			rk := ""
			if repoKeyForNode != nil {
				rk = strings.TrimSpace(repoKeyForNode(domain.PlanNodeSpec{SOPKey: domain.SOPKeyFinalGate, RepoKey: fg.TargetRepo}))
			}
			for _, st := range fg.Steps {
				if err := resolveStep(domain.SOPKeyFinalGate, rk, fg.EffectiveSOPKey(), st); err != nil {
					return nil, err
				}
			}
		}
	} else {
		for _, st := range defaultSOP.Steps {
			if err := resolveStep("", strings.TrimSpace(defaultSOP.TargetRepo), defaultSOP.EffectiveSOPKey(), st); err != nil {
				return nil, err
			}
		}
	}

	if !anyItem {
		return nil, nil
	}
	return &domain.HarnessSnapshot{
		FrozenAt: time.Now().UTC(),
		Steps:    stepsMap,
	}, nil
}

// StepRuleContent holds an immutable published Rule body ready for runtime execution.
type StepRuleContent struct {
	Item domain.HarnessResolvedItem
	Body string
}

// LoadStepRules resolves immutable Rule bodies from harness_versions for a frozen step snapshot.
func (s *Service) LoadStepRules(ctx context.Context, snap *domain.HarnessStepSnapshot) ([]StepRuleContent, error) {
	if snap == nil || len(snap.Items) == 0 {
		return nil, nil
	}
	out := make([]StepRuleContent, 0, len(snap.Items))
	for _, item := range snap.Items {
		if item.Kind != domain.HarnessKindRule {
			continue
		}
		ver, err := s.store.GetHarnessVersion(ctx, item.VersionID)
		if err != nil {
			return nil, fmt.Errorf("读取冻结规范版本 %s (v%d) 失败: %w", item.Slug, item.VersionNo, err)
		}
		body := ver.Bundle.EntryMarkdown(domain.HarnessKindRule)
		if strings.TrimSpace(body) == "" {
			return nil, fmt.Errorf("冻结规范版本 %s (v%d) 正文为空", item.Slug, item.VersionNo)
		}
		out = append(out, StepRuleContent{Item: item, Body: body})
	}
	return out, nil
}

// StepSkillContent holds an immutable published Skill bundle ready for runtime execution.
type StepSkillContent struct {
	Item      domain.HarnessResolvedItem
	Bundle    domain.HarnessBundle
	EntryBody string
}

// LoadStepSkills resolves immutable Skill bundles from harness_versions for a frozen step snapshot.
func (s *Service) LoadStepSkills(ctx context.Context, snap *domain.HarnessStepSnapshot) ([]StepSkillContent, error) {
	if snap == nil || len(snap.Items) == 0 {
		return nil, nil
	}
	out := make([]StepSkillContent, 0, len(snap.Items))
	for _, item := range snap.Items {
		if item.Kind != domain.HarnessKindSkill {
			continue
		}
		ver, err := s.store.GetHarnessVersion(ctx, item.VersionID)
		if err != nil {
			return nil, fmt.Errorf("读取冻结技能版本 %s (v%d) 失败: %w", item.Slug, item.VersionNo, err)
		}
		entry := ver.Bundle.EntryMarkdown(domain.HarnessKindSkill)
		if strings.TrimSpace(entry) == "" {
			return nil, fmt.Errorf("冻结技能版本 %s (v%d) 的 SKILL.md 正文为空", item.Slug, item.VersionNo)
		}
		out = append(out, StepSkillContent{
			Item:      item,
			Bundle:    ver.Bundle,
			EntryBody: entry,
		})
	}
	return out, nil
}

func bindingMatchesScope(b domain.HarnessBinding, in ResolveInput) bool {
	if b.ProjectID != "" && b.ProjectID != strings.TrimSpace(in.ProjectID) {
		return false
	}
	if in.NoCodeAccess {
		// Product clarify sandbox only receives bindings explicitly scoped to clarify without repo binding.
		if b.StageKey != domain.StageClarify || b.RepoKey != "" {
			return false
		}
	}
	if b.RepoKey != "" && b.RepoKey != strings.TrimSpace(in.RepoKey) {
		return false
	}
	if b.StageKey != "" && b.StageKey != in.StageKey {
		return false
	}
	if b.SOPKey != "" && b.SOPKey != strings.TrimSpace(in.SOPKey) {
		return false
	}
	if b.StepKey != "" && b.StepKey != strings.TrimSpace(in.StepKey) {
		return false
	}
	return true
}

func bundleHasCodeAttachments(kind domain.HarnessKind, b domain.HarnessBundle) bool {
	if kind == domain.HarnessKindRule {
		return false
	}
	for _, f := range b.Files {
		if f.Executable || strings.HasPrefix(f.Path, "scripts/") {
			return true
		}
	}
	return false
}

func formatBindingSourceLabel(b domain.HarnessBinding) string {
	var parts []string
	if b.ProjectID == "" {
		parts = append(parts, "团队默认")
	} else {
		parts = append(parts, "项目范围")
	}
	if b.RepoKey != "" {
		parts = append(parts, "仓库:"+b.RepoKey)
	}
	if b.StageKey != "" {
		parts = append(parts, "阶段:"+string(b.StageKey))
	}
	if b.SOPKey != "" {
		parts = append(parts, "模板:"+b.SOPKey)
	}
	if b.StepKey != "" {
		parts = append(parts, "步骤:"+b.StepKey)
	}
	return strings.Join(parts, " · ")
}

func resolveInputBundle(kind domain.HarnessKind, bundle *domain.HarnessBundle, content string) (domain.HarnessBundle, error) {
	if bundle != nil && len(bundle.Files) > 0 {
		return *bundle, nil
	}
	if strings.TrimSpace(content) != "" {
		entry := domain.HarnessRuleEntryFile
		if kind == domain.HarnessKindSkill {
			entry = domain.HarnessSkillEntryFile
		}
		return domain.HarnessBundle{
			Files: []domain.HarnessFile{{Path: entry, Content: content}},
		}, nil
	}
	return domain.HarnessBundle{}, fmt.Errorf("缺少资产文件内容")
}

func valueOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nonNilVersions(in []domain.HarnessVersion) []domain.HarnessVersion {
	if in == nil {
		return []domain.HarnessVersion{}
	}
	return in
}

func nonNilBindings(in []domain.HarnessBinding) []domain.HarnessBinding {
	if in == nil {
		return []domain.HarnessBinding{}
	}
	return in
}

func repoNotFoundErr() error {
	return repo.ErrNotFound
}
