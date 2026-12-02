package runtime

import (
	"context"
	"strings"
)

const httpLLMProvider = "http-llm"

func isHTTPLLM(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), httpLLMProvider)
}

// RoutingBackend selects the configured transport for each attempt.
type RoutingBackend struct {
	Local *LocalCLIBackend
	HTTP  *HTTPLLMBackend
}

func (b *RoutingBackend) Execute(ctx context.Context, provider, prompt string, opts BackendExecOptions) (*BackendSession, error) {
	if isHTTPLLM(provider) {
		return b.HTTP.Execute(ctx, provider, prompt, opts)
	}
	return b.Local.Execute(ctx, provider, prompt, opts)
}
