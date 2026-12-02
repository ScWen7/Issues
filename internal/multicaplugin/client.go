package multicaplugin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const hookTimestampTolerance = 5 * time.Minute

// Credentials holds the persistent mpi_ install token and whsec_ HMAC signing secret
// minted for an installed AgentPlatform plugin in Multica.
type Credentials struct {
	PluginAPIURL   string `json:"plugin_api_url"` // e.g. http://localhost:18180/v1
	MulticaAppURL  string `json:"multica_app_url"`
	WorkspaceSlug  string `json:"workspace_slug"`
	WorkspaceID    string `json:"workspace_id"`
	InstallationID string `json:"installation_id"`
	InstallToken   string `json:"install_token"`  // mpi_...
	SigningSecret  string `json:"signing_secret"` // whsec_...
}

// MulticaClient calls back into Multica's Plugin Action API using either a
// short-lived mpc_ callback token or the persistent mpi_ installation token.
type MulticaClient struct {
	mu       sync.RWMutex
	credPath string
	fallback Credentials
	creds    Credentials
	http     *http.Client
}

func NewMulticaClient(credPath string, fallback Credentials) *MulticaClient {
	c := &MulticaClient{
		credPath: credPath,
		fallback: fallback,
		creds:    fallback,
		http: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if !sameOrigin(via[0].URL, req.URL) || len(via) >= 10 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
	}
	c.Reload()
	return c
}

// Reload refreshes credentials from disk if credPath exists (so rotating token needs no restart).
func (c *MulticaClient) Reload() {
	if c.credPath == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.creds = c.fallback
	raw, err := os.ReadFile(c.credPath)
	if os.IsNotExist(err) {
		return
	}
	// A configured file supplies both secrets, including their removal on rotation.
	c.creds.InstallToken, c.creds.SigningSecret = "", ""
	var parsed Credentials
	if err != nil || json.Unmarshal(raw, &parsed) != nil {
		return
	}
	if parsed.PluginAPIURL != "" {
		c.creds.PluginAPIURL = strings.TrimRight(parsed.PluginAPIURL, "/")
	}
	if parsed.MulticaAppURL != "" {
		c.creds.MulticaAppURL = strings.TrimRight(parsed.MulticaAppURL, "/")
	}
	if parsed.WorkspaceSlug != "" {
		c.creds.WorkspaceSlug = parsed.WorkspaceSlug
	}
	if parsed.WorkspaceID != "" {
		c.creds.WorkspaceID = parsed.WorkspaceID
	}
	if parsed.InstallationID != "" {
		c.creds.InstallationID = parsed.InstallationID
	}
	c.creds.InstallToken = strings.TrimSpace(parsed.InstallToken)
	c.creds.SigningSecret = strings.TrimSpace(parsed.SigningSecret)
}

func (c *MulticaClient) Credentials() Credentials {
	c.Reload()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.creds
}

// VerifyHookSignature verifies Multica's X-Multica-Signature header using the exact
// protocol: hex-decode whsec_-stripped 32-byte key, HMAC-SHA256("<timestamp>.<rawBody>").
func VerifyHookSignature(secret, timestamp string, body []byte, presented string, now time.Time) error {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return errors.New("signing secret not configured")
	}
	if timestamp == "" || presented == "" {
		return errors.New("missing signature headers")
	}
	hexKey := strings.TrimPrefix(secret, "whsec_")
	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) != sha256.Size {
		return errors.New("invalid signing secret")
	}
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("invalid timestamp")
	}
	drift := now.Sub(time.Unix(sec, 0))
	if drift < -hookTimestampTolerance || drift > hookTimestampTolerance {
		return errors.New("timestamp outside tolerance window")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	got, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(presented), "v1="))
	if err != nil || !hmac.Equal(mac.Sum(nil), got) {
		return errors.New("signature mismatch")
	}
	return nil
}

// MulticaIssueDTO is the subset of Multica's Public API issue payload we read.
type MulticaIssueDTO struct {
	ID         string  `json:"id"`
	Identifier string  `json:"identifier"`
	Title      string  `json:"title"`
	Status     string  `json:"status"`
	Revision   int64   `json:"revision"`
	ProjectID  *string `json:"project_id"`
}

// MulticaCommentDTO is the subset of Multica's Public API comment payload we read.
type MulticaCommentDTO struct {
	ID         string    `json:"id"`
	AuthorType string    `json:"author_type"`
	AuthorID   string    `json:"author_id"`
	Content    string    `json:"content"`
	CreatedAt  time.Time `json:"created_at"`
}

