package runtime

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// MaxHarnessRuleBudgetBytes bounds total rendered Harness prompt payload injected into a single attempt
// so providers do not hit context overflow silently.
const MaxHarnessRuleBudgetBytes = 256 * 1024

// HarnessDeliveryChannel returns the transport channel used to deliver Harness instructions to provider.
func HarnessDeliveryChannel(provider string) string {
	p := strings.TrimSpace(strings.ToLower(provider))
	if p == "" || p == "mock" {
		return "prompt_stdin"
	}
	if spec, ok := lookupProviderSpec(p); ok {
		switch spec.family {
		case cliFamilyCodex:
			return "codex_turn_input"
		case cliFamilyACP:
			return "acp_session_prompt"
		case cliFamilyStreamJSON:
			return "stream_json_stdin"
		}
	}
	return "prompt_stdin"
}

// FormatHarnessRuleBlock renders selected Harness Rules deterministically and enforces the byte budget.
func FormatHarnessRuleBlock(rules []HarnessRuleInput) (string, int, error) {
	return FormatHarnessPromptBlock(&HarnessExecutionInput{Rules: rules})
}

// FormatHarnessPromptBlock renders Rules, Pinned Skills (full SKILL.md), and Default Skill catalogs
// deterministically while enforcing MaxHarnessRuleBudgetBytes without silent truncation.
func FormatHarnessPromptBlock(h *HarnessExecutionInput) (string, int, error) {
	if h.IsEmpty() {
		return "", 0, nil
	}

	var (
		pinnedSkills  []HarnessSkillInput
		defaultSkills []HarnessSkillInput
	)
	for _, sk := range h.Skills {
		if sk.Mode == domain.HarnessModePinned {
			pinnedSkills = append(pinnedSkills, sk)
		} else {
			defaultSkills = append(defaultSkills, sk)
		}
	}

	type sizedEntry struct {
		label string
		bytes int
	}
	var (
		b          strings.Builder
		totalBytes int
		sized      []sizedEntry
	)

	if len(h.Rules) > 0 {
		b.WriteString("## 平台受控规范（Harness Rules）\n\n")
		b.WriteString("以下规范由平台按当前作用域冻结投放，本轮执行必须严格遵守：\n\n")
		for _, r := range h.Rules {
			scopeLabel := harnessScopeLabel(r.ScopeProjectID)
			shaShort := shortSHA8(r.ContentSHA256)
			body := strings.TrimSpace(r.Body)
			bodyBytes := len(body)
			totalBytes += bodyBytes
			sized = append(sized, sizedEntry{label: fmt.Sprintf("rule:%s(v%d, %dB)", r.Slug, r.VersionNo, bodyBytes), bytes: bodyBytes})

			fmt.Fprintf(&b, "### [%s] %s (`%s` · v%d · sha:%s)\n", scopeLabel, r.Name, r.Slug, r.VersionNo, shaShort)
			if len(r.SourceLabels) > 0 {
				fmt.Fprintf(&b, "- 命中来源：%s\n", strings.Join(r.SourceLabels, "、"))
			}
			if len(r.ReplacedSlugs) > 0 {
				fmt.Fprintf(&b, "- 已替代规则：%s\n", strings.Join(r.ReplacedSlugs, "、"))
			}
			b.WriteString("\n")
			b.WriteString(body)
			b.WriteString("\n\n")
		}
	}

	if len(pinnedSkills) > 0 {
		b.WriteString("## 平台固定技能（Pinned Harness Skills）\n\n")
		b.WriteString("以下技能已设为本步骤固定投放并预展开完整 `SKILL.md`；如需阅读配套脚本或参考附件，请调用 MCP 工具 `read_skill(slug, path)`：\n\n")
		for _, sk := range pinnedSkills {
			scopeLabel := harnessScopeLabel(sk.ScopeProjectID)
			shaShort := shortSHA8(sk.ContentSHA256)
			body := strings.TrimSpace(sk.EntryBody)
			bodyBytes := len(body)
			totalBytes += bodyBytes
			sized = append(sized, sizedEntry{label: fmt.Sprintf("skill:%s(v%d, %dB)", sk.Slug, sk.VersionNo, bodyBytes), bytes: bodyBytes})

			fmt.Fprintf(&b, "### [%s · Pinned] %s (`%s` · v%d · sha:%s)\n", scopeLabel, sk.Name, sk.Slug, sk.VersionNo, shaShort)
			if len(sk.SourceLabels) > 0 {
				fmt.Fprintf(&b, "- 命中来源：%s\n", strings.Join(sk.SourceLabels, "、"))
			}
			if len(sk.ReplacedSlugs) > 0 {
				fmt.Fprintf(&b, "- 已替代技能：%s\n", strings.Join(sk.ReplacedSlugs, "、"))
			}
			if attach := skillAttachmentPaths(sk.Files); len(attach) > 0 {
				fmt.Fprintf(&b, "- 配套附件（按需调用 `read_skill` 读取）：`%s`\n", strings.Join(attach, "`, `"))
			}
			b.WriteString("\n")
			b.WriteString(body)
			b.WriteString("\n\n")
		}
	}

	if len(defaultSkills) > 0 {
		b.WriteString("## 平台可用技能目录（按需调用 read_skill 读取）\n\n")
		b.WriteString("如任务涉及以下领域，请优先通过 `agentplatform-gate` 的 `list_skills` / `read_skill(slug, path)` 按需读取方法步骤与附件：\n\n")
		var idxBuf strings.Builder
		for _, sk := range defaultSkills {
			scopeLabel := harnessScopeLabel(sk.ScopeProjectID)
			attach := skillAttachmentPaths(sk.Files)
			fmt.Fprintf(&idxBuf, "- `%s`（%s · v%d）：%s", sk.Slug, scopeLabel, sk.VersionNo, sk.Name)
			if desc := strings.TrimSpace(sk.Description); desc != "" {
				fmt.Fprintf(&idxBuf, " — %s", desc)
			}
			if len(attach) > 0 {
				fmt.Fprintf(&idxBuf, "（含 %d 个附件，如 `%s`）", len(attach), attach[0])
			}
			idxBuf.WriteByte('\n')
		}
		idxText := idxBuf.String()
		totalBytes += len(idxText)
		sized = append(sized, sizedEntry{label: fmt.Sprintf("skill-catalog(%dB)", len(idxText)), bytes: len(idxText)})
		b.WriteString(idxText)
		b.WriteByte('\n')
	}

	section := strings.TrimSpace(b.String())
	if totalBytes > MaxHarnessRuleBudgetBytes {
		sort.Slice(sized, func(i, j int) bool { return sized[i].bytes > sized[j].bytes })
		top := make([]string, 0, 3)
		for i := 0; i < len(sized) && i < 3; i++ {
			top = append(top, sized[i].label)
		}
		return "", totalBytes, fmt.Errorf(
			"平台规范与固定技能正文总字节数（%d B）超出单轮预算上限（%d B），禁止静默截断，请精简或改为按需读取：%s",
			totalBytes, MaxHarnessRuleBudgetBytes, strings.Join(top, "、"),
		)
	}
	return section, len(section), nil
}

