package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

func TestMergeRepoCheckerReportsPreservesFileAndFindingOrigins(t *testing.T) {
	warn := domain.DiffFinding{RuleID: "rule", File: "main.go", Line: 9, Severity: domain.DiffSeverityWarn}
	other := warn
	other.Line = 10
	first := domain.CheckerReport{Passed: false, ChangedFiles: []string{"main.go"}, DiffFindings: []domain.DiffFinding{warn}}
	second := domain.CheckerReport{Passed: true, ChangedFiles: []string{"main.go", "go.mod"}, DiffFindings: []domain.DiffFinding{warn, other}}
	api := mergeCheckerReports(&first, second)
	if api.Passed || !slices.Equal(api.ChangedFiles, second.ChangedFiles) || !slices.Equal(api.DiffFindings, second.DiffFindings) {
		t.Fatalf("lossy single-repository merge: %+v", api)
	}
	reports := map[string]*domain.CheckerReport{"api": api, "worker": &first}
	all := mergeRepoCheckerReports(reports)
	if !slices.Equal(all.ChangedFiles, []string{"api:main.go", "api:go.mod", "worker:main.go"}) ||
		!slices.Equal(all.RepoChangedFiles["api"], api.ChangedFiles) ||
		!slices.Equal(all.RepoChangedFiles["worker"], first.ChangedFiles) {
		t.Fatalf("incorrect file origins: %+v", all)
	}
	if len(all.DiffFindings) != 3 || all.DiffFindings[0].File != "api:main.go" || all.DiffFindings[2].File != "worker:main.go" {
		t.Fatalf("incorrect finding origins: %+v", all.DiffFindings)
	}
	single := mergeRepoCheckerReports(map[string]*domain.CheckerReport{"api": api})
	if !slices.Equal(single.ChangedFiles, second.ChangedFiles) || single.DiffFindings[0].File != "main.go" {
		t.Fatalf("single-repository paths must remain relative: %+v", single)
	}
}

func TestAggregateDAGACCoverage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		packageB string
		second   domain.ACVerificationStatus
		want     domain.ACVerificationStatus
	}{
		{"failed package blocks verified", "b", domain.ACStatusFailed, domain.ACStatusFailed},
		{"partial verification needs confirmation", "b", domain.ACStatusPendingVerification, domain.ACStatusPendingVerification},
		{"stale package invalidates verified", "b", domain.ACStatusStale, domain.ACStatusStale},
		{"all packages verified", "b", domain.ACStatusVerified, domain.ACStatusVerified},
		{"review supersedes same package implementation", "a", domain.ACStatusVerified, domain.ACStatusVerified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := func(status domain.ACVerificationStatus, evidence string) string {
				raw, _ := json.Marshal(map[string]any{"ac_coverage": []domain.ACVerificationItem{{ACID: "AC1", Text: "works", Status: status, Evidence: evidence, VerifiedInVersion: 3}}})
				return string(raw)
			}
			first := domain.ACStatusVerified
			if tc.packageB == "a" {
				first = domain.ACStatusPendingVerification
			}
			now := time.Now()
			attempts := []domain.NodeAttempt{
				{PlanNodeID: tc.packageB, StepKey: "review", StartedAt: now.Add(time.Second), GatePayloadJSON: payload(tc.second, "review evidence")},
				{PlanNodeID: "a", StepKey: "implement", StartedAt: now, GatePayloadJSON: payload(first, "implementation evidence")},
				{PlanNodeID: "b", StepKey: "review", StartedAt: now.Add(2 * time.Second), Stale: true, GatePayloadJSON: payload(domain.ACStatusFailed, "superseded")},
			}
			nodes := map[string]domain.StagePlanNode{
				"a": {NodeKey: "package-a", Spec: domain.PlanNodeSpec{Title: "Package A", RepoKey: "repo-a"}},
				"b": {NodeKey: "package-b", Spec: domain.PlanNodeSpec{Title: "Package B", RepoKey: "repo-b"}},
			}
			result := aggregateDAGACCoverage(attempts, domain.Task{}, domain.Project{}, domain.NodeActivation{}, nodes, domain.StageSOP{})
			if len(result) != 1 || result[0].Status != tc.want {
				t.Fatalf("coverage = %+v, want %s", result, tc.want)
			}
			wantPackages := 2
			if tc.packageB == "a" {
				wantPackages = 1
			}
			if len(result[0].PackageResults) != wantPackages {
				t.Fatalf("package results = %+v", result[0].PackageResults)
			}
			if wantPackages == 2 {
				for _, detail := range result[0].PackageResults {
					if detail.Evidence == "" || !strings.Contains(result[0].Evidence, detail.Evidence) || !strings.Contains(result[0].Evidence, detail.RepoKey) {
						t.Fatalf("lost package evidence: %+v", result[0])
					}
				}
			}
			receipt := domain.DeliveryReceipt{CheckerPassed: true, ACCoverage: result}
			accept, _ := receipt.CanAccept(domain.Task{}, "")
			if accept != (tc.want == domain.ACStatusVerified) || (!accept && result[0].VerifiedInVersion != 0) {
				t.Fatalf("inconsistent verification and acceptance: %+v", result[0])
			}
			if tc.packageB == "a" && result[0].Evidence != "review evidence" {
				t.Fatalf("review evidence lost: %+v", result[0])
			}
		})
	}
}

