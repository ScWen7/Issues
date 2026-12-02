package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

type executorFunc func(context.Context, runtime.ExecuteRequest) (runtime.ExecuteResult, error)

func (f executorFunc) Execute(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
	return f(ctx, req)
}

func testAuth(req *http.Request) (string, bool) {
	member, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	return member, ok && member != ""
}

func center(t *testing.T, options ...HubOptions) (*Hub, *httptest.Server) {
	t.Helper()
	h := NewHub(options...)
	s := httptest.NewServer(h.HTTPHandler(testAuth))
	t.Cleanup(func() { h.Close(); s.Close() })
	return h, s
}

func exchange(t *testing.T, s *httptest.Server, path, member, id string, body any) (int, []byte) {
	t.Helper()
	method := http.MethodGet
	var reader io.Reader
	if body != nil {
		method = http.MethodPost
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.URL+"/api/runner"+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if member != "" {
		req.Header.Set("Authorization", "Bearer "+member)
	}
	req.Header.Set("X-Runner-ID", id)
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

func expectHTTP(t *testing.T, s *httptest.Server, want int, path, member, id string, body any) []byte {
	t.Helper()
	got, data := exchange(t, s, path, member, id, body)
	if got != want {
		t.Fatalf("%s status %d want %d, %s", path, got, want, data)
	}
	return data
}

func register(t *testing.T, s *httptest.Server, member string, hello HelloRequest) {
	t.Helper()
	hello.Version = ProtocolVersion
	expectHTTP(t, s, 200, "/hello", member, "", hello)
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runner")
	}
	var zero T
	return zero
}

func waitOnline(t *testing.T, h *Hub, id string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range h.ListOnlineRunners() {
			if r.RunnerID == id {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("runner %s did not register", id)
}

func startClient(t *testing.T, s *httptest.Server, c Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c.Server = s.URL
	if c.Token == "" {
		c.Token = "alice"
	}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := receive(t, done); !errors.Is(err, context.Canceled) {
			t.Errorf("client stopped: %v", err)
		}
	})
}

func takeCall(t *testing.T, s *httptest.Server, id string) Call {
	t.Helper()
	var p PollResponse
	data := expectHTTP(t, s, 200, "/poll?runnerId="+id+"&wait=2s", "alice", "", nil)
	if err := json.Unmarshal(data, &p); err != nil || len(p.Calls) != 1 {
		t.Fatalf("poll %s: %v", data, err)
	}
	return p.Calls[0]
}

func TestProtocolOwnershipAndAtomicResult(t *testing.T) {
	h, s := center(t)
	hello := HelloRequest{RunnerID: "one", Version: "old"}
	expectHTTP(t, s, 401, "/hello", "", "", hello)
	expectHTTP(t, s, 426, "/hello", "alice", "", hello)
	expectHTTP(t, s, 409, "/poll?runnerId=one", "alice", "", nil)
	register(t, s, "alice", hello)
	hello.Version = ProtocolVersion
	expectHTTP(t, s, 403, "/hello", "bob", "", hello)
	expectHTTP(t, s, 403, "/poll?runnerId=one", "bob", "", nil)
	expectHTTP(t, s, 204, "/poll?runnerId=one&wait=2ms", "alice", "", nil)
	result := make(chan error, 1)
	go func() { result <- h.Invoke(t.Context(), "one", CallWSOpen, workspaceRequest{}, nil, nil) }()
	call := takeCall(t, s, "one")
	path := "/calls/" + call.ID
	expectHTTP(t, s, 403, path+"/events", "alice", "two", EventsRequest{})
	expectHTTP(t, s, 403, path+"/result", "bob", "one", ResultRequest{})
	statuses := make(chan int, 8)
	var wg sync.WaitGroup
	for range cap(statuses) {
		wg.Go(func() {
			status, _ := exchange(t, s, path+"/result", "alice", "one", ResultRequest{})
			statuses <- status
		})
	}
	wg.Wait()
	close(statuses)
	wins := 0
	for status := range statuses {
		switch status {
		case 204:
			wins++
		case 410:
		default:
			t.Fatalf("result status %d", status)
		}
	}
	if wins != 1 || receive(t, result) != nil {
		t.Fatalf("%d successful result callbacks", wins)
	}
	expectHTTP(t, s, 410, path+"/events", "alice", "one", EventsRequest{})
	expectHTTP(t, s, 410, "/calls/pre-restart/result", "alice", "one", ResultRequest{})
	if err := h.Invoke(t.Context(), "one", "unrecognized", nil, nil, nil); err == nil {
		t.Fatal("unknown call accepted")
	}
}

func TestClientVersionAndReregistration(t *testing.T) {
	first, second := NewHub(), NewHub()
	defer first.Close()
	defer second.Close()
	var restarted atomic.Bool
	var hellos, conflicts atomic.Int32
	before, after := first.HTTPHandler(testAuth), second.HTTPHandler(testAuth)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/runner/hello" {
			hellos.Add(1)
		}
		if restarted.Load() {
			if r.URL.Path == "/api/runner/poll" && len(second.ListOnlineRunners()) == 0 {
				conflicts.Add(1)
			}
			after.ServeHTTP(w, r)
		} else {
			before.ServeHTTP(w, r)
			if r.URL.Path == "/api/runner/hello" && len(first.ListOnlineRunners()) > 0 {
				restarted.Store(true)
			}
		}
	}))
	t.Cleanup(server.Close)
	c := Client{Server: server.URL, Token: "alice", Hello: HelloRequest{RunnerID: "one", Version: "old"}}
	if err := c.Run(t.Context()); !errors.Is(err, ErrVersionMismatch) {
		t.Fatal(err)
	}
	c.Hello.Version = ProtocolVersion
	startClient(t, server, c)
	waitOnline(t, second, "one")
	if hellos.Load() != 3 || conflicts.Load() != 1 {
		t.Fatalf("hello=%d conflicts=%d", hellos.Load(), conflicts.Load())
	}
}

