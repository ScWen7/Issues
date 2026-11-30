package domain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// HarnessKind distinguishes platform-managed rule vs multi-file skill assets.
type HarnessKind string

const (
	HarnessKindRule  HarnessKind = "rule"
	HarnessKindSkill HarnessKind = "skill"
)

// HarnessBindingMode controls whether a skill is exposed lazily by index or pinned into step context.
type HarnessBindingMode string

const (
	HarnessModeDefault HarnessBindingMode = "default"
	HarnessModePinned  HarnessBindingMode = "pinned"
)

const (
	HarnessRuleEntryFile     = "RULE.md"
	HarnessSkillEntryFile    = "SKILL.md"
	HarnessMaxFilesPerBundle = 128
	HarnessMaxBundleBytes    = 4 * 1024 * 1024
)

// HarnessFile stores one file inside a Rule or Skill bundle.
type HarnessFile struct {
	Path          string `json:"path"`
	Content       string `json:"content,omitempty"`
	Base64Content string `json:"base64Content,omitempty"`
	Executable    bool   `json:"executable,omitempty"`
}

// IsBinary reports whether the file carries base64-encoded binary content.
func (f HarnessFile) IsBinary() bool {
	return strings.TrimSpace(f.Base64Content) != ""
}

// RawBytes decodes and returns the exact byte slice represented by this file.
func (f HarnessFile) RawBytes() ([]byte, error) {
	if strings.TrimSpace(f.Base64Content) != "" {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(f.Base64Content))
		if err != nil {
			return nil, fmt.Errorf("文件 %q Base64 编码不合法: %w", f.Path, err)
		}
		return raw, nil
	}
	return []byte(f.Content), nil
}

// HarnessBundle is an ordered, path-validated file tree belonging to a Rule or Skill.
type HarnessBundle struct {
	Files []HarnessFile `json:"files"`
}

// FileByPath looks up a canonical relative path inside the bundle.
func (b HarnessBundle) FileByPath(rel string) (HarnessFile, bool) {
	rel = strings.TrimSpace(rel)
	for _, f := range b.Files {
		if f.Path == rel {
			return f, true
		}
	}
	return HarnessFile{}, false
}

// EntryMarkdown returns RULE.md or SKILL.md content when present.
func (b HarnessBundle) EntryMarkdown(kind HarnessKind) string {
	target := HarnessSkillEntryFile
	if kind == HarnessKindRule {
		target = HarnessRuleEntryFile
	}
	if f, ok := b.FileByPath(target); ok && !f.IsBinary() {
		return f.Content
	}
	return ""
}

// HarnessAsset represents a team-global (ProjectID == "") or project-scoped Rule or Skill
// with an editable draft bundle and an optional pointer to its latest immutable published version.
type HarnessAsset struct {
	ID                    string        `json:"id"`
	ProjectID             string        `json:"projectId"` // "" means team-shared global asset
	Kind                  HarnessKind   `json:"kind"`
	Slug                  string        `json:"slug"`
	Name                  string        `json:"name"`
	Description           string        `json:"description,omitempty"`
	DraftBundle           HarnessBundle `json:"draftBundle"`
	DraftSHA256           string        `json:"draftSha256"`
	PublishedVersionID    string        `json:"publishedVersionId,omitempty"`
	PublishedVersionNo    int           `json:"publishedVersionNo,omitempty"`
	PublishedSHA256       string        `json:"publishedSha256,omitempty"`
	HasUnpublishedChanges bool          `json:"hasUnpublishedChanges"`
	ArchivedAt            *time.Time    `json:"archivedAt,omitempty"`
	CreatedAt             time.Time     `json:"createdAt"`
	UpdatedAt             time.Time     `json:"updatedAt"`
}

// ComputeUnpublishedChanges reports whether the draft differs from the latest published version.
func (a HarnessAsset) ComputeUnpublishedChanges() bool {
	if strings.TrimSpace(a.PublishedVersionID) == "" {
		return true
	}
	return strings.TrimSpace(a.DraftSHA256) != strings.TrimSpace(a.PublishedSHA256)
}

