package harness

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

const (
	// MaxZipUploadBytes caps raw uploaded archive size.
	MaxZipUploadBytes = 16 * 1024 * 1024
	// MaxImportTotalBytes caps total uncompressed/copied bytes read during one archive or folder import.
	MaxImportTotalBytes = 16 * 1024 * 1024
	// MaxImportEntries caps total files scanned in one archive or folder import to prevent zip bombs.
	MaxImportEntries = 512
)

// BundleImportPreviewItem represents one Skill or Rule candidate parsed from a ZIP archive or local directory.
type BundleImportPreviewItem struct {
	Index             int                  `json:"index"`
	SourceLabel       string               `json:"sourceLabel"`
	Kind              domain.HarnessKind   `json:"kind"`
	Slug              string               `json:"slug"`
	Name              string               `json:"name"`
	Description       string               `json:"description,omitempty"`
	Bundle            domain.HarnessBundle `json:"bundle"`
	FileCount         int                  `json:"fileCount"`
	TotalBytes        int                  `json:"totalBytes"`
	SHA256            string               `json:"sha256,omitempty"`
	Conflict          bool                 `json:"conflict"`
	ExistingAssetID   string               `json:"existingAssetId,omitempty"`
	ExistingAssetName string               `json:"existingAssetName,omitempty"`
	ValidationError   string               `json:"validationError,omitempty"`
}

