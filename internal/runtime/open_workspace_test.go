package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorkspaceOpenCommand(t *testing.T) {
	emptyPath, cliPath := t.TempDir(), t.TempDir()
	for _, name := range []string{"code", "cursor", "x-terminal-emulator"} {
		if err := os.WriteFile(filepath.Join(cliPath, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const dir = "/work/project with spaces"
	for _, tc := range []struct {
		platform, tool, path string
		want                 []string
	}{
		{"darwin", "vscode", cliPath, []string{"code", dir}},
		{"darwin", "cursor", cliPath, []string{"cursor", dir}},
		{"darwin", "vscode", emptyPath, []string{"open", "-a", "Visual Studio Code", dir}},
		{"darwin", "cursor", emptyPath, []string{"open", "-a", "Cursor", dir}},
		{"darwin", "terminal", emptyPath, []string{"open", "-a", "Terminal", dir}},
		{"darwin", "finder", emptyPath, []string{"open", dir}},
		{"linux", "vscode", cliPath, []string{"code", dir}},
		{"linux", "cursor", cliPath, []string{"cursor", dir}},
		{"linux", "finder", emptyPath, []string{"xdg-open", dir}},
		{"linux", "terminal", cliPath, []string{"x-terminal-emulator", "--working-directory", dir}},
		{"linux", "terminal", emptyPath, []string{"xdg-open", dir}},
	} {
		t.Run(tc.platform+"/"+tc.tool+"/"+tc.want[0], func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			cmd, err := workspaceOpenCommand(t.Context(), tc.platform, tc.tool, dir)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cmd.Args, tc.want) {
				t.Fatalf("got %q, want %q", cmd.Args, tc.want)
			}
		})
	}
}

func TestOpenWorkspaceInToolRejectsInvalidRequests(t *testing.T) {
	dir := t.TempDir()
	if err := OpenWorkspaceInTool(t.Context(), "unsupported", dir); err == nil {
		t.Fatal("unknown tool accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := OpenWorkspaceInTool(ctx, "finder", dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context cancellation", err)
	}
}