// HarnessVersion stores one immutable published snapshot of a HarnessAsset.
type HarnessVersion struct {
	ID            string        `json:"id"`
	AssetID       string        `json:"assetId"`
	VersionNo     int           `json:"versionNo"`
	ContentSHA256 string        `json:"contentSha256"`
	Bundle        HarnessBundle `json:"bundle"`
	ReleaseNote   string        `json:"releaseNote,omitempty"`
	PublishedAt   time.Time     `json:"publishedAt"`
}

// HarnessBinding declares where a HarnessAsset applies.
// Empty ProjectID represents a team-wide default binding inherited by all projects;
// empty RepoKey / StageKey / SOPKey / StepKey act as wildcards on their respective dimension.
type HarnessBinding struct {
	ID              string             `json:"id"`
	ProjectID       string             `json:"projectId"` // "" = team default binding
	AssetID         string             `json:"assetId"`
	RepoKey         string             `json:"repoKey,omitempty"`
	StageKey        StageKey           `json:"stageKey,omitempty"`
	SOPKey          string             `json:"sopKey,omitempty"`
	StepKey         string             `json:"stepKey,omitempty"`
	Mode            HarnessBindingMode `json:"mode,omitempty"` // default | pinned
	ReplacesAssetID string             `json:"replacesAssetId,omitempty"`
	CreatedAt       time.Time          `json:"createdAt"`
	UpdatedAt       time.Time          `json:"updatedAt"`
}

// EffectiveMode returns normalized binding mode ("default" unless "pinned").
func (b HarnessBinding) EffectiveMode() HarnessBindingMode {
	if b.Mode == HarnessModePinned {
		return HarnessModePinned
	}
	return HarnessModeDefault
}

