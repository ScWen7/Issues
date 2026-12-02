package checker

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// Spec identifies a check step and the commands it explicitly requests.
type Spec struct {
	ID       string                  `json:"id"`
	Name     string                  `json:"name"`
	Commands []domain.CheckerCommand `json:"commands"`
}

// Run executes the step's commands against the workspace captured in the report.
func Run(ctx context.Context, workspacePath string, spec Spec, baseRefOrToken string, fixRound int) (domain.CheckerReport, string, error) {
	report, diff := collectDiff(ctx, workspacePath, baseRefOrToken, len(spec.Commands) > 0)
	report.ProfileID, report.Name, report.FixRound = spec.ID, spec.Name, fixRound
	if len(spec.Commands) == 0 {
		report.SkippedChecks = append(report.SkippedChecks, "未配置检查命令")
	}
	// A dirty snapshot token carries the tree object usable by git diff.
	base, tree := runtime.ParseSnapshotToken(report.BaseCommit)
	if tree != "" {
		base = tree
	}
	for _, command := range spec.Commands {
		result := runCommandCheck(ctx, workspacePath, command, base)
		report.CommandResults = append(report.CommandResults, result)
		if command.Required && !result.Passed {
			report.Passed = false
		}
	}
	return report, diff, nil
}

// CollectDiff captures changed paths and their bounded unified diff, without running checks.
func CollectDiff(ctx context.Context, workspacePath, baseRefOrToken string) (domain.CheckerReport, string, error) {
	report, diff := collectDiff(ctx, workspacePath, baseRefOrToken, false)
	report.ProfileID, report.Name = "workspace-snapshot", "工作区变更快照"
	return report, diff, nil
}

func collectDiff(ctx context.Context, workspacePath, baseRef string, allowNonGit bool) (domain.CheckerReport, string) {
	report := domain.CheckerReport{BaseRef: baseRef, Passed: true, RanAt: time.Now().UTC()}
	snap, err := runtime.SnapshotWorkspace(ctx, workspacePath)
	if err == nil && !snap.IsGitRepo && allowNonGit && baseRef == "" {
		return report, ""
	}
	var diff string
	switch {
	case err != nil:
		err = fmt.Errorf("snapshot workspace failed: %w", err)
	case !snap.IsGitRepo:
		err = fmt.Errorf("workspace is not a git repository")
	default:
		report.HeadCommit = snap.Token
		var tree string
		report.BaseRef, report.BaseCommit, tree, err = resolveBase(ctx, workspacePath, baseRef, snap)
		if err == nil {
			diff, report.ChangedFiles, err = diffTrees(ctx, workspacePath, tree, snap.TreeOID)
		}
	}
	if err != nil {
		report.Passed = false
		report.DiffError = err.Error()
		report.SkippedChecks = append(report.SkippedChecks, fmt.Sprintf("增量 diff 采集失败（%s）", err))
		return report, ""
	}
	report.DiffScanned = true
	return report, diff
}