func TestRoutingStreamAndRemoteCancellation(t *testing.T) {
	h, s := center(t, HubOptions{CancelGrace: time.Second})
	sawEvents := make(chan string, 3)
	canceled := make(chan struct{})
	local := executorFunc(func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.WorkspacePath != "" || !req.NoCodeAccess {
			return runtime.ExecuteResult{}, errors.New("expected code-free request")
		}
		req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{"message": "starting"}})
		if req.Prompt == "cancel" {
			<-ctx.Done()
			close(canceled)
			return runtime.ExecuteResult{SessionID: "partial"}, ctx.Err()
		}
		req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{"message": "finished"}})
		return runtime.ExecuteResult{SessionID: "remote"}, nil
	})
	startClient(t, s, Client{Hello: HelloRequest{RunnerID: "one", Providers: []string{"codex"}, ShareNoCode: true}, Executor: local})
	waitOnline(t, h, "one")
	router := RoutingExecutor{Hub: h}
	req := runtime.ExecuteRequest{NoCodeAccess: true, Model: domain.ModelSpec{Provider: "codex"}, PreferredMemberID: "pm", SandboxKey: "clarify", OnEvent: func(e runtime.StreamEvent) { sawEvents <- e.Payload["message"].(string) }}
	out, err := router.Execute(t.Context(), req)
	if err != nil || out.SessionID != "remote" || receive(t, sawEvents) != "starting" || receive(t, sawEvents) != "finished" {
		t.Fatal(out, err)
	}
	req.Prompt = "cancel"
	req.RunnerID = "one"
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		out, err := router.Execute(ctx, req)
		if out.SessionID != "partial" {
			err = fmt.Errorf("missing partial session: %v", err)
		}
		done <- err
	}()
	if receive(t, sawEvents) != "starting" {
		t.Fatal("missing live event")
	}
	stop()
	receive(t, canceled)
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if h.ListOnlineRunners()[0].ActiveCalls != 0 {
		t.Fatal("settled calls remain active")
	}
}