// HarnessSyncFile tracks a platform-managed Rule/Skill file synced into a business repo checkout.
type HarnessSyncFile struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"projectId"`
	RepoKey      string    `json:"repoKey,omitempty"`
	CheckoutRoot string    `json:"checkoutRoot"`
	RelPath      string    `json:"relPath"`
	TargetFormat string    `json:"targetFormat"`
	AssetID      string    `json:"assetId"`
	VersionID    string    `json:"versionId"`
	FileSHA256   string    `json:"fileSha256"`
	SyncedAt     time.Time `json:"syncedAt"`
}

// HarnessResolvedItem captures one published asset version selected for a specific scope.
type HarnessResolvedItem struct {
	AssetID          string             `json:"assetId"`
	VersionID        string             `json:"versionId"`
	VersionNo        int                `json:"versionNo"`
	Kind             HarnessKind        `json:"kind"`
	Slug             string             `json:"slug"`
	Name             string             `json:"name"`
	Description      string             `json:"description,omitempty"`
	ScopeProjectID   string             `json:"scopeProjectId,omitempty"` // "" = team asset, non-empty = project asset
	ContentSHA256    string             `json:"contentSha256"`
	Mode             HarnessBindingMode `json:"mode"`
	BindingIDs       []string           `json:"bindingIds,omitempty"`
	SourceLabels     []string           `json:"sourceLabels,omitempty"`
	ReplacedAssetIDs []string           `json:"replacedAssetIds,omitempty"`
}

// HarnessConflict represents an unresolved collision blocking safe dispatch.
type HarnessConflict struct {
	Kind         HarnessKind `json:"kind"`
	Slug         string      `json:"slug"`
	Reason       string      `json:"reason"`
	AssetIDs     []string    `json:"assetIds,omitempty"`
	SourceLabels []string    `json:"sourceLabels,omitempty"`
}

// HarnessStepSnapshot freezes resolved Harness assets for one step inside a StageActivation.
type HarnessStepSnapshot struct {
	PlanNodeKey string                `json:"planNodeKey,omitempty"`
	StepKey     string                `json:"stepKey"`
	RepoKey     string                `json:"repoKey,omitempty"`
	Items       []HarnessResolvedItem `json:"items,omitempty"`
	Conflicts   []HarnessConflict     `json:"conflicts,omitempty"`
}

// HarnessSnapshot freezes all step-level Harness selections onto NodeActivation at stage start.
type HarnessSnapshot struct {
	FrozenAt time.Time                      `json:"frozenAt"`
	Steps    map[string]HarnessStepSnapshot `json:"steps,omitempty"`
}

// HarnessStepSnapshotKey returns the canonical map key inside HarnessSnapshot.Steps.
func HarnessStepSnapshotKey(planNodeKey, stepKey string) string {
	return strings.TrimSpace(planNodeKey) + ":" + strings.TrimSpace(stepKey)
}

// ForStep returns the frozen snapshot for (planNodeKey, stepKey) if present.
func (s *HarnessSnapshot) ForStep(planNodeKey, stepKey string) *HarnessStepSnapshot {
	if s == nil || len(s.Steps) == 0 {
		return nil
	}
	if step, ok := s.Steps[HarnessStepSnapshotKey(planNodeKey, stepKey)]; ok {
		cp := step
		return &cp
	}
	return nil
}

// VersionDigest returns a deterministic SHA-256 digest representing every frozen step/version pair.
func (s *HarnessSnapshot) VersionDigest() string {
	if s == nil || len(s.Steps) == 0 {
		return ""
	}
	keys := make([]string, 0, len(s.Steps))
	for k := range s.Steps {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	h := sha256.New()
	for _, k := range keys {
		st := s.Steps[k]
		h.Write([]byte(k))
		h.Write([]byte{0})
		for _, item := range st.Items {
			h.Write([]byte(item.AssetID))
			h.Write([]byte{0})
			h.Write([]byte(item.VersionID))
			h.Write([]byte{0})
			h.Write([]byte(item.ContentSHA256))
			h.Write([]byte{0})
			h.Write([]byte(item.Mode))
			h.Write([]byte{'\n'})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ValidateHarnessKind ensures kind is rule or skill.
func ValidateHarnessKind(kind HarnessKind) error {
	switch kind {
	case HarnessKindRule, HarnessKindSkill:
		return nil
	default:
		return fmt.Errorf("不支持的 Harness 资产类型 %q（仅支持 rule 或 skill）", kind)
	}
}

// NormalizeHarnessSlug derives a stable lowercase identifier from user input or filename.
func NormalizeHarnessSlug(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	raw = strings.TrimSuffix(raw, ".md")
	raw = strings.TrimSuffix(raw, ".zip")
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_':
			if b.Len() > 0 && !lastDash {
				b.WriteRune(r)
				lastDash = r == '-'
			}
		default:
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "asset"
	}
	if (out[0] < 'a' || out[0] > 'z') && (out[0] < '0' || out[0] > '9') {
		out = "a-" + strings.TrimLeft(out, "-_")
	}
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], "-_")
	}
	return out
}

// ValidateHarnessSlug checks that slug matches ^[a-z0-9][a-z0-9_-]{0,63}$.
func ValidateHarnessSlug(slug string) error {
	slug = strings.TrimSpace(slug)
	if len(slug) == 0 || len(slug) > 64 {
		return fmt.Errorf("标识 slug 长度必须在 1–64 个字符之间")
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlnum {
			return fmt.Errorf("标识 slug %q 必须以小写字母或数字开头", slug)
		}
		if !isAlnum && c != '-' && c != '_' {
			return fmt.Errorf("标识 slug %q 仅允许小写字母、数字、- 或 _", slug)
		}
	}
	return nil
}

// NormalizeHarnessRelPath validates and canonicalizes a relative path inside a HarnessBundle.
func NormalizeHarnessRelPath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("文件路径包含非法空字符")
	}
	p := strings.TrimSpace(raw)
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" {
		return "", fmt.Errorf("文件路径不能为空")
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("不允许绝对路径 %q", raw)
	}
	if len(p) >= 2 && unicode.IsLetter(rune(p[0])) && p[1] == ':' {
		return "", fmt.Errorf("不允许盘符路径 %q", raw)
	}
	parts := strings.Split(p, "/")
	clean := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("路径 %q 包含非法相对段 %q", raw, seg)
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "", fmt.Errorf("文件路径 %q 无效", raw)
	}
	return strings.Join(clean, "/"), nil
}

// CanonicalizeHarnessBundle validates paths, enforces kind invariants, sorts files by path,
// and computes the single canonical SHA-256 hex digest covering path, executable bit, and bytes.
func CanonicalizeHarnessBundle(kind HarnessKind, b HarnessBundle) (HarnessBundle, string, error) {
	if err := ValidateHarnessKind(kind); err != nil {
		return HarnessBundle{}, "", err
	}
	if len(b.Files) == 0 {
		return HarnessBundle{}, "", fmt.Errorf("资产文件内容不能为空")
	}
	if len(b.Files) > HarnessMaxFilesPerBundle {
		return HarnessBundle{}, "", fmt.Errorf("单资产最多允许 %d 个文件（当前 %d）", HarnessMaxFilesPerBundle, len(b.Files))
	}

	seen := make(map[string]bool, len(b.Files))
	norm := make([]HarnessFile, 0, len(b.Files))
	rawByPath := make(map[string][]byte, len(b.Files))
	totalBytes := 0
	for _, f := range b.Files {
		rel, err := NormalizeHarnessRelPath(f.Path)
		if err != nil {
			return HarnessBundle{}, "", err
		}
		if seen[rel] {
			return HarnessBundle{}, "", fmt.Errorf("存在重复文件路径 %q", rel)
		}
		seen[rel] = true

		raw, err := f.RawBytes()
		if err != nil {
			return HarnessBundle{}, "", err
		}
		totalBytes += len(raw)
		if totalBytes > HarnessMaxBundleBytes {
			return HarnessBundle{}, "", fmt.Errorf("资产包总大小超过限制（最大 %d 字节）", HarnessMaxBundleBytes)
		}

		nf := HarnessFile{
			Path:          rel,
			Content:       f.Content,
			Base64Content: strings.TrimSpace(f.Base64Content),
			Executable:    f.Executable,
		}
		if nf.IsBinary() {
			nf.Content = ""
		}
		norm = append(norm, nf)
		rawByPath[rel] = raw
	}

	switch kind {
	case HarnessKindRule:
		if len(norm) != 1 || norm[0].Path != HarnessRuleEntryFile {
			return HarnessBundle{}, "", fmt.Errorf("Rule 资产仅允许且必须包含单个文件 %s", HarnessRuleEntryFile)
		}
		if norm[0].IsBinary() || strings.TrimSpace(norm[0].Content) == "" {
			return HarnessBundle{}, "", fmt.Errorf("Rule 资产正文 %s 不能为空", HarnessRuleEntryFile)
		}
		norm[0].Executable = false
	case HarnessKindSkill:
		foundEntry := false
		for _, f := range norm {
			if f.Path == HarnessSkillEntryFile {
				foundEntry = true
				if f.IsBinary() || strings.TrimSpace(f.Content) == "" {
					return HarnessBundle{}, "", fmt.Errorf("Skill 入口文件 %s 必须为非空 Markdown 文本", HarnessSkillEntryFile)
				}
				break
			}
		}
		if !foundEntry {
			return HarnessBundle{}, "", fmt.Errorf("Skill 资产根目录必须包含 %s", HarnessSkillEntryFile)
		}
	}

	sort.Slice(norm, func(i, j int) bool {
		return norm[i].Path < norm[j].Path
	})

	h := sha256.New()
	var lenBuf [8]byte
	for _, f := range norm {
		pathBytes := []byte(f.Path)
		binary.BigEndian.PutUint32(lenBuf[:4], uint32(len(pathBytes)))
		h.Write(lenBuf[:4])
		h.Write(pathBytes)
		if f.Executable {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		raw := rawByPath[f.Path]
		binary.BigEndian.PutUint64(lenBuf[:8], uint64(len(raw)))
		h.Write(lenBuf[:8])
		h.Write(raw)
	}

	return HarnessBundle{Files: norm}, hex.EncodeToString(h.Sum(nil)), nil
}

// ParseHarnessFrontmatter extracts optional name and description from YAML frontmatter
// or falls back to the first Markdown heading.
func ParseHarnessFrontmatter(markdown string) (name, description string) {
	norm := strings.ReplaceAll(markdown, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	bodyStart := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "---" {
				bodyStart = i + 1
				break
			}
			if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
				k := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
				v := strings.TrimSpace(trimmed[idx+1:])
				v = strings.Trim(v, `"'`)
				switch k {
				case "name":
					if name == "" {
						name = v
					}
				case "description":
					if description == "" {
						description = v
					}
				}
			}
		}
	}
	if name == "" {
		for i := bodyStart; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "#") {
				heading := strings.TrimSpace(strings.TrimLeft(t, "#"))
				if heading != "" {
					name = heading
					break
				}
			}
		}
	}
	return name, description
}
