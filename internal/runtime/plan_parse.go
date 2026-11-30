package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// LegacyProductConflict mirrors historical structured conflict items stored in prior plan attempts.
type LegacyProductConflict struct {
	ProductItem        string `json:"product_item"`
	TechnicalReality   string `json:"technical_reality"`
	TradeoffSuggestion string `json:"tradeoff_suggestion"`
}

// LegacyPlanStep mirrors historical structured implementation steps stored in prior plan attempts.
type LegacyPlanStep struct {
	Title      string   `json:"title"`
	Files      []string `json:"files"`
	Checkpoint string   `json:"checkpoint"`
}

// ComposePlanMarkdown builds clean Markdown from legacy structured plan fields so historical
// plan drafts render seamlessly and pass downstream into `implement` without losing detail.
func ComposePlanMarkdown(
	summary string,
	boundaries []string,
	conflicts []LegacyProductConflict,
	upstreamSamples []string,
	steps []LegacyPlanStep,
	risks []string,
) string {
	var b strings.Builder
	if s := strings.TrimSpace(summary); s != "" {
		b.WriteString("### 方案概述\n")
		b.WriteString(s)
		b.WriteString("\n\n")
	}
	if len(conflicts) > 0 || len(boundaries) > 0 {
		b.WriteString("### 技术边界与需求冲突\n")
		for _, c := range conflicts {
			item := strings.TrimSpace(c.ProductItem)
			real := strings.TrimSpace(c.TechnicalReality)
			sug := strings.TrimSpace(c.TradeoffSuggestion)
			if item == "" && real == "" {
				continue
			}
			fmt.Fprintf(&b, "- **需求「%s」** ↔ %s", item, real)
			if sug != "" {
				fmt.Fprintf(&b, "（折中建议：%s）", sug)
			}
			b.WriteString("\n")
		}
		for _, tb := range boundaries {
			if t := strings.TrimSpace(tb); t != "" {
				fmt.Fprintf(&b, "- %s\n", t)
			}
		}
		b.WriteString("\n")
	}
	if len(steps) > 0 {
		b.WriteString("### 施工步骤与涉及文件\n")
		for idx, st := range steps {
			fmt.Fprintf(&b, "%d. **%s**\n", idx+1, strings.TrimSpace(st.Title))
			if len(st.Files) > 0 {
				quoted := make([]string, 0, len(st.Files))
				for _, f := range st.Files {
					if tf := strings.TrimSpace(f); tf != "" {
						quoted = append(quoted, "`"+tf+"`")
					}
				}
				if len(quoted) > 0 {
					fmt.Fprintf(&b, "   - 涉及文件：%s\n", strings.Join(quoted, "、"))
				}
			}
			if cp := strings.TrimSpace(st.Checkpoint); cp != "" {
				fmt.Fprintf(&b, "   - 验证点：%s\n", cp)
			}
		}
		b.WriteString("\n")
	}
	if len(upstreamSamples) > 0 {
		b.WriteString("### 建议核对的上游/接口样例\n")
		for _, us := range upstreamSamples {
			if t := strings.TrimSpace(us); t != "" {
				fmt.Fprintf(&b, "- %s\n", t)
			}
		}
		b.WriteString("\n")
	}
	if len(risks) > 0 {
		b.WriteString("### 风险点与自审\n")
		for _, r := range risks {
			if t := strings.TrimSpace(r); t != "" {
				fmt.Fprintf(&b, "- %s\n", t)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// NormalizePlanArguments validates and normalizes `submit_plan_result` arguments while
// preserving compatibility with both Markdown-first (`plan_markdown`) and legacy (`summary`/`steps`) payloads.
func NormalizePlanArguments(argMap map[string]any) (json.RawMessage, string, error) {
	if argMap == nil {
		return nil, "", fmt.Errorf("arguments must be a JSON object")
	}

	verdict, _ := argMap["verdict"].(string)
	verdict = strings.TrimSpace(verdict)
	if verdict == "" {
		verdict = "pass"
	}
	switch verdict {
	case "pass", "need_human", "rework", "fail":
	default:
		return nil, "", fmt.Errorf("invalid verdict %q (allowed: pass, need_human, rework, fail)", verdict)
	}
	argMap["verdict"] = verdict

	planMD, _ := argMap["plan_markdown"].(string)
	planMD = strings.TrimSpace(planMD)
	summary, _ := argMap["summary"].(string)
	summary = strings.TrimSpace(summary)
	hasSteps := false
	if rawSteps, ok := argMap["steps"].([]any); ok && len(rawSteps) > 0 {
		hasSteps = true
	}

	if planMD == "" && summary == "" && !hasSteps {
		return nil, "", fmt.Errorf("either \"plan_markdown\" or \"summary\" must be non-empty")
	}
	if planMD != "" {
		argMap["plan_markdown"] = planMD
		if summary == "" {
			if derived := ExtractSummaryFromMarkdown(planMD); derived != "" {
				argMap["summary"] = derived
			}
		}
	}

	normalizeQuestionList(argMap)

	raw, err := json.Marshal(argMap)
	if err != nil {
		return nil, "", fmt.Errorf("encode normalized plan arguments: %w", err)
	}
	return json.RawMessage(raw), verdict, nil
}

// BuildPlanFallbackSubmission wraps plain-text / Markdown output from a model/CLI that
// did not call `submit_plan_result` into a valid GateSubmission instead of hard-failing,
// synthesizing an explicit 1-node default ExecutionPlan.
func BuildPlanFallbackSubmission(rawOutput string) GateSubmission {
	md := strings.TrimSpace(rawOutput)
	summary := ExtractSummaryFromMarkdown(md)
	objective := summary
	if objective == "" {
		objective = "按已批准技术方案执行开发实现与自检"
	}
	payloadObj := map[string]any{
		"verdict":         "need_human",
		"assistant_reply": "本轮模型直接输出了 Markdown 技术方案，平台已自动承接为活草案；你可以直接批准进入编码，或继续对话调整细节。",
		"plan_markdown":   md,
		"summary":         summary,
		"fallback_parsed": true,
		"execution_plan": map[string]any{
			"version": 1,
			"summary": objective,
			"nodes": []map[string]any{
				{
					"id":        "impl-default",
					"title":     "默认开发实现",
					"kind":      "sub_sop",
					"sopKey":    "default",
					"objective": objective,
				},
			},
		},
	}
	raw, _ := json.Marshal(payloadObj)
	return GateSubmission{
		ToolName:    "submit_plan_result",
		Verdict:     "need_human",
		Payload:     json.RawMessage(raw),
		SubmittedAt: time.Now().UTC(),
	}
}

// IsInvalidFallbackPlanPayload reports whether a plan attempt's fallback_parsed payload
// contains only an execution/tool failure status note rather than an actionable technical plan.
func IsInvalidFallbackPlanPayload(rawJSON string) bool {
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return false
	}
	var parsed struct {
		FallbackParsed bool            `json:"fallback_parsed"`
		PlanMarkdown   string          `json:"plan_markdown"`
		Summary        string          `json:"summary"`
		Steps          json.RawMessage `json:"steps"`
		Questions      []any           `json:"questions"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return false
	}
	if !parsed.FallbackParsed || len(parsed.Questions) > 0 {
		return false
	}
	if trimmedSteps := strings.TrimSpace(string(parsed.Steps)); trimmedSteps != "" && trimmedSteps != "null" && trimmedSteps != "[]" {
		var steps []any
		if json.Unmarshal(parsed.Steps, &steps) == nil && len(steps) > 0 {
			return false
		}
	}
	text := strings.TrimSpace(parsed.PlanMarkdown)
	if text == "" {
		text = strings.TrimSpace(parsed.Summary)
	}
	return IsExecutionStatusNote(text)
}
