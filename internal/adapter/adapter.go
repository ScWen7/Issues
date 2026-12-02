package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// ExternalIssue is the normalized payload imported from any external issue tracker.
// External CLI/API schemas stay strictly inside individual adapter implementations.
type ExternalIssue struct {
	Ref         domain.ExternalRef `json:"ref"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Comments    []string           `json:"comments,omitempty"`
}

// TrackerAdapter isolates optional external ticket synchronization (e.g. Multica CLI in M1,
// GitLab/GitHub/Webhook APIs in M2/M3). Core AgentPlatform runs completely without it.
type TrackerAdapter interface {
	Name() string
	FetchIssue(ctx context.Context, keyOrURL string) (ExternalIssue, error)
	PublishDeliveryReceipt(ctx context.Context, ref domain.ExternalRef, receipt domain.DeliveryReceipt) error
}

// ExternalDoc is the normalized payload imported from an external document source (e.g. Feishu / Markdown).
type ExternalDoc struct {
	Ref     domain.ExternalRef `json:"ref"`
	Title   string             `json:"title"`
	Content string             `json:"content"`
}

// DocSourceAdapter isolates optional external PRD/document readers.
type DocSourceAdapter interface {
	Name() string
	FetchDoc(ctx context.Context, urlOrPath string) (ExternalDoc, error)
}

// DecodeTrackerResponse limits issue and comment responses before decoding them.
func DecodeTrackerResponse(body io.Reader, out any) error {
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("tracker response exceeds 8 MiB")
	}
	return json.Unmarshal(data, out)
}