func TestLeaseLossAndBoundedCancel(t *testing.T) {
	h, s := center(t, HubOptions{LeaseTimeout: 350 * time.Millisecond, SweepInterval: 10 * time.Millisecond, CancelGrace: 30 * time.Millisecond})
	register(t, s, "alice", HelloRequest{RunnerID: "one", Providers: []string{"codex"}, ShareNoCode: true})
	if id, ok := h.PickNoCodeRunner("pm", "codex", "key"); !ok || id != "one" {
		t.Fatal(id)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Invoke(ctx, "one", CallWSOpen, workspaceRequest{}, nil, nil) }()
	call := takeCall(t, s, "one")
	cancel()
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	cancelCall := takeCall(t, s, "one")
	var target cancelRequest
	if err := json.Unmarshal(cancelCall.Payload, &target); err != nil || cancelCall.Kind != CallCancel || target.CallID != call.ID {
		t.Fatal(cancelCall)
	}
	expectHTTP(t, s, 410, "/calls/"+call.ID+"/result", "alice", "one", ResultRequest{})
	go func() { done <- h.Invoke(t.Context(), "one", CallWSOpen, workspaceRequest{}, nil, nil) }()
	abandoned := takeCall(t, s, "one")
	if err := receive(t, done); !errors.Is(err, ErrRunnerLost) {
		t.Fatal(err)
	}
	if got := h.ListOnlineRunners(); len(got) != 0 {
		t.Fatal(got)
	}
	expectHTTP(t, s, 410, "/calls/"+abandoned.ID+"/result", "alice", "one", ResultRequest{})
	register(t, s, "bob", HelloRequest{RunnerID: "replacement", Providers: []string{"codex"}, ShareNoCode: true})
	if id, ok := h.PickNoCodeRunner("pm", "codex", "key"); !ok || id != "replacement" {
		t.Fatal(id)
	}
}

func TestClientCancelsOnGoneEvent(t *testing.T) {
	h := NewHub()
	defer h.Close()
	handler := h.HTTPHandler(testAuth)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.WriteHeader(410)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	stopped := make(chan bool, 1)
	c := Client{Hello: HelloRequest{RunnerID: "one"}, Executor: executorFunc(func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeSystem})
		<-ctx.Done()
		stopped <- true
		return runtime.ExecuteResult{}, ctx.Err()
	})}
	startClient(t, server, c)
	waitOnline(t, h, "one")
	done := make(chan error, 1)
	go func() {
		_, err := h.ExecuteRemote(t.Context(), "one", runtime.ExecuteRequest{NoCodeAccess: true})
		done <- err
	}()
	receive(t, stopped)
	h.Close()
	if err := receive(t, done); !errors.Is(err, ErrRunnerLost) {
		t.Fatal(err)
	}
}

