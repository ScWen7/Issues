package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func seedMultiRepoProject(t *testing.T, ctx context.Context, store *postgres.Store, backendDir, frontendDir string) domain.Project {
	t.Helper()
	now := time.Now().UTC()
	id := strings.ReplaceAll("proj-mr-"+t.Name(), "/", "_")
	proj := domain.Project{
		ID:       id,
		Name:     "MultiRepoProj",
		RepoPath: backendDir,
		Repos: []domain.ProjectRepo{
			{Name: "backend", Path: backendDir, Primary: true},
			{Name: "frontend", Path: frontendDir, Primary: false},
		},
		DefaultWorkflowID:    domain.TemplateIDStandardDelivery,
		DefaultModelAlias:    "implementer",
		ImplementMaxParallel: 2,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	sops := []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
			Name: "后端实现模板", WhenToUse: "Go 后端仓库改动", TargetRepo: "backend",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "review", Name: "后端自审", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
			Name: "前端实现模板", WhenToUse: "React 前端仓库改动", TargetRepo: "frontend",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range sops {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return proj
}

func TestCrossRepoParallelAndSameRepoSerialMutex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	backendDir := initTempGitRepo(t)
	frontendDir := initTempGitRepo(t)

	beOrigSnap, err := runtime.SnapshotWorkspace(ctx, backendDir)
	if err != nil || !beOrigSnap.IsGitRepo {
		t.Fatalf("snapshot backend orig: %+v err=%v", beOrigSnap, err)
	}
	feOrigSnap, err := runtime.SnapshotWorkspace(ctx, frontendDir)
	if err != nil || !feOrigSnap.IsGitRepo {
		t.Fatalf("snapshot frontend orig: %+v err=%v", feOrigSnap, err)
	}

	proj := seedMultiRepoProject(t, ctx, store, backendDir, frontendDir)

	be1Entered := make(chan struct{})
	fe1Entered := make(chan struct{})
	var be1Once, fe1Once sync.Once
	var backendActive atomic.Int32
	var frontendActive atomic.Int32
	var reviewMu sync.Mutex
	reviewCount := 0

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				switch {
				case strings.Contains(req.Prompt, "（`be1`）"):
					if cur := backendActive.Add(1); cur != 1 {
						return runtime.ExecuteResult{}, fmt.Errorf("expected backend mutual exclusion (active=1), got %d during be1", cur)
					}
					defer func() {
						if cur := backendActive.Add(-1); cur != 0 {
							t.Errorf("expected backend active=0 on be1 exit, got %d", cur)
						}
					}()
					be1Once.Do(func() { close(be1Entered) })
					select {
					case <-fe1Entered:
					case <-time.After(5 * time.Second):
						return runtime.ExecuteResult{}, fmt.Errorf("be1 timed out waiting for fe1 to start concurrently")
					}
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "be1.txt"), []byte("be1\n"), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					time.Sleep(25 * time.Millisecond)
					payload, _ := json.Marshal(map[string]any{
						"verdict":            "pass",
						"summary":            "be1 完成",
						"verifiable_version": "api-v1",
						"experience_entry":   "请先登录",
						"changed_files":      []string{"be1.txt"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-be1",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil

				case strings.Contains(req.Prompt, "（`fe1`）"):
					if cur := frontendActive.Add(1); cur != 1 {
						return runtime.ExecuteResult{}, fmt.Errorf("expected frontend active=1 during fe1, got %d", cur)
					}
					defer func() {
						if cur := frontendActive.Add(-1); cur != 0 {
							t.Errorf("expected frontend active=0 on fe1 exit, got %d", cur)
						}
					}()
					fe1Once.Do(func() { close(fe1Entered) })
					select {
					case <-be1Entered:
					case <-time.After(5 * time.Second):
						return runtime.ExecuteResult{}, fmt.Errorf("fe1 timed out waiting for be1 to start concurrently")
					}
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "fe1.tsx"), []byte("export const fe1 = 1;\n"), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					payload, _ := json.Marshal(map[string]any{
						"verdict":            "pass",
						"summary":            "fe1 完成",
						"verifiable_version": "ui-v3",
						"experience_entry":   "https://preview.example.com/ui",
						"changed_files":      []string{"fe1.tsx"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-fe1",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil

				case strings.Contains(req.Prompt, "（`be2`）"):
					if cur := backendActive.Add(1); cur != 1 {
						return runtime.ExecuteResult{}, fmt.Errorf("expected same-repo serial mutex (active=1) during be2, got %d", cur)
					}
					defer func() {
						if cur := backendActive.Add(-1); cur != 0 {
							t.Errorf("expected backend active=0 on be2 exit, got %d", cur)
						}
					}()
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "be2.txt"), []byte("be2\n"), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					time.Sleep(25 * time.Millisecond)
					payload, _ := json.Marshal(map[string]any{
						"verdict":            "pass",
						"summary":            "be2 完成",
						"verifiable_version": "api-v1",
						"experience_entry":   "https://preview.example.com/api",
						"changed_files":      []string{"be2.txt"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-be2",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				}
			}
			if req.GateTool == "submit_review_result" {
				reviewMu.Lock()
				reviewCount++
				reviewMu.Unlock()
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "双仓并发审查通过",
					"ac_coverage": []domain.ACVerificationItem{
						{ACID: "AC-1", Text: "功能完整可用", Status: domain.ACStatusVerified, Evidence: "双仓变更已验证"},
					},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-rev",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "跨仓库真并发与同仓串行互斥测试",
		BusinessSymptom: "backend & frontend concurrent implement",
	})
	if err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version:     1,
		MaxParallel: 2,
		Summary:     "跨仓并发（be1/fe1 并行），同仓互斥（be2 等 be1）",
		Nodes: []domain.PlanNodeSpec{
			{ID: "be1", Title: "后端包1", SOPKey: "backend", RepoKey: "backend", Objective: "实现 be1"},
			{ID: "fe1", Title: "前端包1", SOPKey: "frontend", RepoKey: "frontend", Objective: "实现 fe1"},
			{ID: "be2", Title: "后端包2", SOPKey: "backend", RepoKey: "backend", Objective: "实现 be2"},
		},
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	run, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected run status ready_for_accept, got %s", run.Status)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Secondary repo worktree must be isolated as a sibling directory, never nested inside primary worktree, and original repos untouched.
	shortID := run.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	feWS, ok := run.RepoWorkspaces["frontend"]
	if !ok {
		t.Fatalf("expected frontend entry in run.RepoWorkspaces, got %+v", run.RepoWorkspaces)
	}
	wantFEPath := filepath.Join(engine.WorktreeRoot, shortID+"-frontend")
	wantFEBranch := "ap/" + shortID + "-frontend"
	if feWS.WorkspacePath != wantFEPath || feWS.Branch != wantFEBranch {
		t.Fatalf("unexpected secondary worktree: got path=%q branch=%q, want path=%q branch=%q", feWS.WorkspacePath, feWS.Branch, wantFEPath, wantFEBranch)
	}
	if strings.HasPrefix(feWS.WorkspacePath, run.WorkspacePath+string(filepath.Separator)) {
		t.Fatalf("secondary worktree %q must not be nested inside primary %q", feWS.WorkspacePath, run.WorkspacePath)
	}

	beOrigAfter, _ := runtime.SnapshotWorkspace(ctx, backendDir)
	feOrigAfter, _ := runtime.SnapshotWorkspace(ctx, frontendDir)
	if beOrigAfter.Dirty || beOrigAfter.Token != beOrigSnap.Token || feOrigAfter.Dirty || feOrigAfter.Token != feOrigSnap.Token {
		t.Fatalf("expected source repos clean & unchanged; be=%+v fe=%+v", beOrigAfter, feOrigAfter)
	}

	// 2. Multi-repo ComputeMultiRepoRunDiff must list both repos and all edited files.
	diff := runtime.ComputeMultiRepoRunDiff(ctx, "backend", run.WorkspacePath, run.BaseCommit, run.RepoWorkspaces)
	if len(diff.Repos) != 2 {
		t.Fatalf("expected 2 repos in multi-repo diff, got %+v", diff.Repos)
	}
	if diff.Repos[0].RepoKey != "backend" || diff.Repos[1].RepoKey != "frontend" {
		t.Fatalf("expected deterministic repo order [backend, frontend], got [%s, %s]", diff.Repos[0].RepoKey, diff.Repos[1].RepoKey)
	}
	bePaths := map[string]bool{}
	for _, f := range diff.Repos[0].Files {
		bePaths[f.Path] = true
	}
	fePaths := map[string]bool{}
	for _, f := range diff.Repos[1].Files {
		fePaths[f.Path] = true
	}
	if !bePaths["be1.txt"] || !bePaths["be2.txt"] || !fePaths["fe1.tsx"] {
		t.Fatalf("missing expected diff files: backend=%v frontend=%v", bePaths, fePaths)
	}

	// 3. Receipt captures per-repo snapshots & InspectWorkspaceState verifies no drift before edits.
	if len(receipts) == 0 {
		t.Fatalf("expected delivery receipt published")
	}
	receipt := receipts[0]
	wantScope := []string{"backend:be1.txt", "backend:be2.txt", "frontend:fe1.tsx"}
	if !slices.Equal(receipt.ChangeScope, wantScope) {
		t.Fatalf("receipt scope = %v, want %v", receipt.ChangeScope, wantScope)
	}
	for _, version := range []string{"api-v1", "ui-v3"} {
		if strings.Count(receipt.VerifiableVersion, version) != 1 {
			t.Fatalf("missing or duplicate version %s in %s", version, receipt.VerifiableVersion)
		}
	}
	if receipt.ExperienceEntry != "https://preview.example.com/ui" ||
		!strings.Contains(receipt.ReviewSummary, "请先登录") ||
		!strings.Contains(receipt.ReviewSummary, "https://preview.example.com/api") {
		t.Fatalf("unexpected experience entries: %q, %q", receipt.ExperienceEntry, receipt.ReviewSummary)
	}
	if receipt.RepoSnapshots["backend"] == "" || receipt.RepoSnapshots["frontend"] == "" {
		t.Fatalf("expected RepoSnapshots for backend & frontend, got %+v", receipt.RepoSnapshots)
	}
	wsState := engine.InspectWorkspaceState(ctx, run, receipts)
	if !wsState.MatchesLatestReceipt || len(wsState.RepoStates) != 2 {
		t.Fatalf("expected clean workspace state with 2 repoStates, got %+v", wsState)
	}

	// An unavailable workspace must not borrow a matching token from the primary.
	missingWorkspace := run
	missingWorkspace.RepoWorkspaces = map[string]domain.RepoWorkspace{"backend": run.RepoWorkspaces["backend"], "frontend": {}}
	missingState := engine.InspectWorkspaceState(ctx, missingWorkspace, receipts)
	if missingState.MatchesLatestReceipt || !strings.Contains(missingState.DriftReason, "frontend") || missingState.RepoStates[1].MatchesLatestReceipt {
		t.Fatalf("expected unreadable frontend evidence to block acceptance in the UI: %+v", missingState)
	}
	delete(missingWorkspace.RepoWorkspaces, "frontend")
	missingState = engine.InspectWorkspaceState(ctx, missingWorkspace, receipts)
	if missingState.MatchesLatestReceipt || !strings.Contains(missingState.DriftReason, "frontend") {
		t.Fatalf("receipt repository missing from run: %+v", missingState)
	}

	// 4. Editing a file in the secondary repo worktree triggers drift detection and ErrStaleReceipt on acceptance.
	if err := os.WriteFile(filepath.Join(feWS.WorkspacePath, "drift.txt"), []byte("unverified edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	driftedState := engine.InspectWorkspaceState(ctx, run, receipts)
	if driftedState.MatchesLatestReceipt || !strings.Contains(driftedState.DriftReason, "frontend") {
		t.Fatalf("expected secondary repo drift detected mentioning frontend, got %+v", driftedState)
	}
	_, accErr := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipt.ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
		DecidedBy:         "tester",
	})
	if !errors.Is(accErr, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt when accepting after secondary repo drift, got %v", accErr)
	}
}

func TestParallelRunCancellationCleansUpInFlightNodes(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	backendDir := initTempGitRepo(t)
	frontendDir := initTempGitRepo(t)
	proj := seedMultiRepoProject(t, ctx, store, backendDir, frontendDir)

	var entered atomic.Int32
	bothStarted := make(chan struct{})
	var bothOnce sync.Once

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				if entered.Add(1) == 2 {
					bothOnce.Do(func() { close(bothStarted) })
				}
				<-ctx.Done()
				return runtime.ExecuteResult{}, ctx.Err()
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { engine.StopAllRuns(5 * time.Second) })

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "并行执行取消清理测试",
		BusinessSymptom: "cancel both running cross-repo workers",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:       created.Run.ID,
		NodeKey:     "clarify",
		AddACs:      []domain.AcceptanceCriterion{{ID: "AC-1", Text: "支持安全取消", Confirmed: true}},
		AutoAdvance: true,
	}); err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version:     1,
		MaxParallel: 2,
		Nodes: []domain.PlanNodeSpec{
			{ID: "be1", Title: "后端阻塞", SOPKey: "backend", RepoKey: "backend", Objective: "be1"},
			{ID: "fe1", Title: "前端阻塞", SOPKey: "frontend", RepoKey: "frontend", Objective: "fe1"},
		},
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:         created.Run.ID,
		NodeKey:       "plan",
		ExecutionPlan: plan,
		Async:         true,
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-bothStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for both parallel workers to enter execution")
	}

	if !engine.StopRun(created.Run.ID) {
		t.Fatal("expected StopRun to signal active cancel func")
	}

	engine.WaitForRun(t, created.Run.ID, 5*time.Second)
	runAfter, err := store.GetRun(ctx, created.Run.ID)
	if err != nil || (runAfter.Status != domain.RunStatusCancelled && runAfter.Status != domain.RunStatusFailed) {
		t.Fatalf("run status after cancellation = %s, err = %v", runAfter.Status, err)
	}
	acts, err := store.ListNodeActivations(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if a.StageKey != domain.StageImplement {
			continue
		}
		pns, err := store.ListStagePlanNodes(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, pn := range pns {
			if pn.Status == domain.PlanNodeStatusRunning {
				t.Fatalf("plan node %s still stuck in running after cancellation cleanup", pn.NodeKey)
			}
		}
	}
	atts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, att := range atts {
		if att.Status == domain.NodeStatusRunning {
			t.Fatalf("attempt %s still stuck in running after cancellation cleanup", att.ID)
		}
	}
}

func initSubGitRepo(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
	}
	runGit("init", "--template=")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("-c", "user.name=Test Bot", "-c", "user.email=test@example.com", "commit", "-m", "chore: initial "+name)
	return dir
}

func TestMultiRepoParentRootWorkspaceLazyAllocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	// Simulate ReportHub layout: non-git workspace root containing multiple git sub-repositories.
	parentDir := t.TempDir()
	apiDir := initSubGitRepo(t, parentDir, "api")
	webDir := initSubGitRepo(t, parentDir, "web")

	now := time.Now().UTC()
	proj := domain.Project{
		ID:       "proj-parent-root",
		Name:     "ParentRootMultiRepo",
		RepoPath: parentDir,
		Repos: []domain.ProjectRepo{
			{Name: "api", Path: apiDir, Role: "后端 API", Primary: true},
			{Name: "web", Path: webDir, Role: "前端 Web", Primary: false},
		},
		DefaultWorkflowID:    domain.TemplateIDStandardDelivery,
		DefaultModelAlias:    "implementer",
		ImplementMaxParallel: 2,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
		Name: "前端实现模板", WhenToUse: "仅改 web 仓", TargetRepo: "web",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		},
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "web-only.tsx"), []byte("export const webOnly = true;\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "仅修改 web 仓完成",
					"changed_files": []string{"web-only.tsx"},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-web-only",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Creating a task with WorkspacePath="" on a multi-repo project binds to parentDir (cross-repo root).
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "多仓父目录按需分配 Worktree 测试",
		BusinessSymptom: "plan sees parentDir; implement allocates worktree only for web",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Run.WorkspacePath != parentDir {
		t.Fatalf("expected run WorkspacePath=%q (parent root), got %q", parentDir, created.Run.WorkspacePath)
	}

	plan := &domain.ExecutionPlan{
		Version: 1,
		Summary: "本次需求仅涉及 web 仓",
		Nodes: []domain.PlanNodeSpec{
			{ID: "web-task", Title: "前端页面开发", SOPKey: "frontend", RepoKey: "web", Objective: "新增 web-only.tsx"},
		},
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	run, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected run status ready_for_accept, got %s", run.Status)
	}

	// Only "web" should have a worktree allocated; "api" must NOT be eagerly provisioned.
	if len(run.RepoWorkspaces) != 1 {
		t.Fatalf("expected exactly 1 lazy RepoWorkspace (web only), got %+v", run.RepoWorkspaces)
	}
	webWS, ok := run.RepoWorkspaces["web"]
	if !ok {
		t.Fatalf("expected web entry in run.RepoWorkspaces, got %+v", run.RepoWorkspaces)
	}
	if _, hasAPI := run.RepoWorkspaces["api"]; hasAPI {
		t.Fatalf("expected api not to be eagerly provisioned, got %+v", run.RepoWorkspaces)
	}
	shortID := run.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	wantWebPath := filepath.Join(engine.WorktreeRoot, shortID+"-web")
	if webWS.WorkspacePath != wantWebPath {
		t.Fatalf("expected web worktree %q, got %q", wantWebPath, webWS.WorkspacePath)
	}
	if _, statErr := os.Stat(filepath.Join(engine.WorktreeRoot, shortID)); statErr == nil {
		t.Fatalf("unexpected primary/root worktree created for non-targeted repo")
	}

	// Multi-repo diff must treat this as a valid git diff for "web" without non-git root noise.
	diff := runtime.ComputeMultiRepoRunDiff(ctx, "api", run.WorkspacePath, run.BaseCommit, run.RepoWorkspaces)
	if !diff.IsGitRepo || diff.Reason != "" {
		t.Fatalf("expected IsGitRepo=true and empty Reason, got %+v", diff)
	}
	if len(diff.Repos) != 1 || diff.Repos[0].RepoKey != "web" {
		t.Fatalf("expected 1 repo [web] in diff.Repos, got %+v", diff.Repos)
	}
	if len(diff.Files) != 1 || diff.Files[0].Path != "web-only.tsx" {
		t.Fatalf("expected web-only.tsx in diff.Files, got %+v", diff.Files)
	}

	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) == 0 {
		t.Fatalf("expected receipt published, err=%v receipts=%+v", err, receipts)
	}
	wsState := engine.InspectWorkspaceState(ctx, run, receipts)
	if !wsState.IsGitRepo || !wsState.MatchesLatestReceipt || len(wsState.RepoStates) != 1 || wsState.RepoStates[0].RepoKey != "web" {
		t.Fatalf("expected clean workspace state with 1 web RepoState, got %+v", wsState)
	}

	// Modifying web's worktree after receipt must trigger drift detection & ErrStaleReceipt.
	if err := os.WriteFile(filepath.Join(webWS.WorkspacePath, "web-drift.txt"), []byte("unverified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	drifted := engine.InspectWorkspaceState(ctx, run, receipts)
	if drifted.MatchesLatestReceipt || !strings.Contains(drifted.DriftReason, "web") {
		t.Fatalf("expected web drift detected, got %+v", drifted)
	}
	_, accErr := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
		DecidedBy:         "tester",
	})
	if !errors.Is(accErr, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt after web worktree drift, got %v", accErr)
	}
}

