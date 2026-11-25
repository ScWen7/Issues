package checker

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// LoadProfileYAML loads a repository-local .agentplatform/checker.yaml profile.
func LoadProfileYAML(path string) (domain.CheckerProfile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.CheckerProfile{}, err
	}
	var p domain.CheckerProfile
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return domain.CheckerProfile{}, fmt.Errorf("parse checker profile %q: %w", path, err)
	}
	return p, nil
}

// ReportHubDefaultProfile returns the empirical CheckerProfile for ReportHub
// based on S0 baseline (R1/R8/R9 incremental diff blockers + R4/R7 manual confirm triggers).
// BaseRef is intentionally empty so RunProfile resolves the full task range (explicit base or merge-base)
// instead of blindly using HEAD~1 and missing earlier commits.
func ReportHubDefaultProfile(projectID string) domain.CheckerProfile {
	return domain.CheckerProfile{
		ID:        "reporthub-default",
		ProjectID: projectID,
		Name:      "ReportHub 默认确定性检查与增量红线",
		DiffRules: []domain.DiffRedlineRule{
			{
				ID:             "R1",
				Name:           "Service 禁抛 RuntimeException",
				Description:    "Service 层新增代码禁止直接抛出裸 RuntimeException，应使用业务异常",
				FileGlobs:      []string{"*Service*.java", "*service*.java"},
				Pattern:        `throw\s+new\s+RuntimeException\s*\(`,
				Severity:       domain.DiffSeverityBlock,
				AddedLinesOnly: true,
			},
			{
				ID:             "R8",
				Name:           "Mapper XML 禁 ${} 拼接",
				Description:    "MyBatis Mapper XML 新增行禁止使用 ${}，防止 SQL 注入",
				FileGlobs:      []string{"*Mapper*.xml", "*mapper*.xml"},
				Pattern:        `\$\{[^}]+\}`,
				Severity:       domain.DiffSeverityBlock,
				AddedLinesOnly: true,
			},
			{
				ID:             "R9",
				Name:           "禁明文密钥与敏感信息入库/日志",
				Description:    "禁止新增硬编码 app-secret/password/token 或在日志中直接打印敏感字段",
				FileGlobs:      []string{"*.java", "*.yml", "*.yaml", "*.properties", "*.ts", "*.tsx", "*.js", "*.json"},
				Pattern:        `(?i)(app[-_]?secret\s*[:=]\s*["']?[A-Za-z0-9_\-]{8,}|(password|secret|access_token|private_key)\s*[:=]\s*["'][^"'\s]{6,}["']|log\.(info|debug|warn|error)\([^)]*(password|secret|token))`,
				Severity:       domain.DiffSeverityBlock,
				AddedLinesOnly: true,
			},
			{
				ID:             "R4",
				Name:           "DDL 变更需人工确认",
				Description:    "检测到 .sql DDL 文件或建表/改表语句变更，需在验收前人工核对",
				FileGlobs:      []string{"*.sql"},
				Pattern:        `(?i)\b(CREATE|ALTER|DROP|TRUNCATE)\s+(TABLE|INDEX|DATABASE|VIEW)\b`,
				Severity:       domain.DiffSeverityManualConfirm,
				AddedLinesOnly: true,
			},
			{
				ID:             "R7",
				Name:           "Controller 接口契约变更需人工确认",
				Description:    "检测到 Controller 路由或签名变更，需确认前后端/上游契约同步",
				FileGlobs:      []string{"*Controller.java"},
				Pattern:        `@(GetMapping|PostMapping|PutMapping|DeleteMapping|PatchMapping|RequestMapping)\b`,
				Severity:       domain.DiffSeverityManualConfirm,
				AddedLinesOnly: true,
			},
		},
	}
}

