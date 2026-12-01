package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

type timeoutBackend func(context.Context, string, BackendExecOptions, chan<- BackendMessage) BackendResult

func (b timeoutBackend) Execute(ctx context.Context, _ string, prompt string, opts BackendExecOptions) (*BackendSession, error) {
	messages := make(chan BackendMessage)
	result := make(chan BackendResult, 1)
	go func() {
		res := b(ctx, prompt, opts, messages)
		close(messages)
		result <- res
		close(result)
	}()
	return &BackendSession{Messages: messages, Result: result}, nil
}

func TestAttemptIdleTimeoutIgnoresHeartbeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, messages chan<- BackendMessage) BackendResult {
			for _, frame := range []BackendMessage{{Type: "status"}, {Type: "text", Content: " "}, {Type: "thinking", Content: "\n"}} {
				time.Sleep(time.Minute)
				messages <- frame
			}
			<-ctx.Done()
			messages <- BackendMessage{Type: "text", Content: "late output"}
			return BackendResult{Status: "completed"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{})
		if !errors.Is(err, ErrAttemptIdleTimeout) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "after 0s") || !strings.Contains(err.Error(), "6m0s") {
			t.Fatalf("unexpected idle timeout: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 6*time.Minute {
			t.Fatalf("idle fired after %s", elapsed)
		}
	})
}

func TestAttemptProgressResetsIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, messages chan<- BackendMessage) BackendResult {
			for _, frame := range []BackendMessage{{Type: "text", Content: "进展"}, {Type: "thinking", Content: "思考"}, {Type: "tool-use", CallID: "a"}, {Type: "tool-result", CallID: "a"}} {
				time.Sleep(4 * time.Second)
				messages <- frame
			}
			time.Sleep(4 * time.Second)
			return BackendResult{Status: "completed"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{IdleTimeout: 5 * time.Second, ToolIdleTimeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestAttemptToolIdleTimeout(t *testing.T) {
	for _, finish := range []bool{true, false} {
		name := "restores ordinary limit"
		if finish {
			name = "completes during grace"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, messages chan<- BackendMessage) BackendResult {
					messages <- BackendMessage{Type: "tool-use", CallID: "a"}
					messages <- BackendMessage{Type: "tool-use"}
					messages <- BackendMessage{Type: "tool-result", CallID: "a"}
					time.Sleep(8 * time.Minute)
					messages <- BackendMessage{Type: "tool-result"}
					if !finish {
						<-ctx.Done()
					}
					return BackendResult{Status: "completed"}
				})
				_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{})
				if finish {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if !errors.Is(err, ErrAttemptIdleTimeout) || time.Since(start) != 14*time.Minute {
					t.Fatalf("after tool-result elapsed=%s err=%v", time.Since(start), err)
				}
			})
		})
	}
}

func TestAttemptWallTimeoutSpansGateRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var limits []time.Duration
		backend := timeoutBackend(func(ctx context.Context, _ string, opts BackendExecOptions, _ chan<- BackendMessage) BackendResult {
			limits = append(limits, opts.Timeout)
			if opts.ResumeSessionID == "" {
				time.Sleep(4 * time.Minute)
				return BackendResult{Status: "completed", SessionID: "same-session"}
			}
			<-ctx.Done()
			return BackendResult{Status: "failed", Error: "aborted"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{AttemptTimeout: 7 * time.Minute, GateTool: "submit_implement_result", MaxGateRetries: 2})
		if !errors.Is(err, ErrAttemptWallTimeout) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "7m0s") {
			t.Fatalf("wall timeout: %v", err)
		}
		if len(limits) != 2 || limits[0] != 7*time.Minute || limits[1] != 3*time.Minute {
			t.Fatalf("CLI turn limits: %v", limits)
		}
	})
}

func TestAttemptTimeoutPreservesParentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(time.Second, cancel)
		backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, _ chan<- BackendMessage) BackendResult {
			<-ctx.Done()
			return BackendResult{Status: "failed", Error: "child canceled"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(parent, ExecuteRequest{AttemptTimeout: time.Minute})
		if err != context.Canceled {
			t.Fatalf("parent cancellation: %v", err)
		}
	})
}

func TestCLITimeoutFormat(t *testing.T) {
	for _, provider := range []string{"claude", "codex", "qoder"} {
		for _, tc := range []struct {
			d    time.Duration
			want string
		}{{0, " (context deadline exceeded)"}, {5 * time.Minute, " after 5m0s"}, {10 * time.Millisecond, " after 10ms"}} {
			if got := formatCLITimeoutMessage(provider, tc.d); got != provider+" timed out"+tc.want {
				t.Errorf("%s %s: %q", provider, tc.d, got)
			}
		}
	}
}

func TestHarnessPromptBreakdownAndCatalogBytes(t *testing.T) {
	sk := HarnessSkillInput{AssetID: "index", Slug: "tools", VersionNo: 3, Name: "工具", Description: "按需", EntryBody: strings.Repeat("正文", 100)}
	const line = "- `tools`（团队 · v3）：工具 — 按需\n"
	req := ExecuteRequest{
		Prompt: "任务", PromptBreakdown: &PromptBreakdown{TaskContextChars: 2},
		Harness: &HarnessExecutionInput{Rules: []HarnessRuleInput{{Body: "规则"}}, Skills: []HarnessSkillInput{{Mode: domain.HarnessModePinned, EntryBody: "固定"}, sk}},
	}
	var prompt string
	backend := timeoutBackend(func(_ context.Context, p string, _ BackendExecOptions, _ chan<- BackendMessage) BackendResult {
		prompt = p
		return BackendResult{Status: "completed"}
	})
	var breakdown PromptBreakdown
	seen := map[string]int{}
	req.OnEvent = func(ev StreamEvent) {
		p := ev.Payload
		if p["event"] == "execution_context" {
			breakdown = p["promptBreakdown"].(PromptBreakdown)
		}
		if p["event"] == "harness_evidence" && p["assetId"] == sk.AssetID {
			seen[p["layer"].(string)] = p["bytes"].(int)
		}
	}
	_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for layer, want := range map[string]int{"selected": len(sk.EntryBody), "prepared": len(line), "delivered": len(line), "used": len(line)} {
		if seen[layer] != want {
			t.Errorf("%s bytes %d, want %d", layer, seen[layer], want)
		}
	}
	p := strings.Index(prompt, "## 平台固定技能")
	c := strings.Index(prompt, "## 平台可用技能目录")
	if p < 0 || c < p || !strings.Contains(prompt, line) || !strings.HasSuffix(prompt, req.Prompt) {
		t.Fatalf("unexpected prompt %q", prompt)
	}
	want := PromptBreakdown{RulesChars: utf8.RuneCountInString(prompt[:p]), PinnedSkillsChars: utf8.RuneCountInString(prompt[p:c]), SkillCatalogChars: utf8.RuneCountInString(strings.TrimSuffix(prompt[c:], req.Prompt)), TaskContextChars: 2, TotalChars: utf8.RuneCountInString(prompt), TotalBytes: len(prompt)}
	if breakdown != want || *req.PromptBreakdown != (PromptBreakdown{TaskContextChars: 2}) {
		t.Fatalf("got %+v, want %+v, caller %+v", breakdown, want, req.PromptBreakdown)
	}
}