func TestEventHubClosesOverflowingSubscriberWithoutAffectingFastReader(t *testing.T) {
	hub := NewEventHub()
	slowCh, slowUnsub := hub.Subscribe("run-1")
	defer slowUnsub()
	fastCh, fastUnsub := hub.Subscribe("run-1")
	defer fastUnsub()

	const total = 80
	for seq := int64(1); seq <= total; seq++ {
		hub.Publish(domain.AttemptEvent{RunID: "run-1", Seq: seq})
		select {
		case ev, ok := <-fastCh:
			if !ok || ev.Seq != seq {
				t.Fatalf("fast subscriber got (%+v, %v), want seq=%d", ev, ok, seq)
			}
		default:
			t.Fatalf("fast subscriber missed seq=%d", seq)
		}
	}

	var drained int
	closed := false
	for !closed {
		select {
		case _, ok := <-slowCh:
			if !ok {
				closed = true
			} else {
				drained++
			}
		default:
			t.Fatalf("slow subscriber stayed open after %d events (drained %d)", total, drained)
		}
	}
	if drained != 64 {
		t.Fatalf("drained %d buffered events before close, want 64", drained)
	}
	// Unsubscribing and further publishes must remain race-free and panic-free.
	slowUnsub()
	hub.Publish(domain.AttemptEvent{RunID: "run-1", Seq: total + 1})
	if ev, ok := <-fastCh; !ok || ev.Seq != total+1 {
		t.Fatalf("fast subscriber after slow close got (%+v, %v)", ev, ok)
	}
}

// WaitForRun waits for the current execution to finish its deferred cleanup.
func (e *Engine) WaitForRun(t *testing.T, runID string, timeout time.Duration) {
	t.Helper()
	e.mu.Lock()
	done := e.activeRunDone[runID]
	e.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for run %s to finish", runID)
	}
}

