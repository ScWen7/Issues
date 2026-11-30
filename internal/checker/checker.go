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
	"syscall"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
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

// GenericDefaultProfile returns a minimal project-agnostic redline profile (secret leak guard)
// when a repository has neither .agentplatform/checker.yaml nor a specific project profile.
func GenericDefaultProfile(projectID string) domain.CheckerProfile {
	return domain.CheckerProfile{
		ID:        "generic-default",
		ProjectID: projectID,
		Name:      "通用增量安全红线检查",
		DiffRules: []domain.DiffRedlineRule{
			{
				ID:             "R9",
				Name:           "禁明文密钥与敏感信息入库/日志",
				Description:    "禁止新增硬编码 app-secret/password/token 或在日志中直接打印敏感字段",
				FileGlobs:      []string{"*.go", "*.java", "*.yml", "*.yaml", "*.properties", "*.ts", "*.tsx", "*.js", "*.json", "*.py"},
				Pattern:        `(?i)(app[-_]?secret\s*[:=]\s*["']?[A-Za-z0-9_\-]{8,}|(password|secret|access_token|private_key)\s*[:=]\s*["'][^"'\s]{6,}["']|log\.(info|debug|warn|error)\([^)]*(password|secret|token))`,
				Severity:       domain.DiffSeverityBlock,
				AddedLinesOnly: true,
			},
		},
	}
}

// ResolveEffectiveProfile loads the repository's .agentplatform/checker.yaml if present,
// otherwise falls back to the project's configured profile or GenericDefaultProfile.
// Call this BEFORE implement starts so the profile cannot be weakened during coding.
func ResolveEffectiveProfile(workspacePath string, proj domain.Project) domain.CheckerProfile {
	if workspacePath != "" {
		localPath := filepath.Join(workspacePath, ".agentplatform", "checker.yaml")
		if p, err := LoadProfileYAML(localPath); err == nil {
			if p.ID == "" {
				p.ID = "repo-checker-yaml"
			}
			if p.ProjectID == "" {
				p.ProjectID = proj.ID
			}
			return p
		}
	}
	if proj.CheckerProfileRef == "reporthub-default" || proj.ID == "reporthub" {
		return ReportHubDefaultProfile(proj.ID)
	}
	return GenericDefaultProfile(proj.ID)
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
	report, _, err := RunProfileWithDiff(ctx, workspacePath, profile, profile.BaseRef, 0)
	return report, err
}

