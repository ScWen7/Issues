package markdown

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalDocument(t *testing.T) {
	a := Adapter{}
	path := filepath.Join(t.TempDir(), "notes.md")
	const content = "## 引言\n\n# 交接记录\r\n# 第二个标题\n"
	for _, tc := range []struct{ body, title string }{{content, "交接记录"}, {strings.Repeat("a", maxDocBytes), "notes.md"}} {
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		doc, err := a.FetchDoc(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if doc.Ref.Adapter != a.Name() || doc.Ref.ExternalKey != path || doc.Title != tc.title || doc.Content != tc.body {
			t.Errorf("title %q, %d bytes", doc.Title, len(doc.Content))
		}
	}
	dir := filepath.Join(t.TempDir(), "directory.md")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", maxDocBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{path, dir, "missing.md", "file.txt", "ftp://host/page.md"} {
		if _, err := a.FetchDoc(t.Context(), input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestHTTPDocument(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/guide":
			fmt.Fprint(w, "some text")
		case "/large":
			fmt.Fprint(w, strings.Repeat("x", maxDocBytes+1))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer s.Close()
	a := Adapter{HTTPClient: s.Client()}
	url := s.URL + "/guide?format=md"
	doc, err := a.FetchDoc(t.Context(), url)
	if err != nil || doc.Title != "guide" || doc.Ref.URL != url || doc.Content != "some text" {
		t.Fatalf("doc %+v: %v", doc, err)
	}
	for path, want := range map[string]string{"/large": "2 MiB", "/denied": "403"} {
		if _, err := a.FetchDoc(t.Context(), s.URL+path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestDocumentRejectsRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect target was contacted")
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	if _, err := (Adapter{HTTPClient: source.Client()}).FetchDoc(t.Context(), source.URL); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect: %v", err)
	}
}

func TestAllowedRoot(t *testing.T) {
	base := t.TempDir()
	root, outside := filepath.Join(base, "docs"), filepath.Join(base, "docs-other.md")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(root, "inside.md"), outside} {
		if err := os.WriteFile(file, []byte("# fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.md")); err != nil {
		t.Fatal(err)
	}
	a := Adapter{AllowedRoot: alias}
	if doc, err := a.FetchDoc(t.Context(), "inside.md"); err != nil || doc.Title != "fixture" {
		t.Fatal(doc, err)
	}
	for _, path := range []string{"../docs-other.md", outside, "escape.md"} {
		if _, err := a.FetchDoc(t.Context(), path); err == nil || !strings.Contains(err.Error(), "outside allowed root") {
			t.Fatalf("accepted outside file %q: %v", path, err)
		}
	}
}