func (c *MulticaClient) FetchIssue(ctx context.Context, baseURL, token, issueID string) (MulticaIssueDTO, error) {
	u, tok, err := c.resolveAuth(baseURL, token)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	body, err := c.request(ctx, http.MethodGet, u+"/issues/"+url.PathEscape(issueID), tok, nil, 1<<20)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	var out MulticaIssueDTO
	if err := json.Unmarshal(body, &out); err != nil {
		return MulticaIssueDTO{}, errors.New("invalid multica issue response")
	}
	return out, nil
}

// ListComments fetches recent comments on an issue to support auto-extracting candidate drafts.
func (c *MulticaClient) ListComments(ctx context.Context, baseURL, token, issueID string) ([]MulticaCommentDTO, error) {
	u, tok, err := c.resolveAuth(baseURL, token)
	if err != nil {
		return nil, err
	}
	body, err := c.request(ctx, http.MethodGet, u+"/issues/"+url.PathEscape(issueID)+"/comments?limit=30", tok, nil, 2<<20)
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Comments []MulticaCommentDTO `json:"comments"`
		Items    []MulticaCommentDTO `json:"items"`
	}
	if json.Unmarshal(body, &wrapped) == nil {
		if len(wrapped.Comments) > 0 {
			return wrapped.Comments, nil
		}
		if len(wrapped.Items) > 0 {
			return wrapped.Items, nil
		}
	}
	var list []MulticaCommentDTO
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, errors.New("invalid multica comments response")
	}
	return list, nil
}

// TransitionIssue advances an issue's status through Multica's authoritative transition endpoint
// (preserving workflow handoffs, agent wakeup dispatch, WS broadcast, and done hard gate).
func (c *MulticaClient) TransitionIssue(ctx context.Context, baseURL, token, issueID, status string, expectedRevision *int64, handoffNote string) (MulticaIssueDTO, error) {
	u, tok, err := c.resolveAuth(baseURL, token)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	payload := map[string]any{"status": status}
	if expectedRevision != nil && *expectedRevision > 0 {
		payload["expected_revision"] = *expectedRevision
	}
	if strings.TrimSpace(handoffNote) != "" {
		payload["handoff_note"] = strings.TrimSpace(handoffNote)
	}
	raw, _ := json.Marshal(payload)
	body, err := c.request(ctx, http.MethodPost, u+"/issues/"+url.PathEscape(issueID)+"/transition", tok, raw, 1<<20)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	var out MulticaIssueDTO
	if len(body) != 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			return MulticaIssueDTO{}, errors.New("invalid multica transition response")
		}
	}
	return out, nil
}

// PostComment posts a comment onto a Multica issue using the provided token (or persistent mpi_ token).
func (c *MulticaClient) PostComment(ctx context.Context, baseURL, token, issueID, content string) error {
	u, tok, err := c.resolveAuth(baseURL, token)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]string{"content": content})
	_, err = c.request(ctx, http.MethodPost, u+"/issues/"+url.PathEscape(issueID)+"/comments", tok, raw, 0)
	return err
}

// PutWorkspaceStorage writes a workspace-scoped key using the persistent mpi_ install token
// (required for protected ap.gate.* hard-gate keys).
func (c *MulticaClient) PutWorkspaceStorage(ctx context.Context, key string, val any) error {
	u, token, err := c.resolveAuth("", "")
	if err != nil {
		return err
	}
	encodedVal, err := json.Marshal(val)
	if err != nil {
		return errors.New("invalid multica storage value")
	}
	body, _ := json.Marshal(map[string]string{"value": string(encodedVal)})
	_, err = c.request(ctx, http.MethodPut, u+"/storage/workspace/"+url.PathEscape(key), token, body, 0)
	return err
}

// Only successful responses that callers consume are read. Upstream error bodies
// and transport URLs can contain credentials and must stay out of returned errors.
func (c *MulticaClient) request(ctx context.Context, method, endpoint, token string, payload []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("invalid multica request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("multica request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("multica %s returned HTTP %d", method, resp.StatusCode)
	}
	if limit == 0 {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("invalid or oversized multica response")
	}
	return data, nil
}

func (c *MulticaClient) resolveAuth(baseURL, token string) (string, string, error) {
	creds := c.Credentials()
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = creds.PluginAPIURL
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("invalid multica plugin API URL")
	}
	if token = strings.TrimSpace(token); token == "" {
		configured, err := url.Parse(creds.PluginAPIURL)
		if err != nil || !sameOrigin(configured, u) {
			return "", "", errors.New("multica callback origin differs from configured installation")
		}
		token = creds.InstallToken
	}
	if token == "" {
		return "", "", errors.New("multica token not configured")
	}
	return strings.TrimRight(u.String(), "/"), token, nil
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}
