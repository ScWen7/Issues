package webhook

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/adapter"
	"github.com/ScWen7/AgentPlatform/internal/domain"
)

type Adapter struct {
	EndpointURL string
	Secret      string
	HTTPClient  *http.Client
}

var _ adapter.TrackerAdapter = Adapter{}

func (Adapter) Name() string { return "webhook" }

func (Adapter) FetchIssue(context.Context, string) (adapter.ExternalIssue, error) {
	return adapter.ExternalIssue{}, errors.New("webhook 仅支持回执推送")
}

func (a Adapter) PublishDeliveryReceipt(ctx context.Context, ref domain.ExternalRef, receipt domain.DeliveryReceipt) error {
	if a.Secret == "" {
		return errors.New("webhook signing secret is required")
	}
	data, err := json.Marshal(struct {
		Ref     domain.ExternalRef     `json:"ref"`
		Receipt domain.DeliveryReceipt `json:"receipt"`
		SentAt  time.Time              `json:"sentAt"`
	}{ref, receipt, time.Now().UTC()})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.EndpointURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(a.Secret))
	mac.Write(data)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AgentPlatform-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	client := *cmp.Or(a.HTTPClient, http.DefaultClient)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("publish webhook: HTTP %d", resp.StatusCode)
	}
	return nil
}