func TestSelectionAndLocalFallback(t *testing.T) {
	h, s := center(t)
	a := HelloRequest{RunnerID: "a", Providers: []string{"codex"}, Repos: map[string]string{"project:primary": "/a", "project:web": "/web"}}
	b := HelloRequest{RunnerID: "b", Providers: []string{"codex"}, ShareNoCode: true, Repos: map[string]string{"project": "/b"}}
	register(t, s, "alice", a)
	register(t, s, "bob", b)
	if id, paths, ok := h.ResolveRunnerForProject("alice", "project", []string{"primary", "web"}); !ok || id != "a" || paths["web"] != "/web" {
		t.Fatal(id, paths)
	}
	if id, paths, ok := h.ResolveRunnerForProject("bob", "project", nil); !ok || id != "b" || paths["primary"] != "/b" {
		t.Fatal(id, paths)
	}
	if _, _, ok := h.ResolveRunnerForProject("pm", "project", nil); ok {
		t.Fatal("ambiguous project mapping")
	}
	if id, _, ok := h.ResolveRunnerForProject("pm", "project", []string{"primary", "web"}); !ok || id != "a" {
		t.Fatal(id)
	}
	if _, _, ok := h.ResolveRunnerForProject("alice", "project", []string{"primary", "missing"}); ok {
		t.Fatal("incomplete mapping")
	}
	if _, _, ok := h.ResolveRunnerForProject("alice", "project", []string{"missing"}); ok {
		t.Fatal("project root substituted for a missing named repository")
	}
	if id, ok := h.PickNoCodeRunner("alice", "codex", ""); !ok || id != "a" {
		t.Fatal(id)
	}
	if id, ok := h.PickNoCodeRunner("pm", "codex", "sandbox"); !ok || id != "b" {
		t.Fatal(id)
	}
	if id, ok := h.PickNoCodeRunner("alice", "codex", "sandbox"); !ok || id != "b" {
		t.Fatalf("sticky runner changed to %q", id)
	}
	b.ShareNoCode = false
	register(t, s, "bob", b)
	if id, ok := h.PickNoCodeRunner("alice", "codex", "sandbox"); !ok || id != "a" {
		t.Fatal(id)
	}
	if _, ok := h.PickNoCodeRunner("pm", "codex", "sandbox"); ok {
		t.Fatal("borrowing a private runner")
	}
	if _, ok := h.PickNoCodeRunner("alice", "other", "sandbox"); ok {
		t.Fatal("provider mismatch")
	}
	l := executorFunc(func(context.Context, runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		return runtime.ExecuteResult{SessionID: "local"}, nil
	})
	router := RoutingExecutor{Hub: h, Local: l, PreferRemoteNoCode: true}
	out, err := router.Execute(t.Context(), runtime.ExecuteRequest{NoCodeAccess: true, Model: domain.ModelSpec{Provider: "other"}})
	if err != nil || out.SessionID != "local" {
		t.Fatal(out, err)
	}
	_, err = router.Execute(t.Context(), runtime.ExecuteRequest{RunnerID: "missing"})
	if !errors.Is(err, ErrRunnerOffline) {
		t.Fatal(err)
	}
	router.Hub = nil
	if _, err = router.Execute(t.Context(), runtime.ExecuteRequest{RunnerID: "missing"}); err == nil {
		t.Fatal("explicit runner fell back to local")
	}
}

func TestOfflineWorkspace(t *testing.T) {
	h, _ := center(t)
	w := NewRemoteWorkspace(h, "missing")
	ctx := t.Context()
	_, snap := w.Snapshot(ctx, ".")
	_, common := w.GitCommonDir(ctx, ".")
	_, _, wt := w.EnsureWorktree(ctx, ".", "run", "", "")
	_, _, tree := w.TreeDiff(ctx, ".", "HEAD", "HEAD")
	report, _, check := w.Check(ctx, ".", CheckSpec{}, "", 0)
	open := w.Open(ctx, "finder", ".")
	for _, err := range []error{snap, common, wt, tree, check, open} {
		if !errors.Is(err, ErrRunnerOffline) {
			t.Fatal(err)
		}
	}
	if diff := w.RunDiff(ctx, "", ".", "", nil); diff.IsGitRepo || diff.Reason != ErrRunnerOffline.Error() || report.Passed {
		t.Fatal(diff, report)
	}
}