// FormatReceiptMarkdown renders an honest, paste-ready Markdown delivery receipt from CheckerReport.
func FormatReceiptMarkdown(r domain.CheckerReport) string {
	var b strings.Builder
	verdict := "通过"
	if !r.Passed {
		verdict = "未通过（存在阻塞项或检查失败）"
	} else if len(r.CommandResults) == 0 && len(r.DiffFindings) == 0 {
		verdict = "仅采集变更快照"
	}
	name := r.Name
	if name == "" {
		name = r.ProfileID
	}
	fmt.Fprintf(&b, "## 确定性检查回执（%s）\n\n", name)
	fmt.Fprintf(&b, "- **检查结论**：%s\n", verdict)
	if r.BaseCommit != "" || r.HeadCommit != "" {
		fmt.Fprintf(&b, "- **检查区间**：`%s` (%s) → `%s`\n", runtime.FormatSnapshotShort(r.BaseCommit), r.BaseRef, runtime.FormatSnapshotShort(r.HeadCommit))
	}
	fmt.Fprintf(&b, "- **变更快照采集**：%v（变更文件 %d 个）\n", r.DiffScanned, len(r.ChangedFiles))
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

const captureLimit = 512 << 10

type boundedOutput struct {
	buf       bytes.Buffer
	truncated bool
}

func (w *boundedOutput) Write(p []byte) (int, error) {
	keep := min(len(p), captureLimit-w.buf.Len())
	w.buf.Write(p[:keep])
	w.truncated = w.truncated || keep < len(p)
	return len(p), nil
}

func (w *boundedOutput) String() string {
	if w.truncated {
		return strings.ToValidUTF8(w.buf.String(), "�") + "\n... [输出超过 512 KiB，已截断] ..."
	}
	return w.buf.String()
}

func runCommandCheck(ctx context.Context, workspacePath string, spec domain.CheckerCommand, base string) domain.CheckerCommandResult {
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
	cmd.Env = append(runtime.FilterPlatformSecretEnv(cmd.Environ()), "AGENTPLATFORM_BASE_COMMIT="+base)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	var stdout, stderr boundedOutput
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
	ansiEscapeRe    = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	springExitRe    = regexp.MustCompile(`^(\[(INFO|ERROR|WARN)\]|\d{4}-\d{2}-\d{2}|Tests run:)`)
	excerptNoiseRe  = regexp.MustCompile(`(?i)^(WARNING: |OpenJDK .*VM warning|Java HotSpot|.*Mockito is currently self-attaching|\s*-javaagent|\[INFO\] (Download|Progress)|\[ERROR\] (-> \[Help|To see the full|Re-run Maven|For more information|\[Help \d)|\[ERROR\]\s*$)`)
	excerptSignalRe = regexp.MustCompile(`(?i)(\[ERROR\]|BUILD FAILURE|<<< (FAILURE|ERROR)!|Tests run:.*(Failures|Errors): [1-9]|^\s*(--- )?FAIL\b|panic:|npm ERR!|error TS\d+|\berror(\[E\d+\])?:|Caused by:|AssertionError|Exception:)`)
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

func resolveBase(ctx context.Context, dir, ref string, snap runtime.WorkspaceSnapshot) (baseRef, commit, tree string, err error) {
	if ref != "" {
		tree, err = runtime.ResolveExactTreeOID(ctx, dir, ref)
		if err != nil {
			return ref, "", "", fmt.Errorf("invalid base ref %q: %w", ref, err)
		}
		if _, treePart := runtime.ParseSnapshotToken(ref); treePart != "" {
			return ref, ref, tree, nil
		}
		sha, err := gitOutput(ctx, dir, "rev-parse", "--verify", ref)
		return ref, strings.TrimSpace(sha), tree, err
	}

	for _, candidate := range []string{"origin/main", "origin/master", "main", "master"} {
		mb, err := gitOutput(ctx, dir, "merge-base", "HEAD", candidate)
		commit = strings.TrimSpace(mb)
		if err == nil && commit != "" && commit != snap.HeadCommit {
			tree, err = runtime.ResolveExactTreeOID(ctx, dir, commit)
			return candidate, commit, tree, err
		}
	}
	return "HEAD", snap.HeadCommit, snap.HeadTree, nil
}

func diffTrees(ctx context.Context, dir, base, head string) (string, []string, error) {
	if base == head {
		return "", nil, nil
	}
	cmd := exec.CommandContext(ctx, "git", "diff", "-U0", base, head)
	cmd.Dir = dir
	var patch boundedOutput
	cmd.Stdout = &patch
	if err := cmd.Run(); err != nil {
		return "", nil, fmt.Errorf("git diff %s %s: %w", base, head, err)
	}
	names, err := gitOutput(ctx, dir, "diff", "--name-only", "-z", base, head)
	if err != nil {
		return "", nil, fmt.Errorf("git diff --name-only: %w", err)
	}
	return patch.String(), strings.FieldsFunc(names, func(r rune) bool { return r == 0 }), nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}
