package harness_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
)

type zipEntrySpec struct {
	name string
	data []byte
	mode os.FileMode
}

func buildTestZip(t *testing.T, entries []zipEntrySpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPreviewZIPAndLocalDirImportParity(t *testing.T) {
	ctx := context.Background()
	svc, _ := setupHarnessTestSvc(t)

	skillMD := "---\nname: API 兼容审查\ndescription: 检查接口兼容性\n---\n# 步骤\n运行 check 脚本。"
	refDoc := "参考规范正文。"
	scriptSh := "#!/bin/sh\necho ok\n"
	binPNG := []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x01, 0x02}

	zipBytes := buildTestZip(t, []zipEntrySpec{
		{name: "__MACOSX/._SKILL.md", data: []byte("noise")},
		{name: "api-compat/SKILL.md", data: []byte(skillMD), mode: 0o644},
		{name: "api-compat/references/guide.md", data: []byte(refDoc), mode: 0o644},
		{name: "api-compat/scripts/check.sh", data: []byte(scriptSh), mode: 0o755},
		{name: "api-compat/assets/icon.png", data: binPNG, mode: 0o644},
		{name: "team-rule.md", data: []byte("# 全局红线\n禁止删除字段。"), mode: 0o644},
	})

	zipItems, err := svc.PreviewZIPImport(ctx, "p1", "bundle.zip", zipBytes)
	if err != nil {
		t.Fatalf("PreviewZIPImport failed: %v", err)
	}
	if len(zipItems) != 2 {
		t.Fatalf("expected 1 skill + 1 rule from ZIP, got %+v", zipItems)
	}

	localRoot := filepath.Join(t.TempDir(), "api-compat")
	for rel, spec := range map[string]zipEntrySpec{
		"SKILL.md":            {data: []byte(skillMD), mode: 0o644},
		"references/guide.md": {data: []byte(refDoc), mode: 0o644},
		"scripts/check.sh":    {data: []byte(scriptSh), mode: 0o755},
		"assets/icon.png":     {data: binPNG, mode: 0o644},
	} {
		full := filepath.Join(localRoot, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil {
			t.Fatal(mkErr)
		}
		if wErr := os.WriteFile(full, spec.data, spec.mode); wErr != nil {
			t.Fatal(wErr)
		}
	}

	dirItems, err := svc.PreviewLocalDirImport(ctx, "p1", localRoot)
	if err != nil {
		t.Fatalf("PreviewLocalDirImport failed: %v", err)
	}
	if len(dirItems) != 1 || dirItems[0].Kind != domain.HarnessKindSkill {
		t.Fatalf("expected 1 skill from local dir, got %+v", dirItems)
	}
	if dirItems[0].SHA256 != zipItems[0].SHA256 {
		t.Fatalf("expected identical SHA-256 across ZIP and local dir: zip=%s dir=%s", zipItems[0].SHA256, dirItems[0].SHA256)
	}
	if dirItems[0].FileCount != 4 {
		t.Fatalf("expected 4 files in skill bundle, got %d", dirItems[0].FileCount)
	}

	// Verify script executable bit preserved and binary encoded as base64.
	var sawScriptExec, sawBinaryB64 bool
	for _, f := range dirItems[0].Bundle.Files {
		if f.Path == "scripts/check.sh" && f.Executable {
			sawScriptExec = true
		}
		if f.Path == "assets/icon.png" && f.IsBinary() && f.Content == "" {
			sawBinaryB64 = true
		}
	}
	if !sawScriptExec || !sawBinaryB64 {
		t.Fatalf("expected executable script (%v) and base64 binary (%v)", sawScriptExec, sawBinaryB64)
	}

	// Apply and test subsequent copy / update_draft / skip collision handling.
	created, err := svc.ApplyBundleImport(ctx, "p1", []harness.BundleImportDecision{
		{Kind: zipItems[0].Kind, Slug: zipItems[0].Slug, Name: zipItems[0].Name, Description: zipItems[0].Description, Bundle: zipItems[0].Bundle, Action: "create"},
		{Kind: zipItems[1].Kind, Slug: zipItems[1].Slug, Name: zipItems[1].Name, Description: zipItems[1].Description, Bundle: zipItems[1].Bundle, Action: "create"},
	})
	if err != nil || len(created) != 2 {
		t.Fatalf("ApplyBundleImport create failed: len=%d err=%v", len(created), err)
	}
	if created[0].PublishedVersionID != "" {
		t.Fatalf("import must write draft only without auto-publishing")
	}

	// Re-preview should flag conflicts.
	again, err := svc.PreviewLocalDirImport(ctx, "p1", localRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !again[0].Conflict || again[0].ExistingAssetID != created[0].ID {
		t.Fatalf("expected conflict referencing %s, got %+v", created[0].ID, again[0])
	}

	// Test copy & update_draft & skip.
	copied, err := svc.ApplyBundleImport(ctx, "p1", []harness.BundleImportDecision{
		{Kind: again[0].Kind, Slug: again[0].Slug, Name: again[0].Name, Bundle: again[0].Bundle, Action: "copy"},
		{Kind: again[0].Kind, Slug: again[0].Slug, Name: "Updated Skill", Bundle: again[0].Bundle, Action: "update_draft"},
		{Kind: again[0].Kind, Slug: again[0].Slug, Name: "Ignored", Bundle: again[0].Bundle, Action: "skip"},
	})
	if err != nil || len(copied) != 2 {
		t.Fatalf("expected 2 results (copy + update_draft), got %d err=%v", len(copied), err)
	}
	if copied[0].Slug != "api-compat-2" {
		t.Fatalf("expected copied slug api-compat-2, got %q", copied[0].Slug)
	}
	if copied[1].Name != "Updated Skill" || copied[1].ID != created[0].ID {
		t.Fatalf("expected update_draft to mutate %s, got %+v", created[0].ID, copied[1])
	}
}

func TestBundleImportRollsBackDraftUpdate(t *testing.T) {
	ctx := t.Context()
	svc, _ := setupHarnessTestSvc(t)
	original, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: "p1", Kind: domain.HarnessKindRule, Slug: "review", Name: "Review", Content: "original",
	})
	if err != nil {
		t.Fatal(err)
	}
	update := harness.BundleImportDecision{
		Kind: original.Kind, Slug: original.Slug, Name: "Revised", Action: "update_draft",
		Bundle: domain.HarnessBundle{Files: []domain.HarnessFile{{Path: domain.HarnessRuleEntryFile, Content: "edited"}}},
	}
	conflict := update
	conflict.Action = "create"
	assets, err := svc.ApplyBundleImport(ctx, "p1", []harness.BundleImportDecision{update, conflict})
	if !errors.Is(err, harness.ErrConflict) || len(assets) != 0 {
		t.Fatalf("expected import conflict: %+v, %v", assets, err)
	}
	detail, err := svc.GetAssetDetail(ctx, original.ID)
	if err != nil || detail.Asset.Name != original.Name || detail.Asset.DraftSHA256 != original.DraftSHA256 {
		t.Fatalf("original draft after rollback: %+v, %v", detail.Asset, err)
	}
}

