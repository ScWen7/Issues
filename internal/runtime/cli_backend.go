package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
)

// LocalCLIBackend dispatches execution across AgentPlatform's native protocol-family
// drivers (Stream-JSON, Codex app-server, ACP v1) without external runtime dependencies.
type LocalCLIBackend struct {
	Logger *slog.Logger
}

// NewLocalCLIBackend constructs an AgentBackend powered by native local CLI protocol drivers.
func NewLocalCLIBackend(logger *slog.Logger) *LocalCLIBackend {
	if logger == nil {
		logger = slog.Default()
	}
	return &LocalCLIBackend{Logger: logger}
}

// SupportedProviders returns the executable CLI provider identifiers supported by LocalCLIBackend.
func (b *LocalCLIBackend) SupportedProviders() []string {
	return executableProviderIDs()
}

// Execute starts an isolated local CLI session using the provider's native protocol driver.
func (b *LocalCLIBackend) Execute(
	ctx context.Context,
	provider string,
	prompt string,
	opts BackendExecOptions,
) (*BackendSession, error) {
	spec, ok := lookupProviderSpec(provider)
	if !ok {
		return nil, fmt.Errorf("unsupported local CLI provider %q", provider)
	}
	if spec.family == cliFamilyProbeOnly {
		return nil, fmt.Errorf("provider %q (%s) is detected for health inspection only and does not support task execution yet", provider, spec.label)
	}

	binPath, found := resolveLocalBinary(spec.binary)
	if !found {
		return nil, fmt.Errorf("%s executable (%q) not found in PATH or standard install locations", provider, spec.binary)
	}
	binDir := filepath.Dir(binPath)

	switch spec.family {
	case cliFamilyStreamJSON:
		return executeStreamJSON(ctx, b.Logger, provider, binPath, binDir, prompt, opts)
	case cliFamilyCodex:
		return executeCodexAppServer(ctx, b.Logger, binPath, binDir, prompt, opts)
	case cliFamilyACP:
		return executeACP(ctx, b.Logger, spec, binPath, binDir, prompt, opts)
	default:
		return nil, fmt.Errorf("unsupported protocol family %q for provider %q", spec.family, provider)
	}
}
