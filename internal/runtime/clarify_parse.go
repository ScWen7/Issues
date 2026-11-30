package runtime

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

var (
	reHeadingLine         = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.+?)\s*#*\s*$`)
	reCheckboxItem        = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)、])\s+\[([ xX✓✔])\]\s+(.+)$`)
	reListItem            = regexp.MustCompile(`^\s*(?:[-*+•]|\d+[.)、])\s+(.+)$`)
	reACHeading           = regexp.MustCompile(`(?i)(验收|acceptance|criteria|\bac\b|验证场景|测试场景)`)
	reLeadingACCode       = regexp.MustCompile(`^(?:\[?(AC[-_]?\d+)\]?\s*[:：\-—]?\s*)`)
	reExplicitGateFailure = regexp.MustCompile(`(?i)(未写入\s*gate|写入\s*gate\s*失败|未能写入\s*gate|工具要求审批|禁止发起审批|requires approval|approval policy|permission denied|tool is disabled|工具调用失败|无法调用.{0,12}工具|gate.{0,12}(失败|未成功|拒绝|未写入)|mcp.{0,12}(失败|不可用|拒绝|审批))`)
)

var (
	internalGateToolNames = []string{
		"submit_clarify_result",
		"submit_plan_result",
		"submit_implement_result",
		"submit_review_result",
		"agentplatform-gate",
		"deferexecutetool",
		"toolsearch",
	}
	executionStatusVerbs = []string{
		"调用", "传入", "审批", "禁止", "失败", "未写入", "未成功", "报错", "拒绝",
		"blocked", "failed", "error", "denied", "approval", "called", "invoked", "submit", "gate",
	}
)

func hasMarkdownHeading(raw string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if reHeadingLine.MatchString(line) {
			return true
		}
	}
	return false
}

// IsExecutionStatusNote detects plain-text tool/gate execution notes (such as MCP approval failures)
// that must never be mistaken for a valid product or technical specification draft.
func IsExecutionStatusNote(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	if hasMarkdownHeading(trimmed) {
		return false
	}
	lower := strings.ToLower(trimmed)
	if reExplicitGateFailure.MatchString(lower) {
		return true
	}
	hasInternalTool := false
	for _, name := range internalGateToolNames {
		if strings.Contains(lower, name) {
			hasInternalTool = true
			break
		}
	}
	if !hasInternalTool {
		return false
	}
	for _, verb := range executionStatusVerbs {
		if strings.Contains(lower, verb) {
			return true
		}
	}
	return false
}

// IsInvalidFallbackClarifyPayload reports whether a clarify attempt's fallback_parsed payload
// contains only an execution/tool failure status note instead of an actionable product draft.
// Imported external PRDs are always considered valid even when they have 0 structured ACs.
func IsInvalidFallbackClarifyPayload(rawJSON string, isImportedProvider bool) bool {
	if isImportedProvider {
		return false
	}
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return false
	}
	var parsed struct {
		Imported       bool            `json:"imported"`
		FallbackParsed bool            `json:"fallback_parsed"`
		DraftMarkdown  string          `json:"draft_markdown"`
		Restatement    string          `json:"restatement"`
		ACs            json.RawMessage `json:"acs"`
		Questions      []any           `json:"questions"`
		UserStories    []string        `json:"user_stories"`
		InScope        []string        `json:"in_scope"`
		OutOfScope     []string        `json:"out_of_scope"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return false
	}
	if parsed.Imported || !parsed.FallbackParsed {
		return false
	}
	if len(ParseFlexibleACs(parsed.ACs)) > 0 ||
		len(parsed.Questions) > 0 ||
		len(parsed.UserStories) > 0 ||
		len(parsed.InScope) > 0 ||
		len(parsed.OutOfScope) > 0 {
		return false
	}
	text := strings.TrimSpace(parsed.DraftMarkdown)
	if text == "" {
		text = strings.TrimSpace(parsed.Restatement)
	}
	return IsExecutionStatusNote(text)
}

