package workflow_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestWorkspaceMode_Local_NewWorktree_And_ExistingWorktree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	repoDir := initTempGitRepo(t)
	now := time.Now().UTC()

	// Pre-create one existing secondary worktree in this repo.
	existingWT := filepath.Join(t.TempDir(), "existing-feat")
	cmd := exec.Command("git", "worktree", "add", "-b", "feat/reuse", existingWT)
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, string(out))
	}

	// Also create an unrelated git repo to verify rejection of foreign worktrees.
	foreignRepo := initTempGitRepo(t)

	proj := domain.Project{
		ID:                "proj-ws-mode",
		Name:              "WorkspaceModePilot",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "Minimal Implement SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var lastImplWorkDir string
	execMock := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			lastImplWorkDir = req.WorkspacePath
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "marker.txt"), []byte("ok\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID: "sess-impl",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["marker.txt"]}`),
				},
			}, nil
		}
		return (&runtime.MockExecutor{}).Execute(callCtx, req)
	}}

	engine := workflow.NewEngine(store, execMock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Case 1: WorkspaceModeLocal — runs directly inside repoDir without creating any new worktree.
	resLocal, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "本地项目目录任务",
		BusinessSymptom: "直接改本地目录",
		WorkspaceMode:   domain.WorkspaceModeLocal,
	})
	if err != nil {
		t.Fatalf("CreateTaskAndRun(local): %v", err)
	}
	if resLocal.Run.WorkspaceMode != domain.WorkspaceModeLocal {
		t.Fatalf("expected WorkspaceMode=local, got %q", resLocal.Run.WorkspaceMode)
	}
	driveClarifyAndPlan(t, ctx, engine, resLocal.Run.ID, nil)
	runLocalAfter, _ := store.GetRun(ctx, resLocal.Run.ID)
	if filepath.Clean(runLocalAfter.WorkspacePath) != filepath.Clean(repoDir) {
		t.Fatalf("local mode should stay in repoDir=%q, got %q", repoDir, runLocalAfter.WorkspacePath)
	}
	if filepath.Clean(lastImplWorkDir) != filepath.Clean(repoDir) {
		t.Fatalf("expected agent WorkDir=%q, got %q", repoDir, lastImplWorkDir)
	}
	if strings.HasPrefix(runLocalAfter.WorktreeBranch, "ap/") {
		t.Fatalf("local mode must not create ap/ worktree branch, got %q", runLocalAfter.WorktreeBranch)
	}
	wtsAfterLocal, _ := runtime.ListGitWorktrees(ctx, repoDir)
	if len(wtsAfterLocal) != 2 {
		t.Fatalf("expected still 2 git worktrees after local run, got %d", len(wtsAfterLocal))
	}

	// Case 2: WorkspaceModeExistingWorktree — rejects foreign repo, accepts existingWT without spawning a nested worktree.
	if _, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "非法外部目录",
		BusinessSymptom: "应拒绝不属于本仓的目录",
		WorkspaceMode:   domain.WorkspaceModeExistingWorktree,
		WorkspacePath:   foreignRepo,
	}); err == nil {
		t.Fatalf("expected foreign repo worktree to be rejected")
	}

	resExisting, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "复用已有 worktree 任务",
		BusinessSymptom: "在已有 worktree 中开发",
		WorkspaceMode:   domain.WorkspaceModeExistingWorktree,
		WorkspacePath:   existingWT,
	})
	if err != nil {
		t.Fatalf("CreateTaskAndRun(existing_worktree): %v", err)
	}
	if resExisting.Run.WorktreeBranch != "feat/reuse" {
		t.Fatalf("expected WorktreeBranch=feat/reuse, got %q", resExisting.Run.WorktreeBranch)
	}
	driveClarifyAndPlan(t, ctx, engine, resExisting.Run.ID, nil)
	runExistingAfter, _ := store.GetRun(ctx, resExisting.Run.ID)
	if filepath.Clean(runExistingAfter.WorkspacePath) != filepath.Clean(existingWT) {
		t.Fatalf("existing_worktree should run in %q, got %q", existingWT, runExistingAfter.WorkspacePath)
	}
	if filepath.Clean(lastImplWorkDir) != filepath.Clean(existingWT) {
		t.Fatalf("expected agent WorkDir=%q, got %q", existingWT, lastImplWorkDir)
	}
	wtsAfterExisting, _ := runtime.ListGitWorktrees(ctx, repoDir)
	if len(wtsAfterExisting) != 2 {
		t.Fatalf("existing_worktree must not create a 3rd worktree, got %d", len(wtsAfterExisting))
	}

	// Case 3: Start as local, then switch to new_worktree right at plan confirm!
	resSwitch, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "方案确认时切换新建 worktree",
		BusinessSymptom: "临时需要并行",
		WorkspaceMode:   domain.WorkspaceModeLocal,
	})
	if err != nil {
		t.Fatalf("CreateTaskAndRun(switch): %v", err)
	}
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: resSwitch.Run.ID, NodeKey: "clarify", TriggeredBy: "initial"}); err != nil {
		t.Fatalf("clarify: %v", err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: resSwitch.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatalf("confirm clarify: %v", err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:         resSwitch.Run.ID,
		NodeKey:       "plan",
		WorkspaceMode: domain.WorkspaceModeNewWorktree,
		AutoAdvance:   true,
	}); err != nil {
		t.Fatalf("ConfirmStage(switch to new_worktree): %v", err)
	}
	runSwitchAfter, _ := store.GetRun(ctx, resSwitch.Run.ID)
	if runSwitchAfter.WorkspaceMode != domain.WorkspaceModeNewWorktree {
		t.Fatalf("expected WorkspaceMode=new_worktree after switch, got %q", runSwitchAfter.WorkspaceMode)
	}
	if !strings.HasPrefix(runSwitchAfter.WorktreeBranch, "ap/") {
		t.Fatalf("expected ap/ worktree branch after switch, got %q", runSwitchAfter.WorktreeBranch)
	}
	if filepath.Clean(runSwitchAfter.WorkspacePath) == filepath.Clean(repoDir) {
		t.Fatalf("new_worktree must isolate workspace outside repoDir")
	}
	wtsAfterNew, _ := runtime.ListGitWorktrees(ctx, repoDir)
	if len(wtsAfterNew) != 3 {
		t.Fatalf("expected 3 git worktrees after new_worktree run, got %d", len(wtsAfterNew))
	}
}
