package gitlab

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

// BaseURL is the instance root, including its installation subpath if any.
type Adapter struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

var _ adapter.TrackerAdapter = Adapter{}

func (Adapter) Name() string { return "gitlab" }

var resourceKey = regexp.MustCompile("^([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+)([#!])([1-9][0-9]*)$")

// resource resolves both issue (#) and merge request (!) references. The canonical
// key preserves the distinction even when both resources have the same IID.
func (a Adapter) resource(input string) (endpoint, key string, err error) {
	base := strings.TrimRight(cmp.Or(a.BaseURL, "https://gitlab.com"), "/")
	key = strings.TrimSpace(input)
	if strings.Contains(key, "://") {
		u, err := url.Parse(key)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", "", fmt.Errorf("invalid GitLab issue or merge request URL")
		}
		root, err := url.Parse(base)
		if err != nil {
			return "", "", err
		}
		location, ok := strings.CutPrefix(u.Path, strings.TrimRight(root.Path, "/")+"/")
		if !ok || !strings.EqualFold(u.Host, root.Host) {
			return "", "", fmt.Errorf("URL belongs to another GitLab instance")
		}
		parts := strings.Split(strings.Trim(location, "/"), "/")
		n := len(parts)
		if n < 4 {
			return "", "", fmt.Errorf("expected a GitLab issue or merge request URL")
		}
		separator := "#"
		switch parts[n-2] {
		case "issues":
		case "merge_requests":
			separator = "!"
		default:
			return "", "", fmt.Errorf("expected issues or merge_requests in GitLab URL")
		}
		project := strings.TrimSuffix(strings.Join(parts[:n-2], "/"), "/-")
		key = project + separator + parts[n-1]
	}
	match := resourceKey.FindStringSubmatch(key)
	if match == nil {
		return "", "", fmt.Errorf("expected GitLab group/project#issue, group/project!mr or URL")
	}
	for segment := range strings.SplitSeq(match[1], "/") {
		if segment == "." || segment == ".." {
			return "", "", fmt.Errorf("invalid GitLab project path")
		}
	}
	kind := "issues"
	if match[2] == "!" {
		kind = "merge_requests"
	}
	return base + "/api/v4/projects/" + url.PathEscape(match[1]) + "/" + kind + "/" + match[3], key, nil
}

func (a Adapter) FetchIssue(ctx context.Context, keyOrURL string) (adapter.ExternalIssue, error) {
	endpoint, key, err := a.resource(keyOrURL)
	if err != nil {
		return adapter.ExternalIssue{}, err
	}
	var item struct {
		ID                 int64
		Title, Description string
		WebURL             string `json:"web_url"`
	}
	if err := a.request(ctx, http.MethodGet, endpoint, "", &item); err != nil {
		return adapter.ExternalIssue{}, err
	}
	var notes []struct{ Body string }
	if err := a.request(ctx, http.MethodGet, endpoint+"/notes?per_page=10&order_by=created_at&sort=asc", "", &notes); err != nil {
		return adapter.ExternalIssue{}, err
	}
	ref := domain.ExternalRef{Adapter: a.Name(), ExternalKey: key, URL: item.WebURL}
	if item.ID != 0 {
		ref.ExternalID = strconv.FormatInt(item.ID, 10)
	}
	result := adapter.ExternalIssue{Ref: ref, Title: item.Title, Description: item.Description}
	for _, note := range notes[:min(10, len(notes))] {
		result.Comments = append(result.Comments, note.Body)
	}
	return result, nil
}

func (a Adapter) PublishDeliveryReceipt(ctx context.Context, ref domain.ExternalRef, receipt domain.DeliveryReceipt) error {
	if ref.Adapter != "" && ref.Adapter != a.Name() {
		return fmt.Errorf("expected a GitLab reference")
	}
	endpoint, _, err := a.resource(cmp.Or(ref.URL, ref.ExternalKey))
	if err != nil {
		return err
	}
	return a.request(ctx, http.MethodPost, endpoint+"/notes", markdown.FormatDeliveryReceipt(receipt), nil)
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
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.Token != "" {
		req.Header.Set("PRIVATE-TOKEN", a.Token)
	}
	client := *cmp.Or(a.HTTPClient, http.DefaultClient)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gitlab %s: HTTP %d", method, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return adapter.DecodeTrackerResponse(resp.Body, out)
}