type harnessEvidenceMeta struct {
	assetID        string
	versionID      string
	versionNo      int
	kind           domain.HarnessKind
	slug           string
	name           string
	scopeProjectID string
	contentSHA256  string
	mode           domain.HarnessBindingMode
	fileCount      int
	sourceLabels   []string
	replacedSlugs  []string
}

func ruleMeta(r HarnessRuleInput) harnessEvidenceMeta {
	return harnessEvidenceMeta{
		assetID:        r.AssetID,
		versionID:      r.VersionID,
		versionNo:      r.VersionNo,
		kind:           domain.HarnessKindRule,
		slug:           r.Slug,
		name:           r.Name,
		scopeProjectID: r.ScopeProjectID,
		contentSHA256:  r.ContentSHA256,
		mode:           domain.HarnessModeDefault,
		fileCount:      1,
		sourceLabels:   r.SourceLabels,
		replacedSlugs:  r.ReplacedSlugs,
	}
}

func skillMeta(sk HarnessSkillInput) harnessEvidenceMeta {
	mode := sk.Mode
	if mode != domain.HarnessModePinned {
		mode = domain.HarnessModeDefault
	}
	return harnessEvidenceMeta{
		assetID:        sk.AssetID,
		versionID:      sk.VersionID,
		versionNo:      sk.VersionNo,
		kind:           domain.HarnessKindSkill,
		slug:           sk.Slug,
		name:           sk.Name,
		scopeProjectID: sk.ScopeProjectID,
		contentSHA256:  sk.ContentSHA256,
		mode:           mode,
		fileCount:      len(sk.Files),
		sourceLabels:   sk.SourceLabels,
		replacedSlugs:  sk.ReplacedSlugs,
	}
}

