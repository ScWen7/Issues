package checker

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// ReportHubDefaultProfile returns the M1 empirical CheckerProfile for ReportHub
// based on S0 baseline (R1/R8/R9 incremental diff blockers + R4/R7 manual confirm triggers).
func ReportHubDefaultProfile(projectID string) domain.CheckerProfile {
	return domain.CheckerProfile{
		ID:        "reporthub-default",
		ProjectID: projectID,
		Name:      "ReportHub 默认确定性检查与增量红线",
		BaseRef:   "HEAD~1",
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
		diffText, err := collectIncrementalDiff(ctx, workspacePath, profile.BaseRef)
		if err == nil && diffText != "" {
			findings, manualItems, err := EvaluateUnifiedDiff(diffText, profile.DiffRules)
			if err != nil {
				return report, err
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

func collectIncrementalDiff(ctx context.Context, workspacePath, baseRef string) (string, error) {
	if baseRef != "" {
		if out, err := gitOutput(ctx, workspacePath, "diff", "-U0", baseRef); err == nil {
			return out, nil
		}
	}
	return gitOutput(ctx, workspacePath, "diff", "-U0", "HEAD")
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}