// BundleImportDecision submits a validated bundle candidate with collision resolution for draft creation.
type BundleImportDecision struct {
	SourceLabel string               `json:"sourceLabel,omitempty"`
	Kind        domain.HarnessKind   `json:"kind"`
	Slug        string               `json:"slug"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Bundle      domain.HarnessBundle `json:"bundle"`
	Action      string               `json:"action,omitempty"` // create | update_draft | copy | skip
}

type collectedImportFile struct {
	relPath    string
	raw        []byte
	executable bool
}

// PreviewZIPImport safely unpacks a ZIP archive in memory (no symlink/traversal/script execution)
// and detects Skill directories and standalone Markdown Rule files.
func (s *Service) PreviewZIPImport(ctx context.Context, projectID, zipFilename string, zipBytes []byte) ([]BundleImportPreviewItem, error) {
	if len(zipBytes) == 0 {
		return nil, fmt.Errorf("%w: 上传的 ZIP 文件为空", ErrInvalid)
	}
	if int64(len(zipBytes)) > MaxZipUploadBytes {
		return nil, fmt.Errorf("%w: ZIP 文件大小超出上限（最大 %d MB）", ErrInvalid, MaxZipUploadBytes/(1024*1024))
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("%w: ZIP 文件格式无效或已损坏: %v", ErrInvalid, err)
	}

	collected := make([]collectedImportFile, 0, len(zr.File))
	seenPaths := make(map[string]bool, len(zr.File))
	var totalBytes int64
	entryCount := 0

	for _, f := range zr.File {
		entryCount++
		if entryCount > MaxImportEntries {
			return nil, fmt.Errorf("%w: 压缩包条目数超出上限（最多 %d 个）", ErrInvalid, MaxImportEntries)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: 压缩包包含非法符号链接 %q，已拒绝导入", ErrInvalid, f.Name)
		}

		rawName := strings.ReplaceAll(strings.TrimSpace(f.Name), "\\", "/")
		isDir := strings.HasSuffix(rawName, "/") || f.FileInfo().IsDir()
		trimmed := strings.TrimSuffix(rawName, "/")
		if trimmed == "" || trimmed == "." {
			continue
		}
		rel, err := domain.NormalizeHarnessRelPath(trimmed)
		if err != nil {
			return nil, fmt.Errorf("%w: 压缩包条目路径非法 %q: %v", ErrInvalid, f.Name, err)
		}
		if hasIgnoredImportSegment(rel) {
			continue
		}
		if isDir {
			continue
		}
		if seenPaths[rel] {
			return nil, fmt.Errorf("%w: 压缩包内存在规范化后重复的路径 %q", ErrInvalid, rel)
		}
		seenPaths[rel] = true

		remaining := int64(MaxImportTotalBytes) - totalBytes
		if remaining <= 0 {
			return nil, fmt.Errorf("%w: 解压总字节数超出安全上限（最大 %d MB）", ErrInvalid, MaxImportTotalBytes/(1024*1024))
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("%w: 读取压缩包条目 %q 失败: %v", ErrInvalid, rel, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%w: 解压条目 %q 失败: %v", ErrInvalid, rel, readErr)
		}
		totalBytes += int64(len(raw))
		if totalBytes > MaxImportTotalBytes {
			return nil, fmt.Errorf("%w: 解压总字节数超出安全上限（最大 %d MB）", ErrInvalid, MaxImportTotalBytes/(1024*1024))
		}

		collected = append(collected, collectedImportFile{
			relPath:    rel,
			raw:        raw,
			executable: (f.Mode() & 0o111) != 0,
		})
	}

	baseStem := strings.TrimSuffix(filepath.Base(strings.TrimSpace(zipFilename)), filepath.Ext(strings.TrimSpace(zipFilename)))
	if baseStem == "" || baseStem == "." || baseStem == "/" {
		baseStem = "imported-skill"
	}
	return s.buildBundlePreviewItems(ctx, strings.TrimSpace(projectID), baseStem, collected)
}

// PreviewLocalDirImport reads an operator-specified local directory without following symlinks
// or executing scripts, yielding identical bundle structures and SHA-256 digests as ZIP import.
func (s *Service) PreviewLocalDirImport(ctx context.Context, projectID, dirPath string) ([]BundleImportPreviewItem, error) {
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: 目录路径不能为空", ErrInvalid)
	}
	cleanRoot := filepath.Clean(trimmed)
	vol := filepath.VolumeName(cleanRoot)
	if cleanRoot == "/" || cleanRoot == vol+string(filepath.Separator) || cleanRoot == "." {
		return nil, fmt.Errorf("%w: 请填写明确的具体资产目录绝对路径", ErrInvalid)
	}
	rootInfo, err := os.Lstat(cleanRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: 指定目录不存在: %s", ErrInvalid, cleanRoot)
		}
		return nil, fmt.Errorf("%w: 读取目录失败: %v", ErrInvalid, err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: 不允许从符号链接根目录导入: %s", ErrInvalid, cleanRoot)
	}
	if !rootInfo.IsDir() {
		return nil, fmt.Errorf("%w: 指定路径不是文件夹: %s", ErrInvalid, cleanRoot)
	}

	collected := make([]collectedImportFile, 0, 32)
	var totalBytes int64
	entryCount := 0

	var walkDir func(absDir, relPrefix string) error
	walkDir = func(absDir, relPrefix string) error {
		entries, err := os.ReadDir(absDir)
		if err != nil {
			return fmt.Errorf("%w: 读取目录 %q 失败: %v", ErrInvalid, absDir, err)
		}
		for _, ent := range entries {
			name := ent.Name()
			fullPath := filepath.Join(absDir, name)
			info, lerr := os.Lstat(fullPath)
			if lerr != nil {
				return fmt.Errorf("%w: 检查路径 %q 失败: %v", ErrInvalid, fullPath, lerr)
			}
			relPath := name
			if relPrefix != "" {
				relPath = relPrefix + "/" + name
			}
			normRel, normErr := domain.NormalizeHarnessRelPath(relPath)
			if normErr != nil {
				return fmt.Errorf("%w: 路径 %q 非法: %v", ErrInvalid, relPath, normErr)
			}
			if hasIgnoredImportSegment(normRel) {
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("%w: 目录包含符号链接 %q，已拒绝导入", ErrInvalid, normRel)
				}
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: 目录包含符号链接 %q，已拒绝导入", ErrInvalid, normRel)
			}

			entryCount++
			if entryCount > MaxImportEntries {
				return fmt.Errorf("%w: 目录文件总数超出安全上限（最多 %d 个）", ErrInvalid, MaxImportEntries)
			}

			if info.IsDir() {
				if err := walkDir(fullPath, normRel); err != nil {
					return err
				}
				continue
			}

			remaining := int64(MaxImportTotalBytes) - totalBytes
			if remaining <= 0 {
				return fmt.Errorf("%w: 目录总字节数超出安全上限（最大 %d MB）", ErrInvalid, MaxImportTotalBytes/(1024*1024))
			}
			f, openErr := os.Open(fullPath)
			if openErr != nil {
				return fmt.Errorf("%w: 读取文件 %q 失败: %v", ErrInvalid, normRel, openErr)
			}
			raw, readErr := io.ReadAll(io.LimitReader(f, remaining+1))
			_ = f.Close()
			if readErr != nil {
				return fmt.Errorf("%w: 读取文件 %q 失败: %v", ErrInvalid, normRel, readErr)
			}
			totalBytes += int64(len(raw))
			if totalBytes > MaxImportTotalBytes {
				return fmt.Errorf("%w: 目录总字节数超出安全上限（最大 %d MB）", ErrInvalid, MaxImportTotalBytes/(1024*1024))
			}

			collected = append(collected, collectedImportFile{
				relPath:    normRel,
				raw:        raw,
				executable: (info.Mode() & 0o111) != 0,
			})
		}
		return nil
	}

	if err := walkDir(cleanRoot, ""); err != nil {
		return nil, err
	}

	rootBase := filepath.Base(cleanRoot)
	if rootBase == "" || rootBase == "." || rootBase == "/" {
		rootBase = "imported-skill"
	}
	return s.buildBundlePreviewItems(ctx, strings.TrimSpace(projectID), rootBase, collected)
}

// ApplyBundleImport validates and persists previewed Skill bundles / Rule documents as unpublished drafts.
func (s *Service) ApplyBundleImport(ctx context.Context, projectID string, decisions []BundleImportDecision) ([]domain.HarnessAsset, error) {
	var assets []domain.HarnessAsset
	err := s.store.WithTransaction(ctx, func(tx repo.Store) error {
		var err error
		assets, err = NewService(tx).applyBundleImport(ctx, projectID, decisions)
		return err
	})
	if err != nil {
		return nil, err
	}
	return assets, nil
}

func (s *Service) applyBundleImport(ctx context.Context, projectID string, decisions []BundleImportDecision) ([]domain.HarnessAsset, error) {
	projectID = strings.TrimSpace(projectID)
	results := make([]domain.HarnessAsset, 0, len(decisions))

	for _, d := range decisions {
		action := strings.ToLower(strings.TrimSpace(d.Action))
		if action == "skip" {
			continue
		}
		if err := domain.ValidateHarnessKind(d.Kind); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		slug := strings.TrimSpace(d.Slug)
		if slug == "" {
			slug = domain.NormalizeHarnessSlug(d.Name)
		}
		if err := domain.ValidateHarnessSlug(slug); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		canonBundle, _, err := domain.CanonicalizeHarnessBundle(d.Kind, d.Bundle)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrInvalid, slug, err)
		}
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = slug
		}
		desc := strings.TrimSpace(d.Description)

		existing, findErr := s.store.GetHarnessAssetBySlug(ctx, projectID, d.Kind, slug)
		if findErr == nil {
			switch action {
			case "update_draft":
				updated, err := s.UpdateDraft(ctx, UpdateDraftInput{
					AssetID:     existing.ID,
					Name:        &name,
					Description: &desc,
					Bundle:      &canonBundle,
				})
				if err != nil {
					return nil, err
				}
				results = append(results, updated)
				continue
			case "copy":
				freeSlug, err := s.findAvailableSlug(ctx, projectID, d.Kind, slug)
				if err != nil {
					return nil, err
				}
				slug = freeSlug
			default:
				return nil, fmt.Errorf("%w: 资产 %q 已存在（%s），请选择覆盖草稿、另存副本或跳过", ErrConflict, slug, existing.Name)
			}
		} else if !errors.Is(findErr, repoNotFoundErr()) {
			return nil, findErr
		}

		created, err := s.CreateAsset(ctx, CreateAssetInput{
			ProjectID:   projectID,
			Kind:        d.Kind,
			Slug:        slug,
			Name:        name,
			Description: desc,
			Bundle:      &canonBundle,
		})
		if err != nil {
			return nil, err
		}
		results = append(results, created)
	}
	return results, nil
}

func (s *Service) buildBundlePreviewItems(
	ctx context.Context,
	projectID string,
	archiveStem string,
	files []collectedImportFile,
) ([]BundleImportPreviewItem, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("%w: 未发现任何有效文件（压缩包为空或仅包含系统隐藏文件）", ErrInvalid)
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].relPath < files[j].relPath
	})

	// Discover Skill root directories (any directory containing SKILL.md).
	skillRootSet := make(map[string]bool)
	for _, f := range files {
		if strings.EqualFold(path.Base(f.relPath), domain.HarnessSkillEntryFile) {
			dir := path.Dir(f.relPath)
			skillRootSet[dir] = true
		}
	}

	skillRoots := make([]string, 0, len(skillRootSet))
	for r := range skillRootSet {
		skillRoots = append(skillRoots, r)
	}
	sort.Strings(skillRoots)

	// Reject nested SKILL.md directories cleanly so bundle ownership is unambiguous.
	for i := 0; i < len(skillRoots); i++ {
		for j := i + 1; j < len(skillRoots); j++ {
			a, b := skillRoots[i], skillRoots[j]
			if a == "." || strings.HasPrefix(b, a+"/") {
				return nil, fmt.Errorf("%w: 不允许嵌套 Skill 目录（%q 内包含 %q）", ErrInvalid, a, b)
			}
		}
	}

	bySkillRoot := make(map[string][]collectedImportFile, len(skillRoots))
	standaloneFiles := make([]collectedImportFile, 0)
	for _, f := range files {
		matchedRoot := ""
		for _, r := range skillRoots {
			if r == "." || f.relPath == r+"/"+path.Base(f.relPath) || strings.HasPrefix(f.relPath, r+"/") {
				matchedRoot = r
				break
			}
		}
		if matchedRoot != "" {
			relInside := f.relPath
			if matchedRoot != "." {
				relInside = strings.TrimPrefix(f.relPath, matchedRoot+"/")
			}
			// Canonicalize entry SKILL.md casing to exact "SKILL.md".
			if strings.EqualFold(relInside, domain.HarnessSkillEntryFile) {
				relInside = domain.HarnessSkillEntryFile
			}
			cp := f
			cp.relPath = relInside
			if relInside == domain.HarnessSkillEntryFile {
				cp.executable = false
			}
			bySkillRoot[matchedRoot] = append(bySkillRoot[matchedRoot], cp)
		} else {
			standaloneFiles = append(standaloneFiles, f)
		}
	}

	items := make([]BundleImportPreviewItem, 0, len(skillRoots)+len(standaloneFiles))
	idx := 0

	for _, root := range skillRoots {
		group := bySkillRoot[root]
		rawStem := archiveStem
		sourceLabel := archiveStem + "/"
		if root != "." {
			rawStem = path.Base(root)
			sourceLabel = root + "/"
		}
		slug := domain.NormalizeHarnessSlug(rawStem)
		hFiles, totalBytes, entryText := toHarnessFiles(group)
		fmName, fmDesc := domain.ParseHarnessFrontmatter(entryText)
		name := fmName
		if name == "" {
			name = rawStem
		}
		it := s.finalizeBundlePreviewItem(ctx, projectID, idx, sourceLabel, domain.HarnessKindSkill, slug, name, fmDesc, hFiles, totalBytes)
		items = append(items, it)
		idx++
	}

	for _, sf := range standaloneFiles {
		if !strings.EqualFold(path.Ext(sf.relPath), ".md") {
			continue
		}
		hFiles, totalBytes, entryText := toHarnessFiles([]collectedImportFile{{
			relPath:    domain.HarnessRuleEntryFile,
			raw:        sf.raw,
			executable: false,
		}})
		stem := strings.TrimSuffix(path.Base(sf.relPath), path.Ext(sf.relPath))
		slug := domain.NormalizeHarnessSlug(stem)
		fmName, fmDesc := domain.ParseHarnessFrontmatter(entryText)
		name := fmName
		if name == "" {
			name = stem
		}
		it := s.finalizeBundlePreviewItem(ctx, projectID, idx, sf.relPath, domain.HarnessKindRule, slug, name, fmDesc, hFiles, totalBytes)
		items = append(items, it)
		idx++
	}

	if len(items) == 0 {
		return nil, fmt.Errorf("%w: 未在导入内容中找到 SKILL.md 或 Markdown 规范文件（.md）", ErrInvalid)
	}
	return items, nil
}

func (s *Service) finalizeBundlePreviewItem(
	ctx context.Context,
	projectID string,
	idx int,
	sourceLabel string,
	kind domain.HarnessKind,
	slug, name, desc string,
	files []domain.HarnessFile,
	totalBytes int,
) BundleImportPreviewItem {
	it := BundleImportPreviewItem{
		Index:       idx,
		SourceLabel: sourceLabel,
		Kind:        kind,
		Slug:        slug,
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(desc),
		Bundle:      domain.HarnessBundle{Files: files},
		FileCount:   len(files),
		TotalBytes:  totalBytes,
	}
	if it.Name == "" {
		it.Name = slug
	}
	if err := domain.ValidateHarnessSlug(slug); err != nil {
		it.ValidationError = err.Error()
		return it
	}
	canon, sha, err := domain.CanonicalizeHarnessBundle(kind, it.Bundle)
	if err != nil {
		it.ValidationError = err.Error()
		return it
	}
	it.Bundle = canon
	it.FileCount = len(canon.Files)
	it.SHA256 = sha

	if existing, err := s.store.GetHarnessAssetBySlug(ctx, projectID, kind, slug); err == nil {
		it.Conflict = true
		it.ExistingAssetID = existing.ID
		it.ExistingAssetName = existing.Name
	}
	return it
}

func toHarnessFiles(src []collectedImportFile) (files []domain.HarnessFile, totalBytes int, entryText string) {
	files = make([]domain.HarnessFile, 0, len(src))
	for _, f := range src {
		totalBytes += len(f.raw)
		hf := domain.HarnessFile{
			Path:       f.relPath,
			Executable: f.executable,
		}
		if utf8.Valid(f.raw) && !bytes.ContainsRune(f.raw, 0) {
			hf.Content = string(f.raw)
			if f.relPath == domain.HarnessSkillEntryFile || f.relPath == domain.HarnessRuleEntryFile {
				entryText = hf.Content
			}
		} else {
			hf.Base64Content = base64.StdEncoding.EncodeToString(f.raw)
		}
		files = append(files, hf)
	}
	return files, totalBytes, entryText
}

func hasIgnoredImportSegment(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		switch seg {
		case "__MACOSX", ".DS_Store", ".git", "node_modules", ".svn", ".hg", "Thumbs.db":
			return true
		}
	}
	return false
}