// PrepareHarnessExecution emits Selected & Prepared evidence and prepends formatted Rules/Skills to req.Prompt.
func PrepareHarnessExecution(sink StreamSink, provider string, req *ExecuteRequest) (bool, string, error) {
	if req == nil || req.Harness.IsEmpty() {
		return false, "", nil
	}
	channel := HarnessDeliveryChannel(provider)

	for _, r := range req.Harness.Rules {
		emitHarnessEvidence(sink, "selected", "ok", ruleMeta(r), channel, "snapshot", len(strings.TrimSpace(r.Body)), selectionDetail(r.VersionNo, r.SourceLabels))
	}
	for _, sk := range req.Harness.Skills {
		emitHarnessEvidence(sink, "selected", "ok", skillMeta(sk), channel, "snapshot", len(strings.TrimSpace(sk.EntryBody)), selectionDetail(sk.VersionNo, sk.SourceLabels))
	}

	section, _, err := FormatHarnessPromptBlock(req.Harness)
	if err != nil {
		for _, r := range req.Harness.Rules {
			emitHarnessEvidence(sink, "prepared", "failed", ruleMeta(r), channel, "full_body", len(strings.TrimSpace(r.Body)), err.Error())
		}
		for _, sk := range req.Harness.Skills {
			gran := "skill_index"
			if sk.Mode == domain.HarnessModePinned {
				gran = "pinned_full_body"
			}
			emitHarnessEvidence(sink, "prepared", "failed", skillMeta(sk), channel, gran, len(strings.TrimSpace(sk.EntryBody)), err.Error())
		}
		return false, channel, err
	}

	for _, r := range req.Harness.Rules {
		emitHarnessEvidence(sink, "prepared", "ok", ruleMeta(r), channel, "full_body", len(strings.TrimSpace(r.Body)), "已组装完整 RULE.md 正文注入块（不写入 argv 与工作区磁盘）")
	}
	for _, sk := range req.Harness.Skills {
		if sk.Mode == domain.HarnessModePinned {
			emitHarnessEvidence(sink, "prepared", "ok", skillMeta(sk), channel, "pinned_full_body", len(strings.TrimSpace(sk.EntryBody)), "已组装 Pinned 技能完整 SKILL.md 正文与 MCP 附件索引")
		} else {
			emitHarnessEvidence(sink, "prepared", "ok", skillMeta(sk), channel, "skill_index", len(strings.TrimSpace(sk.EntryBody)), "已组装按需技能目录摘要并挂载 list_skills / read_skill MCP 工具")
		}
	}

	if strings.TrimSpace(req.Prompt) != "" {
		req.Prompt = section + "\n\n" + req.Prompt
	} else {
		req.Prompt = section
	}
	return true, channel, nil
}

// EmitSkillReadEvidence records immediate Used="ok" evidence when `read_skill` completes during a turn.
func EmitSkillReadEvidence(sink StreamSink, sk HarnessSkillInput, channel string, readPaths []string) {
	if sink == nil || len(readPaths) == 0 {
		return
	}
	emitHarnessEvidence(
		sink,
		"used",
		"ok",
		skillMeta(sk),
		channel,
		"on_demand_read",
		len(strings.TrimSpace(sk.EntryBody)),
		fmt.Sprintf("已通过 read_skill 读取：%s", strings.Join(readPaths, "、")),
	)
}

// EmitHarnessDeliveryOutcome records Delivered and Used evidence after the CLI turn executes or fails.
func EmitHarnessDeliveryOutcome(
	sink StreamSink,
	h *HarnessExecutionInput,
	channel string,
	deliveredOK, reusedSession bool,
	errDetail string,
	skillReads map[string][]string,
) {
	if sink == nil || h.IsEmpty() {
		return
	}
	for _, r := range h.Rules {
		meta := ruleMeta(r)
		bytes := len(strings.TrimSpace(r.Body))
		if !deliveredOK {
			emitHarnessEvidence(sink, "delivered", "failed", meta, channel, "full_body", bytes, errDetail)
			continue
		}
		delDetail := "已随首轮受控输入通道送达完整正文"
		if reusedSession {
			delDetail = "复用同版本冻结激活会话继续执行（完整正文已于首轮送达）"
		}
		emitHarnessEvidence(sink, "delivered", "ok", meta, channel, "full_body", bytes, delDetail)
		emitHarnessEvidence(sink, "used", "unknown_rule_compliance", meta, channel, "full_body", bytes, "已投递完整正文，实际遵从由步骤检查与审查核验")
	}

	for _, sk := range h.Skills {
		meta := skillMeta(sk)
		bytes := len(strings.TrimSpace(sk.EntryBody))
		gran := "skill_index"
		delDetail := "已随首轮输入投递按需技能目录并暴露 read_skill 工具"
		if sk.Mode == domain.HarnessModePinned {
			gran = "pinned_full_body"
			delDetail = "已随首轮输入通道送达完整 Pinned SKILL.md 正文"
		}
		if reusedSession {
			delDetail = "复用同版本冻结激活会话继续执行（首轮技能清单/正文已送达）"
		}
		if !deliveredOK {
			emitHarnessEvidence(sink, "delivered", "failed", meta, channel, gran, bytes, errDetail)
			continue
		}
		emitHarnessEvidence(sink, "delivered", "ok", meta, channel, gran, bytes, delDetail)

		if paths := skillReads[sk.AssetID]; len(paths) > 0 {
			emitHarnessEvidence(sink, "used", "ok", meta, channel, "on_demand_read", bytes, fmt.Sprintf("已通过 read_skill 读取：%s", strings.Join(paths, "、")))
		} else if sk.Mode == domain.HarnessModePinned {
			emitHarnessEvidence(sink, "used", "unknown_rule_compliance", meta, channel, "pinned_full_body", bytes, "已固定投递完整 SKILL.md 正文，实际遵从由步骤检查与审查核验")
		} else {
			emitHarnessEvidence(sink, "used", "not_read", meta, channel, "skill_index", bytes, "本轮仅投放目录索引，模型未调用 read_skill 读取正文")
		}
	}
}