// EvaluateUnifiedDiff scans only added lines (when AddedLinesOnly is true) in a unified git diff
// against the configured DiffRedlineRules, never flagging untouched legacy code.
func EvaluateUnifiedDiff(unifiedDiff string, rules []domain.DiffRedlineRule) ([]domain.DiffFinding, []string, error) {
	compiled := make([]*regexp.Regexp, len(rules))
	for i, r := range rules {
		if r.Pattern == "" {
			continue
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			return nil, nil, fmt.Errorf("compile diff rule %s pattern: %w", r.ID, err)
		}
		compiled[i] = re
	}

	var findings []domain.DiffFinding
	manualSet := make(map[string]bool)
	var manualItems []string

	var currentFile string
	var currentLine int
	hunkRe := regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

	for _, rawLine := range strings.Split(unifiedDiff, "\n") {
		if strings.HasPrefix(rawLine, "+++ b/") {
			currentFile = strings.TrimPrefix(rawLine, "+++ b/")
			currentLine = 0
			continue
		}
		if strings.HasPrefix(rawLine, "+++ /dev/null") {
			currentFile = ""
			continue
		}
		if m := hunkRe.FindStringSubmatch(rawLine); m != nil {
			n, _ := strconv.Atoi(m[1])
			currentLine = n - 1
			continue
		}
		if currentFile == "" {
			continue
		}
		if strings.HasPrefix(rawLine, "+") && !strings.HasPrefix(rawLine, "+++") {
			currentLine++
			addedContent := strings.TrimPrefix(rawLine, "+")
			for i, rule := range rules {
				if !matchesAnyGlob(currentFile, rule.FileGlobs) {
					continue
				}
				if compiled[i] != nil && !compiled[i].MatchString(addedContent) {
					continue
				}
				finding := domain.DiffFinding{
					RuleID:   rule.ID,
					RuleName: rule.Name,
					Severity: rule.Severity,
					File:     currentFile,
					Line:     currentLine,
					Snippet:  strings.TrimSpace(addedContent),
					Message:  rule.Description,
				}
				findings = append(findings, finding)
				if rule.Severity == domain.DiffSeverityManualConfirm {
					item := fmt.Sprintf("[%s] %s (%s:%d)", rule.ID, rule.Name, currentFile, currentLine)
					if !manualSet[item] {
						manualSet[item] = true
						manualItems = append(manualItems, item)
					}
				}
			}
		} else if !strings.HasPrefix(rawLine, "-") && !strings.HasPrefix(rawLine, `\`) {
			currentLine++
		}
	}

	return findings, manualItems, nil
}

func matchesAnyGlob(path string, globs []string) bool {
	if len(globs) == 0 {
		return true
	}
	base := filepath.Base(path)
	for _, g := range globs {
		if ok, _ := filepath.Match(g, base); ok {
			return true
		}
		if ok, _ := filepath.Match(g, path); ok {
			return true
		}
	}
	return false
}

// RunProfile executes deterministic commands and incremental diff redline checks in workspacePath.
// It fails closed when incremental diff collection fails so unverified diffs never report Passed=true.
func RunProfile(ctx context.Context, workspacePath string, profile domain.CheckerProfile) (domain.CheckerReport, error) {
	report := domain.CheckerReport{
		ProfileID: profile.ID,
		BaseRef:   profile.BaseRef,
		Passed:    true,
		RanAt:     time.Now().UTC(),
	}

	// Capture HEAD commit if git repository.
	if head, err := gitOutput(ctx, workspacePath, "rev-parse", "HEAD"); err == nil {
		report.HeadCommit = strings.TrimSpace(head)
	}

	if len(profile.Commands) == 0 {
		report.SkippedChecks = append(report.SkippedChecks, "未配置仓库编译/单测命令检查项")
	}

	// Run configured deterministic commands.
	for _, cmdSpec := range profile.Commands {
		res := runCommandCheck(ctx, workspacePath, cmdSpec)
		report.CommandResults = append(report.CommandResults, res)
		if cmdSpec.Required && !res.Passed {
			report.Passed = false
		}
	}

	// Run incremental diff rules if configured.
	if len(profile.DiffRules) > 0 {
		resolvedBaseRef, resolvedBaseCommit, diffText, err := collectIncrementalDiff(ctx, workspacePath, profile.BaseRef)
		report.BaseRef = resolvedBaseRef
		report.BaseCommit = resolvedBaseCommit
		if err != nil {
			report.DiffScanned = false
			report.DiffError = err.Error()
			report.SkippedChecks = append(report.SkippedChecks, fmt.Sprintf("增量 diff 红线扫描失败（%s）", err.Error()))
			report.Passed = false
			return report, nil
		}
		report.DiffScanned = true
		if diffText != "" {
			findings, manualItems, evalErr := EvaluateUnifiedDiff(diffText, profile.DiffRules)
			if evalErr != nil {
				report.Passed = false
				return report, evalErr
			}
			report.DiffFindings = findings
			report.ManualConfirmItems = manualItems
			for _, f := range findings {
				if f.Severity == domain.DiffSeverityBlock {
					report.Passed = false
				}
			}
		}
	}

	return report, nil
}

// FormatReceiptMarkdown renders an honest, paste-ready Markdown delivery receipt from CheckerReport.
func FormatReceiptMarkdown(r domain.CheckerReport) string {
	var b strings.Builder
	verdict := "通过"
	if !r.Passed {
		verdict = "未通过（存在阻塞项或检查失败）"
	}
	fmt.Fprintf(&b, "## 确定性检查回执（%s）\n\n", r.ProfileID)
	fmt.Fprintf(&b, "- **检查结论**：%s\n", verdict)
	if r.BaseCommit != "" || r.HeadCommit != "" {
		fmt.Fprintf(&b, "- **检查区间**：`%s` (%s) → `%s`\n", shortSHA(r.BaseCommit), r.BaseRef, shortSHA(r.HeadCommit))
	}
	fmt.Fprintf(&b, "- **增量红线扫描**：%v\n", r.DiffScanned)
	if r.DiffError != "" {
		fmt.Fprintf(&b, "- **扫描错误**：%s\n", r.DiffError)
	}

	if len(r.CommandResults) > 0 {
		b.WriteString("\n### 已执行命令检查\n")
		for _, c := range r.CommandResults {
			st := "PASS"
			if !c.Passed {
				st = fmt.Sprintf("FAIL (exit=%d)", c.ExitCode)
			}
			fmt.Fprintf(&b, "- [%s] **%s** (`%s`, %dms)\n", st, c.Name, c.Command, c.DurationMS)
		}
	}

	if len(r.DiffFindings) > 0 {
		b.WriteString("\n### 增量 Diff 红线命中\n")
		for _, f := range r.DiffFindings {
			fmt.Fprintf(&b, "- [%s][%s] %s `%s:%d` — `%s`\n", f.Severity, f.RuleID, f.RuleName, f.File, f.Line, f.Snippet)
		}
	}

	if len(r.ManualConfirmItems) > 0 {
		b.WriteString("\n### 需人工核对项\n")
		for _, m := range r.ManualConfirmItems {
			fmt.Fprintf(&b, "- %s\n", m)
		}
	}

	if len(r.SkippedChecks) > 0 {
		b.WriteString("\n### 未执行 / 跳过项\n")
		for _, s := range r.SkippedChecks {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	return b.String()
}

func shortSHA(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	if s == "" {
		return "unknown"
	}
	return s
}

func runCommandCheck(ctx context.Context, workspacePath string, spec domain.CheckerCommand) domain.CheckerCommandResult {
	timeout := time.Duration(spec.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	dir := workspacePath
	if spec.WorkDir != "" {
		dir = filepath.Join(workspacePath, spec.WorkDir)
	}
	start := time.Now()
	cmd := exec.CommandContext(cctx, "sh", "-c", spec.Command)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return domain.CheckerCommandResult{
		ID:         spec.ID,
		Name:       spec.Name,
		Command:    spec.Command,
		ExitCode:   exitCode,
		Passed:     err == nil,
		Required:   spec.Required,
		DurationMS: time.Since(start).Milliseconds(),
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
	}
}

func collectIncrementalDiff(ctx context.Context, workspacePath, baseRef string) (resolvedRef string, baseCommit string, diffText string, err error) {
	if _, gitErr := gitOutput(ctx, workspacePath, "rev-parse", "--git-dir"); gitErr != nil {
		return baseRef, "", "", fmt.Errorf("workspace is not a git repository: %w", gitErr)
	}

	if baseRef != "" {
		sha, revErr := gitOutput(ctx, workspacePath, "rev-parse", "--verify", baseRef)
		if revErr != nil {
			return baseRef, "", "", fmt.Errorf("invalid base ref %q: %w", baseRef, revErr)
		}
		baseCommit = strings.TrimSpace(sha)
		out, diffErr := gitOutput(ctx, workspacePath, "diff", "-U0", baseCommit)
		if diffErr != nil {
			return baseRef, baseCommit, "", fmt.Errorf("git diff against %s failed: %w", baseRef, diffErr)
		}
		return baseRef, baseCommit, out, nil
	}

	// Auto-detect merge-base against common default branches so multi-commit feature branches scan all commits.
	headSHA, headErr := gitOutput(ctx, workspacePath, "rev-parse", "HEAD")
	if headErr != nil {
		return "", "", "", fmt.Errorf("resolve HEAD: %w", headErr)
	}
	headTrim := strings.TrimSpace(headSHA)

	for _, candidate := range []string{"origin/main", "origin/master", "main", "master"} {
		if _, verifyErr := gitOutput(ctx, workspacePath, "rev-parse", "--verify", candidate); verifyErr != nil {
			continue
		}
		mb, mbErr := gitOutput(ctx, workspacePath, "merge-base", "HEAD", candidate)
		if mbErr != nil {
			continue
		}
		mbTrim := strings.TrimSpace(mb)
		if mbTrim != "" && mbTrim != headTrim {
			out, diffErr := gitOutput(ctx, workspacePath, "diff", "-U0", mbTrim)
			if diffErr != nil {
				return candidate, mbTrim, "", fmt.Errorf("git diff against merge-base %s failed: %w", candidate, diffErr)
			}
			return candidate, mbTrim, out, nil
		}
	}

	// Fallback: uncommitted working tree changes against HEAD.
	out, diffErr := gitOutput(ctx, workspacePath, "diff", "-U0", "HEAD")
	if diffErr != nil {
		return "HEAD", headTrim, "", fmt.Errorf("git diff against HEAD failed: %w", diffErr)
	}
	return "HEAD", headTrim, out, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}
