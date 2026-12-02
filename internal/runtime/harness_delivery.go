package runtime

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// MaxHarnessRuleBudgetBytes bounds total rendered Harness prompt payload injected into a single attempt
// so providers do not hit context overflow silently.
const MaxHarnessRuleBudgetBytes = 256 * 1024

// MaxHarnessPinnedSkillBudgetBytes limits the combined SKILL.md bodies injected per attempt.
const MaxHarnessPinnedSkillBudgetBytes = 24 * 1024

// HarnessDeliveryChannel returns the transport channel used to deliver Harness instructions to provider.
func HarnessDeliveryChannel(provider string) string {
	p := strings.TrimSpace(strings.ToLower(provider))
	if p == httpLLMProvider {
		return "http_llm_messages"
	}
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

// SplitHarnessRuleSections separates explicitly marked sections outside fenced code.
// Without both bodies the original trimmed rule is delivered in full.
func SplitHarnessRuleSections(body string) (mandatory, reference string, hasSplit bool) {
	if !strings.Contains(body, "参考说明") {
		return strings.TrimSpace(body), "", false
	}
	var required, notes strings.Builder
	dst := &required
	var fence string
	for rawLine := range strings.SplitAfterSeq(body, "\n") {
		unindented := strings.TrimLeft(rawLine, " ")
		if len(rawLine)-len(unindented) >= 4 || strings.HasPrefix(unindented, "\t") {
			dst.WriteString(rawLine)
			continue
		}
		text := strings.TrimRightFunc(unindented, unicode.IsSpace)
		if fence != "" {
			if len(text) >= len(fence) && strings.Trim(text, fence[:1]) == "" {
				fence = ""
			}
		} else if strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") {
			n := len(text) - len(strings.TrimLeft(text, text[:1]))
			if text[0] == '~' || !strings.Contains(text[n:], "`") {
				fence = text[:n]
			}
		} else if title, ok := strings.CutPrefix(text, "##"); ok && len(title) > 0 && (title[0] == ' ' || title[0] == '\t') {
			switch strings.TrimSpace(title) {
			case "强制条款":
				dst = &required
				continue
			case "参考说明":
				dst = &notes
				continue
			}
		}
		dst.WriteString(rawLine)
	}
	mandatory, reference = trimSectionBlankLines(required.String()), trimSectionBlankLines(notes.String())
	if mandatory == "" || reference == "" {
		return strings.TrimSpace(body), "", false
	}
	return mandatory, reference, true
}

func trimSectionBlankLines(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	for strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\r")
}

func ruleGranularityAndBytes(r HarnessRuleInput) (gran string, injectedBytes int) {
	body, _, split := SplitHarnessRuleSections(r.Body)
	if split {
		return "mandatory_body", len(body)
	}
	return "full_body", len(body)
}

func ruleDeliveryDetail(gran string) string {
	if gran == "mandatory_body" {
		return "仅注入强制条款"
	}
	return "注入完整正文"
}

// FormatHarnessRuleBlock renders selected Harness Rules deterministically and enforces the byte budget.
func FormatHarnessRuleBlock(rules []HarnessRuleInput) (string, int, error) {
	return FormatHarnessPromptBlock(&HarnessExecutionInput{Rules: rules})
}

// FormatHarnessPromptBlock renders Rules, Pinned Skills (full SKILL.md), and Default Skill catalogs
// deterministically while enforcing MaxHarnessRuleBudgetBytes without silent truncation.
func FormatHarnessPromptBlock(h *HarnessExecutionInput) (string, int, error) {
	return formatHarnessPromptBlock(h, "", nil)
}

