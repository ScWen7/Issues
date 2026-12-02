package domain

import (
	"fmt"
	"strings"
	"time"
)

// DiffRuleSeverity classifies the enforcement level of a diff redline rule.
type DiffRuleSeverity string

const (
	DiffSeverityBlock         DiffRuleSeverity = "block"
	DiffSeverityWarn          DiffRuleSeverity = "warn"
	DiffSeverityManualConfirm DiffRuleSeverity = "manual_confirm"
)

// CheckerCommand defines one deterministic shell check (build, unit test, lint, typecheck).
type CheckerCommand struct {
	ID             string `json:"id" yaml:"id"`
	Name           string `json:"name" yaml:"name"`
	WorkDir        string `json:"workDir,omitempty" yaml:"work_dir,omitempty"`
	Command        string `json:"command" yaml:"command"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" yaml:"timeout_seconds,omitempty"`
	Required       bool   `json:"required" yaml:"required"`
}

// DiffRedlineRule defines an incremental git diff static redline or manual confirmation trigger.
type DiffRedlineRule struct {
	ID             string           `json:"id" yaml:"id"`
	Name           string           `json:"name" yaml:"name"`
	Description    string           `json:"description,omitempty" yaml:"description,omitempty"`
	FileGlobs      []string         `json:"fileGlobs,omitempty" yaml:"file_globs,omitempty"`
	Pattern        string           `json:"pattern,omitempty" yaml:"pattern,omitempty"`
	Severity       DiffRuleSeverity `json:"severity" yaml:"severity"`
	AddedLinesOnly bool             `json:"addedLinesOnly" yaml:"added_lines_only"`
}

// CheckerProfile declares self-contained deterministic checks for a repository.
type CheckerProfile struct {
	ID        string            `json:"id" yaml:"id"`
	ProjectID string            `json:"projectId,omitempty" yaml:"project_id,omitempty"`
	Name      string            `json:"name" yaml:"name"`
	BaseRef   string            `json:"baseRef,omitempty" yaml:"base_ref,omitempty"`
	Commands  []CheckerCommand  `json:"commands,omitempty" yaml:"commands,omitempty"`
	DiffRules []DiffRedlineRule `json:"diffRules,omitempty" yaml:"diff_rules,omitempty"`
}

// CheckerCommandResult captures real exit code and output from a command check.
type CheckerCommandResult struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Command    string `json:"command"`
	ExitCode   int    `json:"exitCode"`
	Passed     bool   `json:"passed"`
	Required   bool   `json:"required"`
	DurationMS int64  `json:"durationMs"`
	Excerpt    string `json:"excerpt,omitempty"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
}

// DiffFinding captures a single incremental diff rule match.
type DiffFinding struct {
	RuleID   string           `json:"ruleId"`
	RuleName string           `json:"ruleName"`
	Severity DiffRuleSeverity `json:"severity"`
	File     string           `json:"file"`
	Line     int              `json:"line,omitempty"`
	Snippet  string           `json:"snippet,omitempty"`
	Message  string           `json:"message"`
}

// CommitCheck records the HEAD used by a check that explicitly depends on Git history.
type CommitCheck struct {
	Step    string `json:"step"`
	RepoKey string `json:"repoKey,omitempty"`
	Commit  string `json:"commit"`
}

func (c CommitCheck) Matches(token string) bool {
	head, _, _ := strings.Cut(token, ":")
	return c.Commit != "" && c.Commit == head
}

func (c CommitCheck) DriftReason() string {
	return fmt.Sprintf("检查「%s」绑定的 Git 提交已变化或不可读取，请重跑该检查", c.Step)
}

// CheckerReport aggregates command and diff redline results for a commit range.
type CheckerReport struct {
	CommitChecks       []CommitCheck          `json:"commitChecks,omitempty"`
	ProfileID          string                 `json:"profileId"`
	BaseRef            string                 `json:"baseRef,omitempty"`
	BaseCommit         string                 `json:"baseCommit,omitempty"`
	HeadCommit         string                 `json:"headCommit,omitempty"`
	DiffScanned        bool                   `json:"diffScanned"`
	DiffError          string                 `json:"diffError,omitempty"`
	Passed             bool                   `json:"passed"`
	FixRound           int                    `json:"fixRound,omitempty"`
	ChangedFiles       []string               `json:"changedFiles,omitempty"`
	RepoChangedFiles   map[string][]string    `json:"repoChangedFiles,omitempty"`
	CommandResults     []CheckerCommandResult `json:"commandResults,omitempty"`
	DiffFindings       []DiffFinding          `json:"diffFindings,omitempty"`
	ManualConfirmItems []string               `json:"manualConfirmItems,omitempty"`
	SkippedChecks      []string               `json:"skippedChecks,omitempty"`
	RanAt              time.Time              `json:"ranAt"`
}