func TestImportSecurityRejections(t *testing.T) {
	ctx := context.Background()
	svc, _ := setupHarnessTestSvc(t)

	// 1. Path traversal in ZIP
	badTraversal := buildTestZip(t, []zipEntrySpec{
		{name: "../evil.md", data: []byte("# Evil")},
	})
	if _, err := svc.PreviewZIPImport(ctx, "p1", "bad.zip", badTraversal); err == nil || !strings.Contains(err.Error(), "..") {
		t.Fatalf("expected traversal rejection, got %v", err)
	}

	// 2. Symlink in ZIP
	badSymZip := buildTestZip(t, []zipEntrySpec{
		{name: "my-skill/SKILL.md", data: []byte("# S")},
		{name: "my-skill/link.txt", data: []byte("/etc/passwd"), mode: os.ModeSymlink | 0o777},
	})
	if _, err := svc.PreviewZIPImport(ctx, "p1", "sym.zip", badSymZip); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("expected zip symlink rejection, got %v", err)
	}

	// 3. Symlink in Local Dir
	dirWithSym := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirWithSym, "SKILL.md"), []byte("# Ok"), 0o644)
	_ = os.Symlink("/etc/hosts", filepath.Join(dirWithSym, "hosts-link"))
	if _, err := svc.PreviewLocalDirImport(ctx, "p1", dirWithSym); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("expected local dir symlink rejection, got %v", err)
	}

	// 4. Zip bomb / cumulative byte cap exceeded (>16MB)
	var hugeBuf bytes.Buffer
	zw := zip.NewWriter(&hugeBuf)
	_ = writeZipEntry(zw, "s/SKILL.md", []byte("# Bomb"))
	// 17MB of zeros compresses to ~17KB in ZIP, triggering limit guard!
	_ = writeZipEntry(zw, "s/blob.txt", bytes.Repeat([]byte("A"), harness.MaxImportTotalBytes+1024))
	_ = zw.Close()
	if _, err := svc.PreviewZIPImport(ctx, "p1", "bomb.zip", hugeBuf.Bytes()); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected zip bomb rejection, got %v", err)
	}
}

func writeZipEntry(zw *zip.Writer, name string, data []byte) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
