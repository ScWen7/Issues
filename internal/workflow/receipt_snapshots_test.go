package workflow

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
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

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