// ExtractACsFromMarkdown deterministically extracts candidate acceptance criteria from
// arbitrary Markdown PRDs:
// 1. Explicit Markdown task checkboxes (- [ ] ... / - [x] ...) anywhere in the doc;
// 2. Bullet or numbered items under headings matching 验收 / Acceptance / AC.
// Fenced code blocks are ignored and duplicates are removed.
func ExtractACsFromMarkdown(md string) []domain.AcceptanceCriterion {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	inFence := false
	inACSection := false
	acHeadingLevel := 0

	var out []domain.AcceptanceCriterion
	seen := make(map[string]bool)

	addItem := func(rawText string, confirmed bool) {
		if len(out) >= 20 {
			return
		}
		text := strings.TrimSpace(rawText)
		if text == "" {
			return
		}
		// Preserve explicit AC-N prefix if written by an external agent/author.
		explicitID := ""
		if m := reLeadingACCode.FindStringSubmatch(text); len(m) == 2 {
			explicitID = strings.ToUpper(strings.ReplaceAll(m[1], "_", "-"))
			text = strings.TrimSpace(strings.TrimPrefix(text, m[0]))
		}
		text = strings.TrimSpace(strings.TrimPrefix(text, "**"))
		if text == "" {
			return
		}
		norm := strings.ToLower(strings.Join(strings.Fields(text), " "))
		if seen[norm] {
			return
		}
		seen[norm] = true
		id := explicitID
		if id == "" {
			id = fmt.Sprintf("AC-%d", len(out)+1)
		}
		out = append(out, domain.AcceptanceCriterion{
			ID:        id,
			Text:      text,
			Source:    "original",
			Confirmed: confirmed,
		})
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}

		// Track Markdown headings to detect acceptance-criteria sections.
		if m := reHeadingLine.FindStringSubmatch(line); len(m) == 2 {
			level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
			headingText := strings.TrimSpace(m[1])
			if reACHeading.MatchString(headingText) {
				inACSection = true
				acHeadingLevel = level
			} else if inACSection && level <= acHeadingLevel {
				inACSection = false
				acHeadingLevel = 0
			}
			continue
		}

		// Explicit checkboxes anywhere in the Markdown doc are high-signal candidate ACs.
		if m := reCheckboxItem.FindStringSubmatch(line); len(m) == 3 {
			mark := strings.TrimSpace(m[1])
			confirmed := mark != ""
			addItem(m[2], confirmed)
			continue
		}

		// Bullet / numbered items inside an Acceptance / 验收 section.
		if inACSection {
			if m := reListItem.FindStringSubmatch(line); len(m) == 2 {
				addItem(m[1], false)
			}
		}
	}
	return out
}

// ExtractTitleFromMarkdown derives a concise task title from the first heading or prose line.
func ExtractTitleFromMarkdown(md string) string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "```") {
			continue
		}
		if m := reHeadingLine.FindStringSubmatch(line); len(m) == 2 {
			return clipRunes(cleanInlineMarkdown(m[1]), 48)
		}
		if m := reListItem.FindStringSubmatch(line); len(m) == 2 {
			return clipRunes(cleanInlineMarkdown(m[1]), 36)
		}
		return clipRunes(cleanInlineMarkdown(line), 36)
	}
	return ""
}

// ExtractSummaryFromMarkdown extracts a concise single-line summary from Markdown content.
func ExtractSummaryFromMarkdown(md string) string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	inFence := false
	firstHeading := ""
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || line == "" || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "|") {
			continue
		}
		if m := reHeadingLine.FindStringSubmatch(line); len(m) == 2 {
			if firstHeading == "" {
				firstHeading = cleanInlineMarkdown(m[1])
			}
			continue
		}
		line = strings.TrimLeft(line, "> ")
		if m := reCheckboxItem.FindStringSubmatch(line); len(m) == 3 {
			line = m[2]
		} else if m := reListItem.FindStringSubmatch(line); len(m) == 2 {
			line = m[1]
		}
		cleaned := cleanInlineMarkdown(line)
		if cleaned != "" {
			return clipRunes(cleaned, 160)
		}
	}
	return clipRunes(firstHeading, 160)
}