func TestWorkPackageBriefPromptCompression(t *testing.T) {
	task := domain.Task{
		Title: "跨仓对账单导出", AgreementVersion: 4,
		Agreement: domain.WorkAgreement{
			Summary:      "让财务按账期导出多门店的对账明细。",
			SpecMarkdown: "# 对账需求\n" + strings.Repeat("财务选择账期与门店后导出对账明细，历史账期沿用已确认的结算口径。\n", 76),
			Decisions:    []domain.DecisionRecord{{Prompt: "按哪个时区结账", Answer: "北京时间"}},
		},
	}
	for i := 1; i <= 12; i++ {
		task.Agreement.ACs = append(task.Agreement.ACs, domain.AcceptanceCriterion{
			ID: fmt.Sprintf("AC%d", i), Text: fmt.Sprintf("验收场景 %02d 的对账金额与台账一致。", i),
			Source: "original", Confirmed: true, UpdatedInVersion: 4,
		})
	}
	nodes := []domain.PlanNodeSpec{
		{ID: "schema", Title: "冻结账单格式", RepoKey: "contracts", Objective: "确认账单契约"},
		{ID: "doc", Title: "财务操作手册", RepoKey: "docs", Objective: "补充导出说明", Needs: []string{"schema"}},
		{ID: "api", Title: "对账导出接口", RepoKey: "backend", Objective: "实现导出接口", Needs: []string{"schema"}, ACIDs: []string{"AC1", "AC2"}},
	}
	plan := "# 跨仓施工方案\n" + strings.Repeat("contracts 冻结账单列定义，backend 接入按账期聚合的分页查询，docs 同步财务操作说明与样例。\n", 185)
	for _, spec := range nodes[1:] {
		for _, kind := range []string{"implement", "review"} {
			t.Run(spec.ID+"/"+kind, func(t *testing.T) {
				node := domain.WorkflowNodeSpec{Key: kind, Name: kind, Kind: kind, PromptTemplate: "遵循账期约定。"}
				in := ExecuteNodeInput{
					PlanNodeSpec: &spec, PlanNodeKey: spec.ID, PlanNodeCount: len(nodes), PlanSummary: plan,
					ItemPayloadJSON: `{"period":"2026-11"}`, UpstreamOutputs: map[string]map[string]any{"schema": {"artifact": "ledger-v2.json"}},
					PromptOverride: "保持历史账期兼容。", ReviewDiff: "+exportLedger()",
				}
				brief, parts := buildNodePromptWithBreakdown(task, node, "", in)
				in.PlanNodeCount = 1 // Same short objective and payload, legacy full-context path.
				full, old := buildNodePromptWithBreakdown(task, node, "", in)
				total, oldTotal := utf8.RuneCountInString(brief), utf8.RuneCountInString(full)
				taskReduction := 100 * (1 - float64(parts.TaskContextChars)/float64(old.TaskContextChars))
				totalReduction := 100 * (1 - float64(total)/float64(oldTotal))
				t.Logf("task context %d -> %d (%.2f%%), total %d -> %d (%.2f%%)", old.TaskContextChars, parts.TaskContextChars, taskReduction, oldTotal, total, totalReduction)
				if taskReduction < 65 || totalReduction < 65 {
					t.Fatal("expected at least 65% reduction for both measures")
				}
				if total != parts.TaskContextChars+parts.ReviewEvidenceChars+parts.StageDisciplineChars ||
					parts.ReviewEvidenceChars != old.ReviewEvidenceChars || parts.StageDisciplineChars != old.StageDisciplineChars ||
					(kind == "review") != (parts.ReviewEvidenceChars > 0) {
					t.Fatalf("incorrect prompt breakdown: %+v, baseline %+v", parts, old)
				}
				for _, want := range []string{"## 当前工作包简报", task.Agreement.Summary, spec.Title, spec.Objective, spec.RepoKey, "前置依赖：schema", "ledger-v2.json", in.ItemPayloadJSON, "按哪个时区结账 → **北京时间**", "read_task_context(", knowledgeToolGuidance, node.PromptTemplate, in.PromptOverride} {
					if !strings.Contains(brief, want) {
						t.Errorf("brief missing %q", want)
					}
				}
				for _, section := range []string{plan, task.Agreement.SpecMarkdown} {
					if strings.Contains(brief, section) || !strings.Contains(full, section) || strings.Contains(brief, strings.Split(section, "\n")[1]) {
						t.Error("unexpected spec or plan injection")
					}
				}
				if strings.Contains(brief, "本工作包未单独绑定业务验收标准（AC）") != (spec.ID == "doc") {
					t.Error("wrong message for unassigned ACs")
				}
				for i, ac := range task.Agreement.ACs {
					want := spec.ID == "api" && i < 2
					if strings.Contains(brief, "["+ac.ID+"]") != want || strings.Contains(brief, ac.Text) != want || !strings.Contains(full, ac.Text) {
						t.Errorf("wrong AC coverage for %s", ac.ID)
					}
				}
			})
		}
	}

	for _, tc := range []struct {
		key, sop string
		count    int
	}{
		{domain.SOPKeyFinalGate, "default", 3}, {"integration", domain.SOPKeyFinalGate, 3}, {"api", "default", 1},
	} {
		spec := nodes[2]
		spec.SOPKey = tc.sop
		in := ExecuteNodeInput{PlanNodeSpec: &spec, PlanNodeKey: tc.key, PlanSummary: plan, PlanNodeCount: tc.count}
		prompt := buildNodePrompt(task, domain.WorkflowNodeSpec{Kind: "review"}, "", in)
		for _, want := range []string{plan, task.Agreement.SpecMarkdown, task.Agreement.ACs[11].Text} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("full review context missing for %s (%s)", tc.key, tc.sop)
			}
		}
	}
}

