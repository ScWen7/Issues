package github

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/adapter"
	"github.com/ScWen7/AgentPlatform/internal/adapter/markdown"
	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// BaseURL is the REST API root, e.g. https://github.example/api/v3 for GitHub Enterprise.
type Adapter struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

var _ adapter.TrackerAdapter = Adapter{}

func (Adapter) Name() string { return "github" }

var issueKey = regexp.MustCompile("^([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)#([1-9][0-9]*)$")

func (a Adapter) parseIssue(input string) (project, number string, err error) {
	key := strings.TrimSpace(input)
	if strings.Contains(key, "://") {
		u, err := url.Parse(key)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", "", fmt.Errorf("invalid GitHub issue URL")
		}
		root, err := url.Parse(cmp.Or(a.BaseURL, "https://api.github.com"))
		if err != nil {
			return "", "", err
		}
		if !strings.EqualFold(u.Host, strings.TrimPrefix(root.Host, "api.")) && !strings.EqualFold(u.Host, root.Host) {
			return "", "", fmt.Errorf("issue URL belongs to another GitHub instance")
		}
		prefix := strings.TrimSuffix(strings.TrimRight(root.Path, "/"), "/api/v3")
		location, ok := strings.CutPrefix(u.Path, prefix+"/")
		parts := strings.Split(strings.TrimRight(location, "/"), "/")
		if !ok || len(parts) != 4 || parts[2] != "issues" {
			return "", "", fmt.Errorf("expected a GitHub issue URL ending in /owner/repo/issues/number")
		}
		key = parts[0] + "/" + parts[1] + "#" + parts[3]
	}
	match := issueKey.FindStringSubmatch(key)
	if match == nil || match[2] == "." || match[2] == ".." {
		return "", "", fmt.Errorf("expected GitHub owner/repo#number or issue URL")
	}
	return match[1] + "/" + match[2], match[3], nil
}

func (a Adapter) endpoint(project, number string) string {
	return strings.TrimRight(cmp.Or(a.BaseURL, "https://api.github.com"), "/") + "/repos/" + project + "/issues/" + number
}

func (a Adapter) FetchIssue(ctx context.Context, keyOrURL string) (adapter.ExternalIssue, error) {
	project, number, err := a.parseIssue(keyOrURL)
	if err != nil {
		return adapter.ExternalIssue{}, err
	}
	endpoint := a.endpoint(project, number)
	var issue struct {
		ID          int64
		Title, Body string
		HTMLURL     string `json:"html_url"`
	}
	if err := a.request(ctx, http.MethodGet, endpoint, "", &issue); err != nil {
		return adapter.ExternalIssue{}, err
	}
	var comments []struct{ Body string }
	if err := a.request(ctx, http.MethodGet, endpoint+"/comments?per_page=10", "", &comments); err != nil {
		return adapter.ExternalIssue{}, err
	}
	ref := domain.ExternalRef{Adapter: a.Name(), ExternalKey: project + "#" + number, URL: issue.HTMLURL}
	if issue.ID != 0 {
		ref.ExternalID = strconv.FormatInt(issue.ID, 10)
	}
	result := adapter.ExternalIssue{Ref: ref, Title: issue.Title, Description: issue.Body}
	for _, c := range comments[:min(10, len(comments))] {
		result.Comments = append(result.Comments, c.Body)
	}
	return result, nil
}

func (a Adapter) PublishDeliveryReceipt(ctx context.Context, ref domain.ExternalRef, receipt domain.DeliveryReceipt) error {
	if ref.Adapter != "" && ref.Adapter != a.Name() {
		return fmt.Errorf("expected a GitHub reference")
	}
	project, number, err := a.parseIssue(cmp.Or(ref.URL, ref.ExternalKey))
	if err != nil {
		return err
	}
	return a.request(ctx, http.MethodPost, a.endpoint(project, number)+"/comments", markdown.FormatDeliveryReceipt(receipt), nil)
}

func (a Adapter) request(ctx context.Context, method, endpoint, comment string, out any) error {
	var body io.Reader
	if method == http.MethodPost {
		data, err := json.Marshal(map[string]string{"body": comment})
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	client := *cmp.Or(a.HTTPClient, http.DefaultClient)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github %s: HTTP %d", method, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return adapter.DecodeTrackerResponse(resp.Body, out)
}