// ComposeClarifyMarkdown builds a clean Markdown specification from legacy structured clarify fields.
func ComposeClarifyMarkdown(restatement string, userStories, inScope, outOfScope []string) string {
	var b strings.Builder
	if s := strings.TrimSpace(restatement); s != "" {
		b.WriteString("### 核心目标\n")
		b.WriteString(s)
		b.WriteString("\n\n")
	}
	if len(inScope) > 0 || len(outOfScope) > 0 {
		b.WriteString("### 功能边界\n")
		if len(inScope) > 0 {
			b.WriteString("**本期要做**\n")
			for _, item := range inScope {
				if t := strings.TrimSpace(item); t != "" {
					fmt.Fprintf(&b, "- %s\n", t)
				}
			}
			b.WriteString("\n")
		}
		if len(outOfScope) > 0 {
			b.WriteString("**明确不做**\n")
			for _, item := range outOfScope {
				if t := strings.TrimSpace(item); t != "" {
					fmt.Fprintf(&b, "- %s\n", t)
				}
			}
			b.WriteString("\n")
		}
	}
	if len(userStories) > 0 {
		b.WriteString("### 用户故事\n")
		for _, us := range userStories {
			if t := strings.TrimSpace(us); t != "" {
				fmt.Fprintf(&b, "- %s\n", t)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// ParseFlexibleACs decodes an `acs` JSON field that may be either an array of objects
// ({id, text, source, confirmed}) or an array of plain strings.
func ParseFlexibleACs(raw json.RawMessage) []domain.AcceptanceCriterion {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	out := make([]domain.AcceptanceCriterion, 0, len(items))
	for _, item := range items {
		var str string
		if err := json.Unmarshal(item, &str); err == nil {
			str = strings.TrimSpace(str)
			if str == "" {
				continue
			}
			out = append(out, domain.AcceptanceCriterion{
				ID:     fmt.Sprintf("AC-%d", len(out)+1),
				Text:   str,
				Source: "inferred",
			})
			continue
		}
		var obj domain.AcceptanceCriterion
		if err := json.Unmarshal(item, &obj); err == nil {
			obj.Text = strings.TrimSpace(obj.Text)
			if obj.Text == "" {
				continue
			}
			if strings.TrimSpace(obj.ID) == "" {
				obj.ID = fmt.Sprintf("AC-%d", len(out)+1)
			}
			if strings.TrimSpace(obj.Source) == "" {
				obj.Source = "original"
			}
			out = append(out, obj)
		}
	}
	return out
}

// NormalizeClarifyArguments validates and normalizes `submit_clarify_result` arguments while
// preserving full compatibility with both the Markdown-first format (`draft_markdown`) and legacy
// 4-block fields (`restatement` / `user_stories` / `in_scope` / `out_of_scope`), as well as plain
// string `acs` arrays.
func NormalizeClarifyArguments(argMap map[string]any) (json.RawMessage, string, error) {
	if argMap == nil {
		return nil, "", fmt.Errorf("arguments must be a JSON object")
	}

	verdict, _ := argMap["verdict"].(string)
	verdict = strings.TrimSpace(verdict)
	if verdict == "" {
		verdict = "need_human"
	}
	switch verdict {
	case "pass", "need_human", "fail":
	default:
		return nil, "", fmt.Errorf("invalid verdict %q (allowed: pass, need_human, fail)", verdict)
	}
	argMap["verdict"] = verdict

	draftMD, _ := argMap["draft_markdown"].(string)
	draftMD = strings.TrimSpace(draftMD)
	restatement, _ := argMap["restatement"].(string)
	restatement = strings.TrimSpace(restatement)

	if draftMD == "" && restatement == "" {
		return nil, "", fmt.Errorf("either \"draft_markdown\" or \"restatement\" must be non-empty")
	}
	if draftMD != "" {
		argMap["draft_markdown"] = draftMD
		if restatement == "" {
			if summary := ExtractSummaryFromMarkdown(draftMD); summary != "" {
				argMap["restatement"] = summary
			}
		}
	}

	// Normalize acs: allow missing (auto-extract from draft_markdown), string items, or object items.
	normalizedACs := make([]map[string]any, 0)
	if rawACs, exists := argMap["acs"]; exists && rawACs != nil {
		rawBytes, _ := json.Marshal(rawACs)
		for _, ac := range ParseFlexibleACs(rawBytes) {
			normalizedACs = append(normalizedACs, map[string]any{
				"id":        ac.ID,
				"text":      ac.Text,
				"source":    ac.Source,
				"confirmed": ac.Confirmed,
			})
		}
	} else if draftMD != "" {
		for _, ac := range ExtractACsFromMarkdown(draftMD) {
			normalizedACs = append(normalizedACs, map[string]any{
				"id":        ac.ID,
				"text":      ac.Text,
				"source":    ac.Source,
				"confirmed": ac.Confirmed,
			})
		}
	}
	argMap["acs"] = normalizedACs

	normalizeQuestionList(argMap)

	raw, err := json.Marshal(argMap)
	if err != nil {
		return nil, "", fmt.Errorf("encode normalized clarify arguments: %w", err)
	}
	return json.RawMessage(raw), verdict, nil
}

func normalizeQuestionList(argMap map[string]any) {
	rawQs, exists := argMap["questions"]
	if !exists || rawQs == nil {
		return
	}
	qSlice, ok := rawQs.([]any)
	if !ok {
		return
	}
	normQs := make([]map[string]any, 0, len(qSlice))
	for idx, item := range qSlice {
		qm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		prompt, _ := qm["prompt"].(string)
		if strings.TrimSpace(prompt) == "" {
			continue
		}
		if id, _ := qm["id"].(string); strings.TrimSpace(id) == "" {
			qm["id"] = fmt.Sprintf("q-%d", idx+1)
		}
		kind, _ := qm["kind"].(string)
		if kind != "choice" && kind != "open" {
			if opts, ok := qm["options"].([]any); ok && len(opts) > 0 {
				qm["kind"] = "choice"
			} else {
				qm["kind"] = "open"
			}
		}
		normQs = append(normQs, qm)
	}
	argMap["questions"] = normQs
}

// BuildClarifyFallbackSubmission wraps plain-text / Markdown output from a model/CLI that
// did not call `submit_clarify_result` into a valid GateSubmission so heterogeneous agents
// degrade gracefully instead of failing the turn.
func BuildClarifyFallbackSubmission(rawOutput string) GateSubmission {
	md := strings.TrimSpace(rawOutput)
	acs := ExtractACsFromMarkdown(md)
	summary := ExtractSummaryFromMarkdown(md)

	reply := "本轮模型直接输出了 Markdown 需求文档，平台已自动承接为活草案"
	if len(acs) > 0 {
		reply += fmt.Sprintf("并提取 %d 条候选验收场景", len(acs))
	}
	reply += "；你可以直接冻结，或继续对话补充边界与验收场景。"

	payloadObj := map[string]any{
		"verdict":         "need_human",
		"assistant_reply": reply,
		"draft_markdown":  md,
		"restatement":     summary,
		"acs":             acs,
		"fallback_parsed": true,
	}
	raw, _ := json.Marshal(payloadObj)
	return GateSubmission{
		ToolName:    "submit_clarify_result",
		Verdict:     "need_human",
		Payload:     json.RawMessage(raw),
		SubmittedAt: time.Now().UTC(),
	}
}

func cleanInlineMarkdown(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

func clipRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}