func TestWorkPackageBriefSinglePackageThresholdAndSummary(t *testing.T) {
	task := domain.Task{BusinessSymptom: "业务原始目标", Agreement: domain.WorkAgreement{
		SpecMarkdown: "\n# 任务\n\n## 目标\n" + strings.Repeat("甲", 220),
		ACs:          []domain.AcceptanceCriterion{{ID: "AC1", Text: "验收场景"}},
	}}
	node := domain.WorkflowNodeSpec{Kind: "implement"}
	spec := domain.PlanNodeSpec{Objective: strings.Repeat("乙", 20)}
	in := ExecuteNodeInput{PlanNodeCount: 1, PlanNodeSpec: &spec}
	if shouldUseWorkPackageBrief(task, node, in) {
		t.Fatal("single package requires AC ownership or dependencies when there are ACs")
	}
	spec.Needs = []string{"schema"}
	if !shouldUseWorkPackageBrief(task, node, in) {
		t.Fatal("20-rune objective with dependencies should enable brief")
	}
	spec.Needs = nil
	spec.ACIDs = []string{"AC-missing"}
	prompt := buildNodePrompt(task, node, "", in)
	if !strings.Contains(prompt, strings.Repeat("甲", 199)+"…") || strings.Contains(prompt, strings.Repeat("甲", 201)) || !strings.Contains(prompt, "[AC-missing]") {
		t.Fatal("expected clipped first non-heading spec line and explicit unmatched AC")
	}
	task.Agreement.SpecMarkdown = "# 仅标题"
	if !strings.Contains(buildNodePrompt(task, node, "", in), task.BusinessSymptom) {
		t.Fatal("missing business symptom fallback")
	}
	spec.Objective = " " + strings.Repeat("乙", 19) + " "
	if shouldUseWorkPackageBrief(task, node, in) {
		t.Fatal("19-rune objective should keep full context")
	}
}

func TestWorkPackageBriefIncludesStructuredRequirements(t *testing.T) {
	task := domain.Task{Title: "跨仓对账单导出", Agreement: domain.WorkAgreement{
		UserStories: []string{"财务按账期下载明细", "店长核对本门店金额"},
		Scope:       []string{"账期筛选", "对账单导出"},
		OutOfScope:  []string{"历史账单重算"},
	}}
	spec := domain.PlanNodeSpec{ID: "api", Objective: "实现导出接口"}
	in := ExecuteNodeInput{PlanNodeKey: spec.ID, PlanNodeSpec: &spec, PlanNodeCount: 2}
	for _, kind := range []string{"implement", "review"} {
		t.Run(kind, func(t *testing.T) {
			prompt := buildNodePrompt(task, domain.WorkflowNodeSpec{Kind: kind}, "", in)
			for _, want := range []string{
				"## 当前工作包简报", "## 用户故事",
				"- 财务按账期下载明细", "- 店长核对本门店金额",
				"## 功能边界", "- 做：账期筛选", "- 做：对账单导出", "- 不做：历史账单重算",
			} {
				if !strings.Contains(prompt, want) {
					t.Errorf("brief missing %q", want)
				}
			}
		})
	}
}

type snapshotStore struct {
	repo.Store
	attempts   []domain.NodeAttempt
	nodes      []domain.StagePlanNode
	activation domain.NodeActivation
	run        domain.Run
	events     []domain.AttemptEvent
}

func (s *snapshotStore) UpdateNodeAttempt(_ context.Context, a domain.NodeAttempt) error {
	s.attempts = append(s.attempts, a)
	return nil
}
func (s *snapshotStore) UpdateStagePlanNode(_ context.Context, n domain.StagePlanNode) error {
	s.nodes = append(s.nodes, n)
	return nil
}
func (s *snapshotStore) UpdateNodeActivation(_ context.Context, a domain.NodeActivation) error {
	s.activation = a
	return nil
}
func (s *snapshotStore) UpdateRun(_ context.Context, r domain.Run) error { s.run = r; return nil }
func (s *snapshotStore) AppendRunEvent(_ context.Context, e domain.AttemptEvent) (int64, error) {
	s.events = append(s.events, e)
	return int64(len(s.events)), nil
}

func snapshotTestRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	// A freshly committed, clean repository's expected token is its HEAD.
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return dir, strings.TrimSpace(string(head))
}
func TestReceiptSnapshotDriftIsolatedToRepository(t *testing.T) {
	t.Parallel()
	for _, driftRepo := range []string{"primary", "secondary"} {
		for _, missing := range []bool{false, true} {
			t.Run(driftRepo+map[bool]string{false: "-changed", true: "-unreadable"}[missing], func(t *testing.T) {
				primary, primaryToken := snapshotTestRepo(t)
				secondary, secondaryToken := snapshotTestRepo(t)
				dirs := map[string]string{"primary": primary, "secondary": secondary}
				tokens := map[string]string{"primary": primaryToken, "secondary": secondaryToken}
				now := time.Now()
				var attempts []domain.NodeAttempt
				var nodes []domain.StagePlanNode
				for _, key := range []string{"primary", "secondary"} {
					attempts = append(attempts, domain.NodeAttempt{ID: key, PlanNodeID: key, Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindCheck, HeadCommit: tokens[key], StartedAt: now})
					nodes = append(nodes, domain.StagePlanNode{ID: key})
				}
				if missing {
					if err := os.RemoveAll(filepath.Join(dirs[driftRepo], ".git")); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(filepath.Join(dirs[driftRepo], "changed.txt"), []byte("drift"), 0600); err != nil {
					t.Fatal(err)
				}
				store := &snapshotStore{}
				e := &Engine{store: store, hub: NewEventHub()}
				_, err := e.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, domain.Run{WorkspacePath: primary}, domain.NodeActivation{}, nodes, attempts, func(a domain.NodeAttempt) string { return dirs[a.PlanNodeID] })
				if err == nil {
					t.Fatal("drift must block publication")
				}
				if len(store.nodes) != 1 || store.nodes[0].ID != driftRepo || store.nodes[0].Status != domain.PlanNodeStatusFailed {
					t.Fatalf("nodes = %+v", store.nodes)
				}
				if len(store.attempts) != 1 || store.attempts[0].ID != driftRepo || !store.attempts[0].Stale {
					t.Fatalf("attempts = %+v", store.attempts)
				}
				if store.activation.Status != domain.NodeStatusBlocked || store.run.Status != domain.RunStatusFailed || len(store.events) != 1 {
					t.Fatalf("missing blocked run/event: %+v", store)
				}
			})
		}
	}
}
func TestReceiptSnapshotUsesLatestValidationAndPreservesToken(t *testing.T) {
	t.Parallel()
	dir, token := snapshotTestRepo(t)
	now := time.Now()
	attempts := []domain.NodeAttempt{
		{Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindAgent, HeadCommit: "old", StartedAt: now},
		{Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindReview, HeadCommit: token, StartedAt: now.Add(time.Second)},
	}
	e := &Engine{}
	snaps, err := e.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, domain.Run{WorkspacePath: dir}, domain.NodeActivation{}, nil, attempts, func(domain.NodeAttempt) string { return dir })
	if err != nil || snaps.HeadCommit != token {
		t.Fatalf("snapshots=%v err=%v", snaps, err)
	}
}

func TestReceiptSnapshotsBindOnlyParticipatingRepositories(t *testing.T) {
	t.Parallel()
	primary, primaryToken := snapshotTestRepo(t)
	secondary, secondaryToken := snapshotTestRepo(t)
	root := t.TempDir()
	run := domain.Run{WorkspacePath: root, RepoWorkspaces: map[string]domain.RepoWorkspace{
		"primary":   {WorkspacePath: primary},
		"secondary": {WorkspacePath: secondary},
	}}
	attempts := []domain.NodeAttempt{{PlanNodeID: "secondary", Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindAgent, HeadCommit: secondaryToken}}
	e := &Engine{}
	snapshots, err := e.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, run, domain.NodeActivation{}, nil, attempts, func(a domain.NodeAttempt) string { return run.RepoWorkspaces[a.PlanNodeID].WorkspacePath })
	if err != nil || len(snapshots.RepoSnapshots) != 1 || snapshots.RepoSnapshots["secondary"] != secondaryToken {
		t.Fatalf("snapshots=%v err=%v primary=%s", snapshots, err, primaryToken)
	}
}