func TestRemoteGitWorkspaceAndBoundaries(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	worktrees := filepath.Join(base, "worktrees")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = base
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
	}
	git("init", "-q", repo)
	git("-C", repo, "-c", "commit.gpgSign=false", "-c", "user.name=Runner", "-c", "user.email=runner@example.test", "commit", "-q", "--allow-empty", "-m", "initial")
	h, s := center(t)
	openDir := make(chan string, 1)
	startClient(t, s, Client{Hello: HelloRequest{RunnerID: "one", Repos: map[string]string{"p": repo}}, Workspace: LocalWorkspace{
		WorktreeRoot: worktrees,
		CheckFunc: func(_ context.Context, dir string, spec CheckSpec, base string, round int) (domain.CheckerReport, string, error) {
			return domain.CheckerReport{ProfileID: spec.ID, BaseRef: base, FixRound: round, Passed: true}, dir, nil
		},
		OpenFunc: func(_ context.Context, tool, dir string) error { openDir <- tool + " " + dir; return nil },
	}})
	waitOnline(t, h, "one")
	ctx := t.Context()
	w := NewRemoteWorkspace(h, "one")
	clean, err := w.Snapshot(ctx, repo)
	if err != nil || !clean.IsGitRepo || clean.Dirty {
		t.Fatal(clean, err)
	}
	if err = os.WriteFile(filepath.Join(repo, "change.txt"), []byte("local change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirty, err := w.Snapshot(ctx, repo)
	if err != nil || !dirty.Dirty || dirty.Token == clean.Token {
		t.Fatal(dirty, err)
	}
	diff, files, err := w.TreeDiff(ctx, repo, clean.Token, dirty.Token)
	if err != nil || !strings.Contains(diff, "+local change") || !slices.Equal(files, []string{"change.txt"}) {
		t.Fatal(diff, files, err)
	}
	path, branch, err := w.EnsureWorktree(ctx, repo, "job-123", "", "HEAD")
	root, _ := canonicalDir(worktrees)
	if err != nil || !within(root, path) || branch != "ap/job-123" {
		t.Fatal(path, branch, err)
	}
	again, _, err := w.EnsureWorktree(ctx, repo, "job-123", "", "HEAD")
	if err != nil || path != again {
		t.Fatal(again, err)
	}
	secondary, _, err := w.EnsureWorktree(ctx, repo, "job-123", "web", "HEAD")
	if err != nil || secondary == path {
		t.Fatal(secondary, err)
	}
	fromRepo, err := w.GitCommonDir(ctx, repo)
	fromWorktree, wtErr := w.GitCommonDir(ctx, path)
	if err != nil || wtErr != nil || fromRepo == "" || fromRepo != fromWorktree {
		t.Fatal(fromRepo, fromWorktree, err, wtErr)
	}
	other := map[string]domain.RepoWorkspace{"web": {RepoPath: repo, WorkspacePath: secondary}}
	preview := w.RunDiff(ctx, "primary", repo, clean.Token, other)
	if !preview.IsGitRepo || len(preview.Files) != 1 || len(preview.Repos) != 2 || preview.Files[0].Path != "change.txt" {
		t.Fatal(preview)
	}
	report, checkedDir, err := w.Check(ctx, repo, CheckSpec{ID: "unit"}, clean.Token, 2)
	resolved, _ := canonicalDir(repo)
	if err != nil || !report.Passed || report.FixRound != 2 || report.ProfileID != "unit" || checkedDir != resolved {
		t.Fatal(report, checkedDir, err)
	}
	if err = w.Open(ctx, "finder", path); err != nil || receive(t, openDir) != "finder "+path {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "repo-neighbor")
	if err = os.Mkdir(outside, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, "outside")
	if err = os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	_, snap := w.Snapshot(ctx, link)
	_, common := w.GitCommonDir(ctx, outside)
	_, _, ensure := w.EnsureWorktree(ctx, link, "id", "", "")
	_, _, escape := w.EnsureWorktree(ctx, repo, "../bad", "", "")
	_, _, trees := w.TreeDiff(ctx, outside, "HEAD", "HEAD")
	blocked, _, check := w.Check(ctx, repo, CheckSpec{Commands: []domain.CheckerCommand{{WorkDir: "outside"}}}, "", 0)
	open := w.Open(ctx, "finder", link)
	for _, err := range []error{snap, common, ensure, escape, trees, check, open} {
		if err == nil {
			t.Fatal("unauthorized workspace call succeeded")
		}
	}
	if blocked.Passed {
		t.Fatal("unauthorized check passed")
	}
	for _, foreign := range []domain.RepoWorkspace{{RepoPath: link, WorkspacePath: repo}, {RepoPath: repo, WorkspacePath: link}} {
		got := w.RunDiff(ctx, "primary", repo, "", map[string]domain.RepoWorkspace{"web": foreign})
		if got.IsGitRepo || !strings.Contains(got.Reason, "outside runner roots") {
			t.Fatal(got)
		}
	}
	if got := w.RunDiff(ctx, "", link, "", nil); got.IsGitRepo || got.Reason == "" {
		t.Fatal(got)
	}
}

func TestCheckSpecWireNames(t *testing.T) {
	raw, err := json.Marshal(CheckSpec{ID: "unit", Name: "Unit"})
	if err != nil || string(raw) != `{"id":"unit","name":"Unit","commands":null}` {
		t.Fatalf("check spec wire format: %s %v", raw, err)
	}
}

func TestHelloTerminatesPreviousCalls(t *testing.T) {
	h, s := center(t)
	hello := HelloRequest{RunnerID: "one"}
	register(t, s, "alice", hello)
	done := make(chan error, 2)
	invoke := func() { done <- h.Invoke(t.Context(), "one", CallWSOpen, nil, nil, nil) }
	go invoke()
	old := takeCall(t, s, "one")
	h.mu.Lock()
	queued := h.runners["one"].wake
	h.mu.Unlock()
	go invoke()
	receive(t, queued)
	register(t, s, "alice", hello)
	for range 2 {
		if err := receive(t, done); !errors.Is(err, ErrRunnerLost) {
			t.Fatal(err)
		}
	}
	expectHTTP(t, s, 410, "/calls/"+old.ID+"/result", "alice", "one", ResultRequest{})
	expectHTTP(t, s, 204, "/poll?runnerId=one&wait=0", "alice", "", nil)
}

type failedPollWriter struct{ *httptest.ResponseRecorder }

func (failedPollWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestPollWriteFailureSettlesBatch(t *testing.T) {
	h, s := center(t)
	register(t, s, "alice", HelloRequest{RunnerID: "one"})
	done := make(chan error, 2)
	for range 2 {
		h.mu.Lock()
		queued := h.runners["one"].wake
		h.mu.Unlock()
		go func() { done <- h.Invoke(t.Context(), "one", CallWSOpen, nil, nil, nil) }()
		receive(t, queued)
	}
	h.poll(failedPollWriter{httptest.NewRecorder()}, httptest.NewRequest("GET", "/poll?runnerId=one", nil), "alice")
	for range 2 {
		if err := receive(t, done); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
	}
	if n := h.ListOnlineRunners()[0].ActiveCalls; n != 0 {
		t.Fatalf("%d calls still active", n)
	}
}

func TestRunnerHonorsCallDeadline(t *testing.T) {
	h, s := center(t)
	seen := make(chan time.Time, 1)
	startClient(t, s, Client{Hello: HelloRequest{RunnerID: "one"}, Executor: executorFunc(func(ctx context.Context, _ runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		deadline, _ := ctx.Deadline()
		seen <- deadline
		<-ctx.Done()
		return runtime.ExecuteResult{}, ctx.Err()
	})})
	waitOnline(t, h, "one")
	deadline := time.Now().Add(300 * time.Millisecond)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	_, err := h.ExecuteRemote(ctx, "one", runtime.ExecuteRequest{NoCodeAccess: true})
	if !errors.Is(err, context.DeadlineExceeded) || !receive(t, seen).Equal(deadline) {
		t.Fatalf("remote deadline mismatch: %v", err)
	}
}

func TestClientDrainsExpiredLeaseBeforeReconnect(t *testing.T) {
	h := NewHub(HubOptions{LeaseTimeout: 200 * time.Millisecond, SweepInterval: 10 * time.Millisecond})
	defer h.Close()
	handler := h.HTTPHandler(testAuth)
	var offline atomic.Bool
	var hellos atomic.Int32
	reconnected := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/runner/hello" && hellos.Add(1) == 2 {
			close(reconnected)
		}
		if offline.Load() {
			<-r.Context().Done()
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	stopped, release := make(chan struct{}), make(chan struct{})
	releaseDrain := sync.OnceFunc(func() { close(release) })
	var writes atomic.Int32
	startClient(t, s, Client{Hello: HelloRequest{RunnerID: "one"}, Executor: executorFunc(func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.Prompt == "old" {
			offline.Store(true)
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					writes.Add(1)
				case <-ctx.Done():
					close(stopped)
					<-release
					return runtime.ExecuteResult{}, ctx.Err()
				}
			}
		}
		return runtime.ExecuteResult{RawOutput: "new"}, nil
	})})
	defer releaseDrain()
	waitOnline(t, h, "one")
	old := make(chan error, 1)
	go func() {
		_, err := h.ExecuteRemote(t.Context(), "one", runtime.ExecuteRequest{NoCodeAccess: true, Prompt: "old"})
		old <- err
	}()
	receive(t, stopped)
	if err := receive(t, old); !errors.Is(err, ErrRunnerLost) {
		t.Fatal(err)
	}
	n := writes.Load()
	offline.Store(false)
	if n == 0 {
		t.Fatal("old task never wrote")
	}
	select {
	case <-reconnected:
		t.Fatal("runner reconnected while previous work was still draining")
	case <-time.After(350 * time.Millisecond):
	}
	releaseDrain()
	waitOnline(t, h, "one")
	out, err := h.ExecuteRemote(t.Context(), "one", runtime.ExecuteRequest{NoCodeAccess: true})
	if err != nil || out.RawOutput != "new" || writes.Load() != n || hellos.Load() != 2 {
		t.Fatalf("work after reconnect: %+v %v", out, err)
	}
}

