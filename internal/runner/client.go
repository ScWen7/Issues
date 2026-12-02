package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

type Client struct {
	Server             string
	Token              string
	Hello              HelloRequest
	AllowProxy         bool
	Workspace          LocalWorkspace
	Executor           runtime.AgentExecutor
	ProbeProvidersFunc func(context.Context) []runtime.ProviderHealth
	resultLimit        int
}

type clientSession struct {
	Client
	http        *http.Client
	roots       []string
	mu          sync.Mutex
	tasks       map[string]context.CancelFunc
	wg          sync.WaitGroup
	lastContact time.Time
	lease       time.Duration
}

func canonicalDir(path string) (string, error) {
	if path == "" {
		return "", errors.New("directory required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", dir)
	}
	return dir, nil
}

// Run registers the runner, services calls concurrently and drains local work on shutdown.
func (c Client) Run(ctx context.Context) error {
	if c.Token == "" || c.Hello.RunnerID == "" {
		return errors.New("runner token and ID required")
	}
	if c.Hello.Version == "" {
		c.Hello.Version = ProtocolVersion
	}
	if c.resultLimit <= 0 {
		c.resultLimit = 19 << 20
	}
	c.Server = strings.TrimRight(c.Server, "/")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !c.AllowProxy {
		transport.Proxy = nil
	}
	defer transport.CloseIdleConnections()
	s := &clientSession{
		Client: c, tasks: make(map[string]context.CancelFunc),
		http: &http.Client{
			Transport: transport, Timeout: 35 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	s.Hello.Repos = make(map[string]string, len(c.Hello.Repos))
	for key, path := range c.Hello.Repos {
		dir, err := canonicalDir(path)
		if err != nil {
			return fmt.Errorf("repo %q: %w", key, err)
		}
		s.Hello.Repos[key] = dir
		s.roots = append(s.roots, dir)
	}
	if c.Workspace.WorktreeRoot != "" {
		if err := os.MkdirAll(c.Workspace.WorktreeRoot, 0755); err != nil {
			return err
		}
		root, err := canonicalDir(c.Workspace.WorktreeRoot)
		if err != nil {
			return err
		}
		s.Workspace.WorktreeRoot = root
		s.roots = append(s.roots, root)
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(context.Canceled)
	for ctx.Err() == nil {
		var ack HelloResponse
		err := s.request(ctx, http.MethodPost, "/hello", s.Hello, &ack)
		if err == nil {
			if !ack.OK || ack.RunnerID != s.Hello.RunnerID || ack.MemberID == "" {
				return errors.New("invalid runner hello acknowledgement")
			}
			lease := defaultLease
			if ack.LeaseMS > 0 {
				lease = time.Duration(ack.LeaseMS) * time.Millisecond
			}
			err = s.pollLease(ctx, stop, lease)
			if errors.Is(err, ErrRunnerLost) || errors.Is(err, statusError(http.StatusConflict)) {
				continue
			}
		}
		if !retryable(err) {
			return err
		}
		waitRetry(ctx)
	}
	return context.Cause(ctx)
}

// A poll or retry wait can last only until the last confirmed contact's lease expires.
// Event and result acknowledgements can also renew it while a poll is outstanding.
func (s *clientSession) pollLease(parent context.Context, stop context.CancelCauseFunc, lease time.Duration) error {
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	s.lastContact, s.lease = time.Now(), lease
	s.mu.Unlock()
	defer func() {
		cancel()
		s.wg.Wait()
		s.mu.Lock()
		s.lease = 0
		s.mu.Unlock()
	}()
	for ctx.Err() == nil {
		s.mu.Lock()
		expires := s.lastContact.Add(lease)
		s.mu.Unlock()
		if !time.Now().Before(expires) {
			return ErrRunnerLost
		}
		pollCtx, end := context.WithDeadline(ctx, expires)
		var poll PollResponse
		err := s.request(pollCtx, http.MethodGet, "/poll?runnerId="+url.QueryEscape(s.Hello.RunnerID), nil, &poll)
		if err == nil {
			for _, call := range poll.Calls {
				s.dispatch(ctx, stop, call)
			}
		} else if errors.Is(err, ErrRunnerLost) || !retryable(err) {
			end()
			return err
		} else {
			waitRetry(pollCtx)
		}
		end()
	}
	return context.Cause(parent)
}

type statusError int

func (e statusError) Error() string {
	return fmt.Sprintf("runner HTTP %d %s", int(e), http.StatusText(int(e)))
}

func retryable(err error) bool {
	var status statusError
	if errors.As(err, &status) {
		return status >= 500 || status == http.StatusTooManyRequests
	}
	return !errors.Is(err, ErrCallReplaced) && !errors.Is(err, ErrVersionMismatch)
}

func waitRetry(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(300 * time.Millisecond):
	}
}

func (s *clientSession) request(ctx context.Context, method, path string, body, reply any) error {
	var reader io.Reader
	if data, ok := body.(json.RawMessage); ok {
		reader = bytes.NewReader(data)
	} else if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.Server+"/api/runner"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("X-Runner-ID", s.Hello.RunnerID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	switch r.StatusCode {
	case http.StatusUpgradeRequired:
		return ErrVersionMismatch
	case http.StatusGone:
		return ErrCallReplaced
	}
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		return statusError(r.StatusCode)
	}
	if reply != nil && r.StatusCode != http.StatusNoContent {
		err = json.NewDecoder(r.Body).Decode(reply)
	} else {
		_, err = io.Copy(io.Discard, r.Body)
	}
	if err == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		now := time.Now()
		if s.lease > 0 && now.Sub(s.lastContact) >= s.lease {
			return ErrRunnerLost
		}
		s.lastContact = now
	}
	return err
}

func (s *clientSession) dispatch(parent context.Context, stop context.CancelCauseFunc, call Call) {
	if call.Kind == CallCancel {
		var target cancelRequest
		if json.Unmarshal(call.Payload, &target) != nil {
			return
		}
		s.mu.Lock()
		if cancel := s.tasks[target.CallID]; cancel != nil {
			cancel()
		}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	if _, active := s.tasks[call.ID]; active {
		s.mu.Unlock()
		return
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if !call.Deadline.IsZero() {
		ctx, cancel = context.WithDeadline(parent, call.Deadline)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	s.tasks[call.ID] = cancel
	s.mu.Unlock()
	s.wg.Go(func() {
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.tasks, call.ID)
			s.mu.Unlock()
		}()
		path := "/calls/" + url.PathEscape(call.ID)
		var value any
		var err error
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if call.Kind == CallExecute {
			value, err = s.execute(ctx, cancel, path, call.Payload)
		} else if call.Kind == CallProbeProviders {
			if s.ProbeProvidersFunc != nil {
				value = s.ProbeProvidersFunc(ctx)
			} else {
				value = runtime.ProbeLocalProvidersWithOptions(ctx, runtime.AliasConfig{}, nil, true).Providers
			}
		} else {
			value, err = s.workspaceCall(ctx, call.Kind, call.Payload)
		}
		if errors.Is(err, ErrVersionMismatch) {
			stop(err)
			return
		}
		if errors.Is(err, ErrCallReplaced) {
			return
		}
		result := ResultRequest{Canceled: ctx.Err() != nil}
		raw, encodeErr := json.Marshal(value)
		result.Payload = raw
		if err = errors.Join(err, encodeErr); err != nil {
			result.Error = err.Error()
		}
		data, _ := json.Marshal(result) // Payload was encoded above.
		const tooLarge = `{"error":"runner result exceeds size limit"}`
		overLimit := len(data) > s.resultLimit
		if overLimit {
			data = []byte(tooLarge)
		}
		for {
			// A canceled execution still owes the center its partial result.
			sendCtx, end := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
			err = s.request(sendCtx, http.MethodPost, path+"/result", json.RawMessage(data), nil)
			end()
			if errors.Is(err, statusError(http.StatusRequestEntityTooLarge)) && !overLimit {
				overLimit = true
				data = []byte(tooLarge)
				continue
			}
			if errors.Is(err, ErrVersionMismatch) {
				stop(err)
			}
			if err == nil || parent.Err() != nil || !retryable(err) {
				return
			}
			waitRetry(parent)
		}
	})
}

func (s *clientSession) execute(ctx context.Context, cancel context.CancelFunc, path string, raw json.RawMessage) (runtime.ExecuteResult, error) {
	var req runtime.ExecuteRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return runtime.ExecuteResult{}, err
	}
	if s.Executor == nil {
		return runtime.ExecuteResult{}, errors.New("runner executor is not configured")
	}
	if req.NoCodeAccess {
		req.WorkspacePath = ""
	} else {
		dir, err := s.allowedDir(req.WorkspacePath)
		if err != nil {
			return runtime.ExecuteResult{}, err
		}
		req.WorkspacePath = dir
	}
	events := make(chan runtime.StreamEvent, 32)
	sent := make(chan error, 1)
	go func() {
		err := s.sendEvents(ctx, path, events)
		if err != nil {
			cancel()
		}
		sent <- err
	}()
	req.OnEvent = func(event runtime.StreamEvent) {
		select {
		case events <- event:
		case <-ctx.Done():
		}
	}
	out, err := s.Executor.Execute(ctx, req)
	close(events)
	eventErr := <-sent
	if eventErr != nil {
		return out, eventErr
	}
	return out, err
}

// One sender preserves event order. The first event is sent immediately and a busy
// stream is drained in bounded batches; the final batch completes before the result.
func (s *clientSession) sendEvents(ctx context.Context, path string, events <-chan runtime.StreamEvent) error {
	for first := range events {
		batch := []runtime.StreamEvent{first}
	drain:
		for len(batch) < 32 {
			select {
			case e, ok := <-events:
				if !ok {
					break drain
				}
				batch = append(batch, e)
			default:
				break drain
			}
		}
		if err := s.request(ctx, http.MethodPost, path+"/events", EventsRequest{Events: batch}, nil); err != nil {
			return err
		}
	}
	return nil
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func (s *clientSession) allowedDir(path string) (string, error) {
	dir, err := canonicalDir(path)
	if err != nil {
		return "", err
	}
	for _, root := range s.roots {
		if within(root, dir) {
			return dir, nil
		}
	}
	return "", fmt.Errorf("directory %q is outside runner roots", dir)
}

func (s *clientSession) workspaceCall(ctx context.Context, kind CallKind, raw json.RawMessage) (any, error) {
	if !kind.invocable() {
		return nil, fmt.Errorf("unsupported runner call %q", kind)
	}
	var req workspaceRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := req.Dir
	if kind == CallWSEnsureWorktree {
		path = req.RepoPath
	}
	dir, err := s.allowedDir(path)
	if err != nil {
		return nil, err
	}
	w := s.Workspace
	switch kind {
	case CallWSSnapshot:
		return w.Snapshot(ctx, dir)
	case CallWSCommonDir:
		return w.GitCommonDir(ctx, dir)
	case CallWSEnsureWorktree:
		if w.WorktreeRoot == "" || strings.TrimSpace(req.RunID) == "" || strings.ContainsAny(req.RunID, "/.\\") || strings.HasPrefix(strings.TrimSpace(req.BaseRef), "-") {
			return nil, errors.New("invalid worktree root, run ID or base ref")
		}
		path, branch, err := w.EnsureWorktree(ctx, dir, req.RunID, req.RepoKey, req.BaseRef)
		if err == nil {
			path, err = canonicalDir(path)
			if err == nil && !within(w.WorktreeRoot, path) {
				return nil, errors.New("worktree is outside runner worktree root")
			}
		}
		return worktreeResult{Path: path, Branch: branch}, err
	case CallWSTreeDiff:
		diff, files, err := w.TreeDiff(ctx, dir, req.FromRef, req.ToRef)
		return treeDiffResult{Diff: diff, Files: files}, err
	case CallWSCheck:
		if req.Spec == nil {
			return nil, errors.New("check spec required")
		}
		for _, cmd := range req.Spec.Commands {
			if cmd.WorkDir != "" {
				wd, err := canonicalDir(filepath.Join(dir, cmd.WorkDir))
				if err != nil || !within(dir, wd) {
					return nil, fmt.Errorf("invalid checker workDir %q", cmd.WorkDir)
				}
			}
		}
		report, diff, err := w.Check(ctx, dir, *req.Spec, req.BaseRef, req.FixRound)
		return checkResult{Report: report, Diff: diff}, err
	case CallWSRunDiff:
		for key, repo := range req.Repos {
			if repo.RepoPath != "" {
				repo.RepoPath, err = s.allowedDir(repo.RepoPath)
				if err != nil {
					return nil, err
				}
			}
			if repo.WorkspacePath != "" {
				repo.WorkspacePath, err = s.allowedDir(repo.WorkspacePath)
				if err != nil {
					return nil, err
				}
			}
			req.Repos[key] = repo
		}
		return w.RunDiff(ctx, req.PrimaryKey, dir, req.BaseRef, req.Repos), nil
	case CallWSOpen:
		return nil, w.Open(ctx, req.Tool, dir)
	}
	return nil, fmt.Errorf("unsupported workspace call %q", kind)
}
