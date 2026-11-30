package multicaplugin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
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
	creds    Credentials
	http     *http.Client
}

func NewMulticaClient(credPath string, fallback Credentials) *MulticaClient {
	c := &MulticaClient{
		credPath: credPath,
		creds:    fallback,
		http:     &http.Client{Timeout: 15 * time.Second},
	}
	c.Reload()
	return c
}

// Reload refreshes credentials from disk if credPath exists (so rotating token needs no restart).
func (c *MulticaClient) Reload() {
	if c.credPath == "" {
		return
	}
	raw, err := os.ReadFile(c.credPath)
	if err != nil {
		return
	}
	var parsed Credentials
	if json.Unmarshal(raw, &parsed) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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
	if parsed.InstallToken != "" {
		c.creds.InstallToken = strings.TrimSpace(parsed.InstallToken)
	}
	if parsed.SigningSecret != "" {
		c.creds.SigningSecret = strings.TrimSpace(parsed.SigningSecret)
	}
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
	if err != nil {
		return fmt.Errorf("invalid signing secret hex: %w", err)
	}
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("invalid timestamp")
	}
	drift := now.Sub(time.Unix(sec, 0))
	if drift < 0 {
		drift = -drift
	}
	if drift > hookTimestampTolerance {
		return errors.New("timestamp outside tolerance window")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	got := strings.TrimPrefix(strings.TrimSpace(presented), "v1=")
	if subtle.ConstantTimeCompare([]byte(expected), []byte(got)) != 1 {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"/issues/"+url.PathEscape(issueID), nil)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return MulticaIssueDTO{}, fmt.Errorf("multica GET issue %s returned %d: %s", issueID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out MulticaIssueDTO
	if err := json.Unmarshal(body, &out); err != nil {
		return MulticaIssueDTO{}, err
	}
	return out, nil
}

// ListComments fetches recent comments on an issue to support auto-extracting candidate drafts.
func (c *MulticaClient) ListComments(ctx context.Context, baseURL, token, issueID string) ([]MulticaCommentDTO, error) {
	u, tok, err := c.resolveAuth(baseURL, token)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"/issues/"+url.PathEscape(issueID)+"/comments?limit=30", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("multica GET comments %s returned %d: %s", issueID, resp.StatusCode, strings.TrimSpace(string(body)))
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
		return nil, err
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u+"/issues/"+url.PathEscape(issueID)+"/transition", bytes.NewReader(raw))
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return MulticaIssueDTO{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return MulticaIssueDTO{}, fmt.Errorf("multica transition issue %s -> %s returned %d: %s", issueID, status, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out MulticaIssueDTO
	_ = json.Unmarshal(body, &out)
	return out, nil
}

// PostComment posts a comment onto a Multica issue using the provided token (or persistent mpi_ token).
func (c *MulticaClient) PostComment(ctx context.Context, baseURL, token, issueID, content string) error {
	u, tok, err := c.resolveAuth(baseURL, token)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]string{"content": content})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u+"/issues/"+url.PathEscape(issueID)+"/comments", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return fmt.Errorf("multica POST comment returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// PutWorkspaceStorage writes a workspace-scoped key using the persistent mpi_ install token
// (required for protected ap.gate.* hard-gate keys).
func (c *MulticaClient) PutWorkspaceStorage(ctx context.Context, key string, val any) error {
	creds := c.Credentials()
	if creds.PluginAPIURL == "" || creds.InstallToken == "" {
		return errors.New("multica persistent install token not configured")
	}
	encodedVal, err := json.Marshal(val)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"value": string(encodedVal)})
	endpoint := strings.TrimRight(creds.PluginAPIURL, "/") + "/storage/workspace/" + url.PathEscape(key)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+creds.InstallToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return fmt.Errorf("multica PUT storage %s returned %d: %s", key, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (c *MulticaClient) resolveAuth(baseURL, token string) (string, string, error) {
	creds := c.Credentials()
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		u = strings.TrimRight(creds.PluginAPIURL, "/")
	}
	tok := strings.TrimSpace(token)
	if tok == "" {
		tok = creds.InstallToken
	}
	if u == "" || tok == "" {
		return "", "", errors.New("multica plugin api url or token not configured")
	}
	return u, tok, nil
}