func TestOversizedResultSettlesCall(t *testing.T) {
	for _, serverReject := range []bool{false, true} {
		t.Run(fmt.Sprint(serverReject), func(t *testing.T) {
			h := NewHub()
			t.Cleanup(h.Close)
			handler := h.HTTPHandler(testAuth)
			var attempts atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/result") {
					n := attempts.Add(1)
					if serverReject && n == 1 {
						w.WriteHeader(413)
						return
					}
					if r.ContentLength > 100 {
						t.Error("oversized result reached the hub")
					}
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(s.Close)
			limit := 100
			want := int32(1)
			if serverReject {
				limit, want = 10000, 2
			}
			startClient(t, s, Client{Hello: HelloRequest{RunnerID: "one"}, resultLimit: limit, Executor: executorFunc(func(context.Context, runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				return runtime.ExecuteResult{RawOutput: strings.Repeat("x", 1000)}, nil
			})})
			waitOnline(t, h, "one")
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := h.ExecuteRemote(ctx, "one", runtime.ExecuteRequest{NoCodeAccess: true})
			if err == nil || !strings.Contains(err.Error(), "exceeds size limit") || attempts.Load() != want || h.ListOnlineRunners()[0].ActiveCalls != 0 {
				t.Fatalf("attempts=%d: %v", attempts.Load(), err)
			}
		})
	}
}

func TestStickyIdleExpiry(t *testing.T) {
	h, s := center(t, HubOptions{stickyTTL: time.Hour, SweepInterval: 10 * time.Millisecond})
	register(t, s, "alice", HelloRequest{RunnerID: "one", Providers: []string{"codex"}})
	for _, key := range []string{"idle", "active"} {
		if _, ok := h.PickNoCodeRunner("alice", "codex", key); !ok {
			t.Fatal("no runner")
		}
	}
	h.mu.Lock()
	for key, e := range h.sticky {
		e.lastUsed = time.Now().Add(-2 * time.Hour)
		h.sticky[key] = e
	}
	h.mu.Unlock()
	h.PickNoCodeRunner("alice", "codex", "active")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		_, idle := h.sticky["idle"]
		active := h.sticky["active"]
		h.mu.Unlock()
		if !idle && active.id == "one" && time.Since(active.lastUsed) < time.Hour {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("idle entry survived or renewed entry expired")
}