func formatHarnessPromptBlock(h *HarnessExecutionInput, suffix string, breakdown *PromptBreakdown) (string, int, error) {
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
			body, _, isSplit := SplitHarnessRuleSections(r.Body)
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
			if isSplit {
				fmt.Fprintf(&b, "- 参考说明：如涉及背景原因或详细示例，请调用 read_rule(\"%s\") 按需查阅\n", r.Slug)
			}
			b.WriteString("\n")
			b.WriteString(body)
			b.WriteString("\n\n")
		}
	}

	rulesEnd := b.Len()
	if len(pinnedSkills) > 0 {
		var pinnedBytes int
		var largest sizedEntry
		b.WriteString("## 平台固定技能（Pinned Harness Skills）\n\n")
		b.WriteString("以下技能已设为本步骤固定投放并预展开完整 `SKILL.md`；如需阅读配套脚本或参考附件，请调用 MCP 工具 `read_skill(slug, path)`：\n\n")
		for _, sk := range pinnedSkills {
			scopeLabel := harnessScopeLabel(sk.ScopeProjectID)
			shaShort := shortSHA8(sk.ContentSHA256)
			body := strings.TrimSpace(sk.EntryBody)
			bodyBytes := len(body)
			totalBytes += bodyBytes
			entry := sizedEntry{label: fmt.Sprintf("skill:%s(v%d, %dB)", sk.Slug, sk.VersionNo, bodyBytes), bytes: bodyBytes}
			sized = append(sized, entry)
			pinnedBytes += bodyBytes
			if bodyBytes > largest.bytes {
				largest = entry
			}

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
		if pinnedBytes > MaxHarnessPinnedSkillBudgetBytes {
			return "", totalBytes, fmt.Errorf("固定技能正文共 %d B，超过 pinned 预算 %d B；占用最大的是 %s，请改为 default 模式并按需调用 read_skill", pinnedBytes, MaxHarnessPinnedSkillBudgetBytes, largest.label)
		}
	}

	pinnedEnd := b.Len()
	if len(defaultSkills) > 0 {
		b.WriteString("## 平台可用技能目录（按需调用 read_skill 读取）\n\n")
		b.WriteString("如任务涉及以下领域，请优先通过 `agentplatform-gate` 的 `list_skills` / `read_skill(slug, path)` 按需读取方法步骤与附件：\n\n")
		var idxBuf strings.Builder
		for _, sk := range defaultSkills {
			idxBuf.WriteString(formatDefaultSkillCatalogLine(sk))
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
	section += suffix
	if breakdown != nil {
		rulesEnd = min(rulesEnd, len(section))
		pinnedEnd = min(pinnedEnd, len(section))
		breakdown.RulesChars = utf8.RuneCountInString(section[:rulesEnd])
		breakdown.PinnedSkillsChars = utf8.RuneCountInString(section[rulesEnd:pinnedEnd])
		breakdown.SkillCatalogChars = utf8.RuneCountInString(section[pinnedEnd:])
	}
	return section, len(section), nil
}

func formatDefaultSkillCatalogLine(sk HarnessSkillInput) string {
	var line strings.Builder
	scopeLabel := harnessScopeLabel(sk.ScopeProjectID)
	attach := skillAttachmentPaths(sk.Files)
	fmt.Fprintf(&line, "- `%s`（%s · v%d）：%s", sk.Slug, scopeLabel, sk.VersionNo, sk.Name)
	if desc := strings.TrimSpace(sk.Description); desc != "" {
		fmt.Fprintf(&line, " — %s", desc)
	}
	if len(attach) > 0 {
		fmt.Fprintf(&line, "（含 %d 个附件，如 `%s`）", len(attach), attach[0])
	}
	line.WriteByte('\n')
	return line.String()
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

	var breakdown PromptBreakdown
	if req.PromptBreakdown != nil {
		breakdown = *req.PromptBreakdown
	}
	suffix := ""
	if strings.TrimSpace(req.Prompt) != "" {
		suffix = "\n\n"
	}
	section, _, err := formatHarnessPromptBlock(req.Harness, suffix, &breakdown)
	if err != nil {
		for _, r := range req.Harness.Rules {
			gran, bytes := ruleGranularityAndBytes(r)
			emitHarnessEvidence(sink, "prepared", "failed", ruleMeta(r), channel, gran, bytes, err.Error())
		}
		for _, sk := range req.Harness.Skills {
			bytes := len(formatDefaultSkillCatalogLine(sk))
			gran := "skill_index"
			if sk.Mode == domain.HarnessModePinned {
				bytes = len(strings.TrimSpace(sk.EntryBody))
				gran = "pinned_full_body"
			}
			emitHarnessEvidence(sink, "prepared", "failed", skillMeta(sk), channel, gran, bytes, err.Error())
		}
		return false, channel, err
	}

	for _, r := range req.Harness.Rules {
		gran, bytes := ruleGranularityAndBytes(r)
		emitHarnessEvidence(sink, "prepared", "ok", ruleMeta(r), channel, gran, bytes, "已组装 RULE.md，"+ruleDeliveryDetail(gran))
	}
	for _, sk := range req.Harness.Skills {
		if sk.Mode == domain.HarnessModePinned {
			emitHarnessEvidence(sink, "prepared", "ok", skillMeta(sk), channel, "pinned_full_body", len(strings.TrimSpace(sk.EntryBody)), "已组装 Pinned 技能完整 SKILL.md 正文与 MCP 附件索引")
		} else {
			emitHarnessEvidence(sink, "prepared", "ok", skillMeta(sk), channel, "skill_index", len(formatDefaultSkillCatalogLine(sk)), "已组装按需技能目录摘要并挂载 list_skills / read_skill MCP 工具")
		}
	}

	req.PromptBreakdown = &breakdown
	if suffix != "" {
		req.Prompt = section + req.Prompt
	} else {
		req.Prompt = section
	}
	return true, channel, nil
}

// EmitRuleReadEvidence records a successful read of the full frozen rule.
func EmitRuleReadEvidence(sink StreamSink, r HarnessRuleInput, channel string) {
	emitHarnessEvidence(sink, "used", "ok", ruleMeta(r), channel, "on_demand_rule_read", len(r.Body), "已通过 read_rule 读取完整规范与参考说明")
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
	ruleReads ...map[string]bool,
) {
	if sink == nil || h.IsEmpty() {
		return
	}
	for _, r := range h.Rules {
		meta := ruleMeta(r)
		gran, bytes := ruleGranularityAndBytes(r)
		if !deliveredOK {
			emitHarnessEvidence(sink, "delivered", "failed", meta, channel, gran, bytes, errDetail)
			continue
		}
		detail := "已随首轮受控输入送达，" + ruleDeliveryDetail(gran)
		if reusedSession {
			detail = "复用同版本冻结会话，首轮已送达：" + ruleDeliveryDetail(gran)
		}
		emitHarnessEvidence(sink, "delivered", "ok", meta, channel, gran, bytes, detail)
		if slices.ContainsFunc(ruleReads, func(reads map[string]bool) bool { return reads[r.AssetID] }) {
			EmitRuleReadEvidence(sink, r, channel)
		} else {
			emitHarnessEvidence(sink, "used", "unknown_rule_compliance", meta, channel, gran, bytes, "实际遵从由步骤检查与审查核验")
		}
	}

	for _, sk := range h.Skills {
		meta := skillMeta(sk)
		bytes := len(formatDefaultSkillCatalogLine(sk))
		gran := "skill_index"
		delDetail := "已随首轮输入投递按需技能目录并暴露 read_skill 工具"
		if sk.Mode == domain.HarnessModePinned {
			bytes = len(strings.TrimSpace(sk.EntryBody))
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
			emitHarnessEvidence(sink, "used", "ok", meta, channel, "on_demand_read", len(strings.TrimSpace(sk.EntryBody)), fmt.Sprintf("已通过 read_skill 读取：%s", strings.Join(paths, "、")))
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

// ReadRuleReceiptsFile returns the assets read from the frozen catalog for this attempt.
func ReadRuleReceiptsFile(path string) map[string]bool {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	out := make(map[string]bool)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec HarnessRuleReadReceipt
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.AssetID != "" {
			out[rec.AssetID] = true
		}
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
