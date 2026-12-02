package markdown

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/adapter"
	"github.com/ScWen7/AgentPlatform/internal/domain"
)

const maxDocBytes = 2 << 20

type Adapter struct {
	HTTPClient  *http.Client
	AllowedRoot string // Relative file paths are resolved from this directory when set.
}

var _ adapter.DocSourceAdapter = Adapter{}

func (Adapter) Name() string { return "markdown" }

func (a Adapter) FetchDoc(ctx context.Context, urlOrPath string) (adapter.ExternalDoc, error) {
	if err := ctx.Err(); err != nil {
		return adapter.ExternalDoc{}, err
	}
	ref := domain.ExternalRef{Adapter: a.Name(), ExternalKey: urlOrPath}
	var body io.ReadCloser
	var title string
	if strings.Contains(urlOrPath, "://") {
		u, err := url.Parse(urlOrPath)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return adapter.ExternalDoc{}, fmt.Errorf("expected an HTTP or HTTPS document URL")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return adapter.ExternalDoc{}, err
		}
		client := *cmp.Or(a.HTTPClient, http.DefaultClient)
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := client.Do(req)
		if err != nil {
			return adapter.ExternalDoc{}, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return adapter.ExternalDoc{}, fmt.Errorf("fetch markdown: HTTP %d", resp.StatusCode)
		}
		body, ref.URL = resp.Body, u.String()
		title = path.Base(u.Path)
		if title == "." || title == "/" {
			title = u.Host
		}
	} else {
		if !strings.EqualFold(filepath.Ext(urlOrPath), ".md") {
			return adapter.ExternalDoc{}, fmt.Errorf("expected a .md file")
		}
		file := urlOrPath
		if a.AllowedRoot != "" {
			root, err := filepath.Abs(a.AllowedRoot)
			if err != nil {
				return adapter.ExternalDoc{}, err
			}
			root, err = filepath.EvalSymlinks(root)
			if err != nil {
				return adapter.ExternalDoc{}, err
			}
			if !filepath.IsAbs(file) {
				file = filepath.Join(root, file)
			}
			file, err = filepath.EvalSymlinks(file)
			if err != nil {
				return adapter.ExternalDoc{}, err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil || !filepath.IsLocal(rel) {
				return adapter.ExternalDoc{}, fmt.Errorf("Markdown file outside allowed root")
			}
		}
		info, err := os.Stat(file)
		if err != nil {
			return adapter.ExternalDoc{}, err
		}
		if !info.Mode().IsRegular() {
			return adapter.ExternalDoc{}, fmt.Errorf("expected a regular Markdown file")
		}
		body, err = os.Open(file)
		if err != nil {
			return adapter.ExternalDoc{}, err
		}
		title = filepath.Base(urlOrPath)
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, maxDocBytes+1))
	if err != nil {
		return adapter.ExternalDoc{}, err
	}
	if len(data) > maxDocBytes {
		return adapter.ExternalDoc{}, fmt.Errorf("Markdown document exceeds 2 MiB")
	}
	content := string(data)
	for line := range strings.SplitSeq(content, "\n") {
		if heading, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok && strings.TrimSpace(heading) != "" {
			title = strings.TrimSpace(heading)
			break
		}
	}
	return adapter.ExternalDoc{Ref: ref, Title: title, Content: content}, nil
}

// FormatDeliveryReceipt renders the same delivery evidence for issue comments and MR notes.
func FormatDeliveryReceipt(r domain.DeliveryReceipt) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### 交付回执\n\n- 验收口径版本: %d\n", r.AgreementVersion)
	if r.HeadCommit != "" {
		fmt.Fprintf(&b, "- HEAD: %s\n", r.HeadCommit)
	}
	if r.VerifiableVersion != "" {
		fmt.Fprintf(&b, "- 可验证版本: %s\n", r.VerifiableVersion)
	}
	check := "未通过"
	if r.CheckerPassed {
		check = "通过"
	}
	fmt.Fprintf(&b, "- 检查: %s\n- 变更文件 (%d): %s\n", check, len(r.ChangeScope), strings.Join(r.ChangeScope, ", "))
	fmt.Fprintf(&b, "- AC 覆盖 (%d)\n", len(r.ACCoverage))
	for _, ac := range r.ACCoverage {
		fmt.Fprintf(&b, "  - %s: %s (%s)\n", ac.ACID, ac.Text, ac.Status)
	}
	return b.String()
}
