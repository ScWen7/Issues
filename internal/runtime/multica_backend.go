package runtime

import (
	"context"
	"fmt"
	"log/slog"

	multicaagent "github.com/multica-ai/multica/server/pkg/agent"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// MulticaAgentBackend bridges AgentPlatform's thin AgentBackend interface directly to
// multica/server/pkg/agent, gaining battle-tested support for 27+ local coding CLIs
// (codebuddy, codex, claude, qoder, cursor, opencode, antigravity, etc.) with zero host
// configuration pollution, process-group cleanup, streaming events, and ResumeSessionID.
type MulticaAgentBackend struct {
	Logger *slog.Logger
}

// NewMulticaAgentBackend constructs a backend powered by multica/server/pkg/agent.
func NewMulticaAgentBackend(logger *slog.Logger) *MulticaAgentBackend {
	if logger == nil {
		logger = slog.Default()
	}
	return &MulticaAgentBackend{Logger: logger}
}

// SupportedProviders returns the provider identifiers supported by the underlying runtime.
func (b *MulticaAgentBackend) SupportedProviders() []string {
	out := make([]string, len(multicaagent.SupportedTypes))
	copy(out, multicaagent.SupportedTypes)
	return out
}

// Execute starts an isolated local CLI session through multica/server/pkg/agent.
func (b *MulticaAgentBackend) Execute(
	ctx context.Context,
	provider string,
	prompt string,
	opts BackendExecOptions,
) (*BackendSession, error) {
	backend, err := multicaagent.New(provider, multicaagent.Config{
		Env:            opts.Env,
		Logger:         b.Logger,
		BuiltinRuntime: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create multica agent backend for %q: %w", provider, err)
	}

	sess, err := backend.Execute(ctx, prompt, multicaagent.ExecOptions{
		Cwd:             opts.Cwd,
		Model:           opts.Model,
		ResumeSessionID: opts.ResumeSessionID,
		McpConfig:       opts.McpConfig,
		ExtraArgs:       opts.ExtraArgs,
		Timeout:         opts.Timeout,
	})
	if err != nil {
		return nil, err
	}

	msgCh := make(chan BackendMessage, 64)
	resCh := make(chan BackendResult, 1)

	go func() {
		defer close(msgCh)
		for m := range sess.Messages {
			msgCh <- BackendMessage{
				Type:      string(m.Type),
				Content:   m.Content,
				Tool:      m.Tool,
				CallID:    m.CallID,
				Input:     m.Input,
				Output:    m.Output,
				Status:    m.Status,
				SessionID: m.SessionID,
			}
		}
		r := <-sess.Result
		var usage map[string]domain.TokenUsage
		if len(r.Usage) > 0 {
			usage = make(map[string]domain.TokenUsage, len(r.Usage))
			for model, u := range r.Usage {
				usage[model] = domain.TokenUsage{
					InputTokens:      u.InputTokens,
					OutputTokens:     u.OutputTokens,
					CacheReadTokens:  u.CacheReadTokens,
					CacheWriteTokens: u.CacheWriteTokens,
					CostUSDTicks:     u.CostUSDTicks,
				}
			}
		}
		resCh <- BackendResult{
			Status:     r.Status,
			Output:     r.Output,
			Error:      r.Error,
			DurationMs: r.DurationMs,
			SessionID:  r.SessionID,
			Usage:      usage,
		}
		close(resCh)
	}()

	return &BackendSession{
		Messages: msgCh,
		Result:   resCh,
	}, nil
}