func TestReceiptSnapshotRejectsMissingBindingAndWaiverAgreementDrift(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, dir, token, verdict string
		version                   int
	}{
		{name: "missing workspace binding", token: "verified-token", version: 2},
		{name: "non git waiver agreement changed", verdict: "waived", version: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &snapshotStore{}
			e := &Engine{store: store, hub: NewEventHub()}
			attempts := []domain.NodeAttempt{{ID: "a", PlanNodeID: "p", Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindReview, HeadCommit: tc.token, GateVerdict: tc.verdict, AgreementVersion: tc.version}}
			_, err := e.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{AgreementVersion: 2}, domain.Run{}, domain.NodeActivation{}, []domain.StagePlanNode{{ID: "p"}}, attempts, func(domain.NodeAttempt) string { return tc.dir })
			if err == nil || len(store.attempts) != 1 || !store.attempts[0].Stale {
				t.Fatalf("missing stale rejection: err=%v attempts=%+v", err, store.attempts)
			}
		})
	}
}

func TestReceiptSnapshotsMarksEveryDriftedRepository(t *testing.T) {
	t.Parallel()
	dirs, tokens := map[string]string{}, map[string]string{}
	var attempts []domain.NodeAttempt
	var nodes []domain.StagePlanNode
	for _, key := range []string{"a", "b"} {
		dirs[key], tokens[key] = snapshotTestRepo(t)
		attempts = append(attempts, domain.NodeAttempt{ID: key, PlanNodeID: key, Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindCheck, HeadCommit: tokens[key]})
		nodes = append(nodes, domain.StagePlanNode{ID: key})
		if err := os.WriteFile(filepath.Join(dirs[key], "drift"), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := &snapshotStore{}
	e := &Engine{store: store, hub: NewEventHub()}
	_, err := e.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, domain.Run{}, domain.NodeActivation{}, nodes, attempts, func(a domain.NodeAttempt) string { return dirs[a.PlanNodeID] })
	if err == nil || len(store.nodes) != 2 || len(store.attempts) != 2 || len(store.events) != 2 {
		t.Fatalf("incomplete drift invalidation: %v %+v", err, store)
	}
}

func TestReceiptSnapshotsRequireCompletedGitEvidence(t *testing.T) {
	t.Parallel()
	gitDir, _ := snapshotTestRepo(t)
	for _, tc := range []struct {
		name, dir, oldToken string
		reject              bool
	}{
		{name: "git missing completed token", dir: gitDir, reject: true},
		{name: "historically git now unavailable", dir: t.TempDir(), oldToken: "previous-git-snapshot", reject: true},
		{name: "original non git directory", dir: t.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &snapshotStore{}
			e := &Engine{store: store, hub: NewEventHub()}
			attempts := []domain.NodeAttempt{{ID: "a", PlanNodeID: "p", Status: domain.NodeStatusSucceeded, StepKind: domain.StepKindCheck}}
			snapshots, err := e.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, domain.Run{WorkspacePath: tc.dir, CurrentHeadCommit: tc.oldToken}, domain.NodeActivation{}, []domain.StagePlanNode{{ID: "p"}}, attempts, func(domain.NodeAttempt) string { return tc.dir })
			if (err != nil) != tc.reject {
				t.Fatalf("snapshots=%+v err=%v want reject=%v", snapshots, err, tc.reject)
			}
		})
	}
}

func TestReceiptPublicationAfterCommit(t *testing.T) {
	dir, _ := snapshotTestRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("tested"), 0600); err != nil {
		t.Fatal(err)
	}
	tested, err := runtime.SnapshotWorkspace(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "feature.txt"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "record tested code"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	live, err := runtime.SnapshotWorkspace(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	wd := func(domain.NodeAttempt) string { return dir }
	run := domain.Run{WorkspacePath: dir}
	now := time.Now()
	attempts := []domain.NodeAttempt{{StepKind: domain.StepKindCheck, Status: domain.NodeStatusSucceeded, HeadCommit: tested.Token, StartedAt: now}}
	engine := &Engine{store: &snapshotStore{}, hub: NewEventHub()}
	verified, err := engine.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, run, domain.NodeActivation{}, nil, attempts, wd)
	if err != nil || verified.HeadCommit != tested.Token {
		t.Fatalf("lost original evidence: %+v %v", verified, err)
	}
	// A newer ordinary review at HEAD cannot replace a build tied to the older commit.
	evidence, _ := json.Marshal(map[string]any{"checkerReport": domain.CheckerReport{CommitChecks: []domain.CommitCheck{{Step: "version build", Commit: tested.HeadCommit}}}})
	attempts[0].ArtifactsJSON = string(evidence)
	attempts = append(attempts, domain.NodeAttempt{StepKind: domain.StepKindReview, Status: domain.NodeStatusSucceeded, HeadCommit: live.Token, StartedAt: now.Add(time.Second)})
	if _, err := engine.verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, run, domain.NodeActivation{}, nil, attempts, wd); err == nil {
		t.Fatal("superseded commit-bound build accepted")
	}
}