// SummarizeHarnessForExecutionContext builds compact asset summaries attached to execution_context events.
func SummarizeHarnessForExecutionContext(h *HarnessExecutionInput) []map[string]any {
	if h.IsEmpty() {
		return nil
	}
	out := make([]map[string]any, 0, len(h.Rules)+len(h.Skills))
	for _, r := range h.Rules {
		out = append(out, map[string]any{
			"assetId":        r.AssetID,
			"versionId":      r.VersionID,
			"versionNo":      r.VersionNo,
			"kind":           string(domain.HarnessKindRule),
			"slug":           r.Slug,
			"name":           r.Name,
			"scopeProjectId": r.ScopeProjectID,
			"contentSha256":  r.ContentSHA256,
			"mode":           string(domain.HarnessModeDefault),
			"fileCount":      1,
			"sourceLabels":   r.SourceLabels,
		})
	}
	for _, sk := range h.Skills {
		mode := sk.Mode
		if mode != domain.HarnessModePinned {
			mode = domain.HarnessModeDefault
		}
		out = append(out, map[string]any{
			"assetId":        sk.AssetID,
			"versionId":      sk.VersionID,
			"versionNo":      sk.VersionNo,
			"kind":           string(domain.HarnessKindSkill),
			"slug":           sk.Slug,
			"name":           sk.Name,
			"scopeProjectId": sk.ScopeProjectID,
			"contentSha256":  sk.ContentSHA256,
			"mode":           string(mode),
			"fileCount":      len(sk.Files),
			"sourceLabels":   sk.SourceLabels,
		})
	}
	return out
}

// ReadSkillReceiptsFile parses JSONL receipts written by `agentplatform gate-mcp --skills-receipt`
// and returns ordered, deduplicated read paths keyed by AssetID.
func ReadSkillReceiptsFile(path string) map[string][]string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	out := make(map[string][]string)
	seen := make(map[string]map[string]bool)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec HarnessSkillReadReceipt
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.AssetID == "" || rec.Path == "" {
			continue
		}
		if seen[rec.AssetID] == nil {
			seen[rec.AssetID] = make(map[string]bool)
		}
		if !seen[rec.AssetID][rec.Path] {
			seen[rec.AssetID][rec.Path] = true
			out[rec.AssetID] = append(out[rec.AssetID], rec.Path)
		}
	}
	return out
}

func emitHarnessEvidence(
	sink StreamSink,
	layer, status string,
	m harnessEvidenceMeta,
	channel, granularity string,
	byteCount int,
	detail string,
) {
	if sink == nil {
		return
	}
	payload := map[string]any{
		"event":          "harness_evidence",
		"layer":          layer,
		"status":         status,
		"assetId":        m.assetID,
		"versionId":      m.versionID,
		"versionNo":      m.versionNo,
		"kind":           string(m.kind),
		"slug":           m.slug,
		"name":           m.name,
		"scopeProjectId": m.scopeProjectID,
		"contentSha256":  m.contentSHA256,
		"mode":           string(m.mode),
		"fileCount":      m.fileCount,
		"channel":        channel,
		"granularity":    granularity,
		"bytes":          byteCount,
		"detail":         detail,
	}
	if len(m.sourceLabels) > 0 {
		payload["sourceLabels"] = m.sourceLabels
	}
	if len(m.replacedSlugs) > 0 {
		payload["replacedSlugs"] = m.replacedSlugs
	}
	sink(StreamEvent{
		Type:    domain.EventTypeSystem,
		Payload: payload,
	})
}

func harnessScopeLabel(scopeProjectID string) string {
	if strings.TrimSpace(scopeProjectID) != "" {
		return "项目"
	}
	return "团队"
}

func shortSHA8(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func selectionDetail(versionNo int, sourceLabels []string) string {
	detail := fmt.Sprintf("已按冻结快照选用 v%d", versionNo)
	if len(sourceLabels) > 0 {
		detail += "（" + strings.Join(sourceLabels, " / ") + "）"
	}
	return detail
}

func skillAttachmentPaths(files []domain.HarnessFile) []string {
	var paths []string
	for _, f := range files {
		if f.Path != domain.HarnessSkillEntryFile {
			paths = append(paths, f.Path)
		}
	}
	return paths
}
