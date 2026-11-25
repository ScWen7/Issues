package multica

import (
	"context"
	"fmt"

	"github.com/ScWen7/AgentPlatform/internal/adapter"
	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// CLIAdapter is an optional M1 bridge for reading Multica issues and writing back
// DeliveryReceipts. It is strictly isolated under internal/adapter and never required
// by core AgentPlatform workflows.
type CLIAdapter struct {
	BinaryPath  string
	Profile     string
	WorkspaceID string
}

var _ adapter.TrackerAdapter = (*CLIAdapter)(nil)

func (a *CLIAdapter) Name() string { return "multica_cli" }

func (a *CLIAdapter) FetchIssue(_ context.Context, keyOrURL string) (adapter.ExternalIssue, error) {
	if a.BinaryPath == "" {
		return adapter.ExternalIssue{}, fmt.Errorf("multica_cli adapter not configured (binary path empty) for %q", keyOrURL)
	}
	return adapter.ExternalIssue{}, fmt.Errorf("multica_cli FetchIssue not yet invoked in M1 slice 1")
}

func (a *CLIAdapter) PublishDeliveryReceipt(_ context.Context, ref domain.ExternalRef, _ domain.DeliveryReceipt) error {
	if a.BinaryPath == "" {
		return fmt.Errorf("multica_cli adapter not configured (binary path empty) for %s", ref.ExternalKey)
	}
	return fmt.Errorf("multica_cli PublishDeliveryReceipt not yet invoked in M1 slice 1")
}