// RunProfileWithDiff executes deterministic commands and incremental diff redline checks
// between baseRefOrToken (commit/ref or "<head>:<tree>" snapshot token) and the current
// working tree snapshot (including untracked non-ignored files), returning both the report
// and the raw unified diff so downstream review shares the exact same diff.
func RunProfileWithDiff(
	ctx context.Context,
	workspacePath string,
	profile domain.CheckerProfile,
	baseRefOrToken string,
	fixRound int,
) (domain.CheckerReport, string, error) {
	report := domain.CheckerReport{
		ProfileID: profile.ID,
		BaseRef:   baseRefOrToken,
		Passed:    true,
		FixRound:  fixRound,
		RanAt:     time.Now().UTC(),
	}

	snap, snapErr := runtime.SnapshotWorkspace(ctx, workspacePath)
	if snapErr == nil && snap.IsGitRepo {
		report.HeadCommit = snap.Token
	}

	if len(profile.Commands) == 0 && profile.ID != "workspace-snapshot" && profile.ID != "workspace-diff" {
		report.SkippedChecks = append(report.SkippedChecks, "该检查节点暂未配置检查命令")
	}

	// Run configured deterministic commands.
	for _, cmdSpec := range profile.Commands {
		res := runCommandCheck(ctx, workspacePath, cmdSpec)
		report.CommandResults = append(report.CommandResults, res)
		if cmdSpec.Required && !res.Passed {
			report.Passed = false
		}
	}

	// Always compute incremental diff against base snapshot when in a git repo or when diff rules exist.
	var diffText string
	if len(profile.DiffRules) > 0 || (snapErr == nil && snap.IsGitRepo) {
		resolvedBaseRef, resolvedBaseCommit, dText, changedFiles, err := collectIncrementalDiff(ctx, workspacePath, baseRefOrToken, snap, snapErr)
		report.BaseRef = resolvedBaseRef
		report.BaseCommit = resolvedBaseCommit
		report.ChangedFiles = changedFiles
		if err != nil {
			if len(profile.DiffRules) > 0 {
				report.DiffScanned = false
				report.DiffError = err.Error()
				report.SkippedChecks = append(report.SkippedChecks, fmt.Sprintf("增量 diff 红线扫描失败（%s）", err.Error()))
				report.Passed = false
				return report, "", nil
			}
		} else {
			diffText = dText
			report.DiffScanned = true
			if diffText != "" && len(profile.DiffRules) > 0 {
				findings, manualItems, evalErr := EvaluateUnifiedDiff(diffText, profile.DiffRules)
				if evalErr != nil {
					report.Passed = false
					return report, diffText, evalErr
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
	}

	return report, diffText, nil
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
		fmt.Fprintf(&b, "- **检查区间**：`%s` (%s) → `%s`\n", runtime.FormatSnapshotShort(r.BaseCommit), r.BaseRef, runtime.FormatSnapshotShort(r.HeadCommit))
	}
	fmt.Fprintf(&b, "- **增量红线扫描**：%v（变更文件 %d 个）\n", r.DiffScanned, len(r.ChangedFiles))
	if r.FixRound > 0 {
		fmt.Fprintf(&b, "- **自动修复轮次**：第 %d 轮\n", r.FixRound)
	}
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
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
	rawOut := stdout.String()
	rawErr := stderr.String()
	excerpt := ""
	if err != nil {
		excerpt = ExtractFailureExcerpt(rawOut, rawErr, 40)
	}
	return domain.CheckerCommandResult{
		ID:         spec.ID,
		Name:       spec.Name,
		Command:    spec.Command,
		ExitCode:   exitCode,
		Passed:     err == nil,
		Required:   spec.Required,
		DurationMS: time.Since(start).Milliseconds(),
		Excerpt:    excerpt,
		Stdout:     clipCommandOutput(rawOut),
		Stderr:     clipCommandOutput(rawErr),
	}
}

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	springExitRe     = regexp.MustCompile(`^(\[(INFO|ERROR|WARN)\]|\d{4}-\d{2}-\d{2}|Tests run:)`)
	excerptNoiseRe   = regexp.MustCompile(`(?i)^(WARNING: |OpenJDK .*VM warning|Java HotSpot|.*Mockito is currently self-attaching|\s*-javaagent|\[INFO\] (Download|Progress)|\[ERROR\] (-> \[Help|To see the full|Re-run Maven|For more information|\[Help \d)|\[ERROR\]\s*$)`)
	excerptSignalRe  = regexp.MustCompile(`(?i)(\[ERROR\]|BUILD FAILURE|<<< (FAILURE|ERROR)!|Tests run:.*(Failures|Errors): [1-9]|^\s*(--- )?FAIL\b|panic:|npm ERR!|error TS\d+|\berror(\[E\d+\])?:|Caused by:|AssertionError|Exception:)`)
)

// ExtractFailureExcerpt filters JVM/Spring/Maven noise across combined stdout+stderr and
// extracts high-signal failure lines with small surrounding context.
func ExtractFailureExcerpt(stdout, stderr string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 40
	}
	combined := strings.TrimSpace(stdout)
	if trimmedErr := strings.TrimSpace(stderr); trimmedErr != "" {
		if combined != "" {
			combined += "\n" + trimmedErr
		} else {
			combined = trimmedErr
		}
	}
	if combined == "" {
		return ""
	}

	rawLines := strings.Split(strings.ReplaceAll(combined, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	inSpringReport := false
	for _, raw := range rawLines {
		clean := strings.TrimRight(ansiEscapeRe.ReplaceAllString(raw, ""), " \t")
		if strings.Contains(clean, "CONDITIONS EVALUATION REPORT") {
			inSpringReport = true
			continue
		}
		if inSpringReport && springExitRe.MatchString(clean) {
			inSpringReport = false
		}
		if inSpringReport || excerptNoiseRe.MatchString(clean) {
			continue
		}
		if len(lines) > 0 && clean == lines[len(lines)-1] {
			continue
		}
		lines = append(lines, clean)
	}

	keep := make([]bool, len(lines))
	matchedCount := 0
	for i, l := range lines {
		if excerptSignalRe.MatchString(l) {
			for j := i - 1; j <= i+2; j++ {
				if j >= 0 && j < len(lines) && strings.TrimSpace(lines[j]) != "" && !keep[j] {
					keep[j] = true
					matchedCount++
				}
			}
		}
	}

	var picked []string
	if matchedCount > 0 {
		picked = make([]string, 0, matchedCount)
		for i, l := range lines {
			if keep[i] {
				picked = append(picked, l)
			}
		}
	} else {
		nonEmpty := make([]string, 0, len(lines))
		for _, l := range lines {
			if strings.TrimSpace(l) != "" {
				nonEmpty = append(nonEmpty, l)
			}
		}
		if len(nonEmpty) > 30 {
			picked = nonEmpty[len(nonEmpty)-30:]
		} else {
			picked = nonEmpty
		}
	}

	if len(picked) <= maxLines {
		return strings.Join(picked, "\n")
	}
	if maxLines < 15 {
		return strings.Join(picked[:maxLines], "\n")
	}
	headLen := 10
	tailLen := maxLines - headLen - 1
	out := make([]string, 0, maxLines)
	out = append(out, picked[:headLen]...)
	out = append(out, "…")
	out = append(out, picked[len(picked)-tailLen:]...)
	return strings.Join(out, "\n")
}

func clipCommandOutput(s string) string {
	const (
		headBudget = 4 * 1024
		tailBudget = 60 * 1024
	)
	if len(s) <= headBudget+tailBudget {
		return s
	}
	headEnd := headBudget
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	tailStart := len(s) - tailBudget
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	if tailStart <= headEnd {
		return s
	}
	return s[:headEnd] + "\n... [输出过长，已保留头部 4KB 与尾部 60KB] ...\n" + s[tailStart:]
}

func collectIncrementalDiff(
	ctx context.Context,
	workspacePath, baseRef string,
	curSnap runtime.WorkspaceSnapshot,
	snapErr error,
) (resolvedRef string, baseCommit string, diffText string, changedFiles []string, err error) {
	if snapErr != nil {
		return baseRef, "", "", nil, fmt.Errorf("snapshot workspace failed: %w", snapErr)
	}
	if !curSnap.IsGitRepo {
		return baseRef, "", "", nil, fmt.Errorf("workspace is not a git repository")
	}

	if baseRef != "" {
		baseTree, treeErr := runtime.ResolveTreeOID(ctx, workspacePath, baseRef)
		if treeErr != nil {
			return baseRef, "", "", nil, fmt.Errorf("invalid base ref %q: %w", baseRef, treeErr)
		}
		headPart, _ := runtime.ParseSnapshotToken(baseRef)
		if sha, revErr := gitOutput(ctx, workspacePath, "rev-parse", "--verify", headPart); revErr == nil {
			baseCommit = strings.TrimSpace(sha)
			if _, hasTree := runtime.ParseSnapshotToken(baseRef); hasTree != "" {
				baseCommit = baseRef
			}
		} else {
			baseCommit = baseRef
		}
		dText, files, diffErr := runtime.DiffTrees(ctx, workspacePath, baseTree, curSnap.TreeOID)
		if diffErr != nil {
			return baseRef, baseCommit, "", nil, fmt.Errorf("git diff against %s failed: %w", baseRef, diffErr)
		}
		return baseRef, baseCommit, dText, files, nil
	}

	// Auto-detect merge-base against common default branches so multi-commit feature branches scan all commits.
	for _, candidate := range []string{"origin/main", "origin/master", "main", "master"} {
		if _, verifyErr := gitOutput(ctx, workspacePath, "rev-parse", "--verify", candidate); verifyErr != nil {
			continue
		}
		mb, mbErr := gitOutput(ctx, workspacePath, "merge-base", "HEAD", candidate)
		if mbErr != nil {
			continue
		}
		mbTrim := strings.TrimSpace(mb)
		if mbTrim != "" && mbTrim != curSnap.HeadCommit {
			baseTree, treeErr := runtime.ResolveTreeOID(ctx, workspacePath, mbTrim)
			if treeErr != nil {
				continue
			}
			dText, files, diffErr := runtime.DiffTrees(ctx, workspacePath, baseTree, curSnap.TreeOID)
			if diffErr != nil {
				return candidate, mbTrim, "", nil, fmt.Errorf("git diff against merge-base %s failed: %w", candidate, diffErr)
			}
			return candidate, mbTrim, dText, files, nil
		}
	}

	// Fallback: uncommitted & untracked working tree changes against HEAD.
	dText, files, diffErr := runtime.DiffTrees(ctx, workspacePath, curSnap.HeadTree, curSnap.TreeOID)
	if diffErr != nil {
		return "HEAD", curSnap.HeadCommit, "", nil, fmt.Errorf("git diff against HEAD failed: %w", diffErr)
	}
	return "HEAD", curSnap.HeadCommit, dText, files, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}