func TestDecideAcceptanceRequiresAllRecordedWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	primary, secondary := initTempGitRepo(t), initTempGitRepo(t)
	proj := seedMultiRepoProject(t, ctx, store, primary, secondary)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	snapshots := make(map[string]string)
	for key, dir := range map[string]string{"backend": primary, "frontend": secondary} {
		snap, err := runtime.SnapshotWorkspace(ctx, dir)
		if err != nil || snap.Token == "" {
			t.Fatalf("snapshot for %s: %v", key, err)
		}
		snapshots[key] = snap.Token
	}
	for _, scenario := range []string{"unbound-secondary", "unreadable-secondary", "unreadable-primary", "matching"} {
		t.Run(scenario, func(t *testing.T) {
			created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: scenario, BusinessSymptom: scenario})
			if err != nil {
				t.Fatal(err)
			}
			run := created.Run
			flow := run.EffectiveFlow()
			flow.DistillAfterAccept = false
			run.FlowSnapshot = &flow
			run.CurrentHeadCommit = snapshots["backend"]
			run.WorkspacePath = primary
			run.RepoWorkspaces = map[string]domain.RepoWorkspace{
				"backend":  {WorkspacePath: primary, HeadCommit: snapshots["backend"]},
				"frontend": {WorkspacePath: secondary, HeadCommit: snapshots["frontend"]},
			}
			switch scenario {
			case "unbound-secondary":
				delete(run.RepoWorkspaces, "frontend")
			case "unreadable-secondary":
				run.RepoWorkspaces["frontend"] = domain.RepoWorkspace{WorkspacePath: t.TempDir(), HeadCommit: snapshots["frontend"]}
			case "unreadable-primary":
				run.WorkspacePath = t.TempDir()
			}
			if err := store.UpdateRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			rc := domain.DeliveryReceipt{ID: scenario, TaskID: created.Task.ID, RunID: run.ID, HeadCommit: snapshots["backend"], RepoSnapshots: snapshots, CheckerPassed: true, AgreementVersion: created.Task.AgreementVersion}
			if err := store.CreateDeliveryReceipt(ctx, rc); err != nil {
				t.Fatal(err)
			}
			_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: rc.TaskID, DeliveryReceiptID: rc.ID, Outcome: domain.AcceptanceOutcomeAccepted})
			if scenario == "matching" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, workflow.ErrStaleReceipt) || !strings.Contains(err.Error(), "无法读取") {
				t.Fatalf("expected unreadable workspace to block acceptance, got %v", err)
			}
			stale, err := store.GetDeliveryReceipt(ctx, rc.ID)
			if err != nil || !stale.Stale || (strings.HasSuffix(scenario, "secondary") && !strings.Contains(stale.StaleReason, "frontend")) {
				t.Fatalf("incorrect persisted stale reason %q, err=%v", stale.StaleReason, err)
			}
		})
	}
}