func TestSerialPackagesUseLastCompletedSnapshot(t *testing.T) {
	t.Parallel()
	dir, token := snapshotTestRepo(t)
	now := time.Now()
	later := now.Add(time.Second)
	run := domain.Run{WorkspacePath: t.TempDir(), RepoWorkspaces: map[string]domain.RepoWorkspace{"primary": {WorkspacePath: dir}}}
	attempts := []domain.NodeAttempt{
		{PlanNodeID: "writer", StepKind: domain.StepKindAgent, Status: domain.NodeStatusSucceeded, HeadCommit: token, FinishedAt: &later},
		{PlanNodeID: "earlier", StepKind: domain.StepKindCheck, Status: domain.NodeStatusSucceeded, HeadCommit: "old", FinishedAt: &now},
	}
	snaps, err := (&Engine{}).verifyReceiptSnapshots(t.Context(), domain.Project{}, domain.Task{}, run, domain.NodeActivation{}, nil, attempts, func(domain.NodeAttempt) string { return dir })
	if err != nil || snaps.HeadCommit != token || snaps.RepoSnapshots["primary"] != token {
		t.Fatalf("snapshots=%v err=%v", snaps, err)
	}
}

func TestReviewResumePromptCarriesCurrentEvidence(t *testing.T) {
	task := domain.Task{
		Title: "权限核验", AgreementVersion: 2, BusinessSymptom: "原始业务背景",
		Agreement: domain.WorkAgreement{SpecMarkdown: "完整原始规格", ACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "完整验收原文"}}},
	}
	node := domain.WorkflowNodeSpec{Key: "review", Kind: "review", Name: "后端审查", GateTool: "submit_review_result", PromptTemplate: "首审角色全文"}
	for _, tc := range []struct {
		mode, heading string
		wantDiff      bool
	}{
		{"inter_round", "自第 1 次审查以来的轮间 Git Diff", true},
		{"same_tree", "轮间变更（代码未变化）", false},
		{"fallback_cumulative", "本次任务累计 Git Diff", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			in := ExecuteNodeInput{
				PlanNodeKey: "api", PlanSummary: "完整原始施工方案",
				PriorReviewAttemptNum: 1, PriorReviewIssues: []string{"[P1] 数组越权", "[P1] 日志泄露"},
				PriorReviewHeadCommit: "first:old", HeadCommit: "first:new",
				ReviewDiffMode: tc.mode, ReviewDeltaPaths: []string{"src/permission.go"},
				ChangedPaths: []string{"src/permission.go", "src/other.go"}, ReviewDiff: "- old_permission\n+ fixed_permission",
				CheckerReport:  &domain.CheckerReport{ProfileID: "current-check", Passed: true},
				PromptOverride: "新增人工要求",
			}
			prompt := buildReviewResumePrompt(task, node, in)
			for _, want := range []string{"api", "工作约定 v2", "[P1] 数组越权", "[P1] 日志泄露", "current-check", tc.heading, "新增人工要求", "prior_issues_check", "ac_coverage", "inter_round_regression", "submit_review_result"} {
				if !strings.Contains(prompt, want) {
					t.Fatalf("resume prompt lacks %q", want)
				}
			}
			for _, old := range []string{task.BusinessSymptom, task.Agreement.SpecMarkdown, task.Agreement.ACs[0].Text, node.PromptTemplate, in.PlanSummary} {
				if strings.Contains(prompt, old) {
					t.Fatalf("resume prompt repeated prior input %q", old)
				}
			}
			if strings.Contains(prompt, in.ReviewDiff) != tc.wantDiff {
				t.Fatalf("wrong diff content for %s", tc.mode)
			}
			// The full fresh-session prompt remains a complete recovery path.
			full := buildNodePrompt(task, node, "", in)
			if !strings.Contains(full, task.Agreement.SpecMarkdown) || !strings.Contains(full, in.PlanSummary) || !strings.Contains(full, tc.heading) {
				t.Fatal("fresh-session prompt lost frozen context or review evidence")
			}
		})
	}
}
