package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type stderrRing struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newStderrRing(maxBytes int) *stderrRing {
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	return &stderrRing{max: maxBytes}
}

func (w *stderrRing) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.max {
		w.buf = append([]byte(nil), w.buf[len(w.buf)-w.max:]...)
	}
	return len(p), nil
}

func (w *stderrRing) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf)
}

func configureManagedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 10 * time.Second
}

// killProcessGroup terminates the child process and its descendants. When grace > 0,
// it sends SIGTERM first and schedules SIGKILL. Call finishProcessGroupKill after Wait.
func killProcessGroup(cmd *exec.Cmd, grace time.Duration) *time.Timer {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	pid := cmd.Process.Pid
	if grace <= 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return nil
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	return time.AfterFunc(grace, func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	})
}

func finishProcessGroupKill(cmd *exec.Cmd, killTimer *time.Timer) {
	if killTimer == nil {
		return
	}
	killTimer.Stop()
	if cmd != nil && cmd.Process != nil && cmd.Process.Pid > 0 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// The driver cancels its message sends before joining the reader. Give the CLI a
// short window to flush session state on EOF, then release even inherited pipes.
func finishRPCProcess(cmd *exec.Cmd, conn *jsonRPCConn, stdout io.Closer, grace time.Duration) {
	conn.Close()
	force := func() {
		killProcessGroup(cmd, 0)
		_ = stdout.Close()
	}
	if grace > 0 {
		timer := time.AfterFunc(grace, force)
		defer timer.Stop()
	} else {
		force()
	}
	<-conn.Done()
	_ = cmd.Wait()
}

func (opts BackendExecOptions) restricted() bool { return opts.ReadOnly || opts.NoCodeAccess }

func (opts BackendExecOptions) readOnlyTools() string {
	if opts.NoCodeAccess {
		return "ToolSearch"
	}
	return "Read,Glob,Grep,ToolSearch"
}

var builtInMCPNames = sync.OnceValue(func() map[string]bool {
	names := make(map[string]bool)
	for _, group := range [][]GateToolDefinition{BuiltInGateTools(), knowledgeMCPTools(), harnessSkillMCPTools()} {
		for _, def := range group {
			names["mcp__agentplatform-gate__"+def.Name] = true
		}
	}
	for _, tool := range copilotToolDefinitions() {
		name, _ := tool["name"].(string)
		names["mcp__agentplatform-copilot__"+name] = true
	}
	names["mcp__agentplatform-gate__read_task_context"] = true
	names["mcp__agentplatform-gate__read_rule"] = true
	return names
})

func (opts BackendExecOptions) allowsTool(name string) bool {
	if !opts.restricted() {
		return true
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if builtInMCPNames()[name] || name == "toolsearch" {
		return true
	}
	switch name {
	case "read", "read_file", "read_text_file", "glob", "grep", "ls", "list_directory", "search_file_content":
		return !opts.NoCodeAccess
	}
	return false
}

// Remove automatic approval switches from both registry defaults and alias args.
func restrictedCLIArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		key, _, inline := strings.Cut(args[i], "=")
		switch key {
		case "--allow-all-tools", "--allow-all", "--yolo", "-y", "--always-approve", "--auto-approve", "--full-auto", "--trust-all-tools", "--force", "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--dangerously-bypass-approvals-and-sandbox":
			continue
		case "--permission-mode", "--approval-mode", "--mode", "--allowedTools", "--allowed-tools":
			if !inline && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func isBlockedInheritedEnvKey(k string) bool {
	if k == "CLAUDECODE" || strings.HasPrefix(k, "CLAUDECODE_") ||
		k == "CLAUDE_CODE_ENTRYPOINT" || k == "CLAUDE_CODE_EXECPATH" ||
		k == "CLAUDE_CODE_SESSION_ID" || k == "CLAUDE_CODE_SSE_PORT" {
		return true
	}
	return strings.HasPrefix(strings.ToUpper(k), "MULTICA_")
}

// FilterPlatformSecretEnv strips control-plane credentials before starting user commands.
func FilterPlatformSecretEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, pair := range env {
		key, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(key) {
		case "AGENTPLATFORM_RUNNER_TOKEN", "AGENTPLATFORM_DATABASE_URL", "AGENTPLATFORM_TEST_DATABASE_URL",
			"AGENTPLATFORM_LLM_API_KEY", "AGENTPLATFORM_COPILOT_TOKEN", "AGENTPLATFORM_CONTEXT_TOKEN",
			"MULTICA_INSTALL_TOKEN", "MULTICA_SIGNING_SECRET":
			continue
		}
		out = append(out, pair)
	}
	return out
}

func buildSanitizedCLIEnv(extra map[string]string, binDir string, staticPairs ...string) []string {
	base := os.Environ()
	env := make([]string, 0, len(base)+len(extra)+len(staticPairs)+2)
	indexByKey := make(map[string]int, len(base))

	setKV := func(k, v string) {
		if idx, exists := indexByKey[k]; exists {
			env[idx] = k + "=" + v
			return
		}
		indexByKey[k] = len(env)
		env = append(env, k+"="+v)
	}

	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || isBlockedInheritedEnvKey(k) {
			continue
		}
		setKV(k, v)
	}
	for k, v := range extra {
		setKV(k, v)
	}
	for _, pair := range staticPairs {
		if k, v, ok := strings.Cut(pair, "="); ok {
			setKV(k, v)
		}
	}

	if hasProxyEnv(env) {
		ensureNoProxyLoopback(env, indexByKey, &env)
	}

	return FilterPlatformSecretEnv(prependDirToPATH(env, binDir))
}

func hasProxyEnv(env []string) bool {
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY":
			return true
		}
	}
	return false
}

func ensureNoProxyLoopback(entries []string, indexByKey map[string]int, out *[]string) {
	appendMissing := func(cur string) string {
		var parts []string
		seen := make(map[string]bool)
		for _, item := range strings.Split(cur, ",") {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			lower := strings.ToLower(trimmed)
			if !seen[lower] {
				seen[lower] = true
				parts = append(parts, trimmed)
			}
		}
		for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
			if !seen[host] {
				seen[host] = true
				parts = append(parts, host)
			}
		}
		return strings.Join(parts, ",")
	}

	if idx, ok := indexByKey["NO_PROXY"]; ok {
		_, val, _ := strings.Cut(entries[idx], "=")
		(*out)[idx] = "NO_PROXY=" + appendMissing(val)
	} else {
		indexByKey["NO_PROXY"] = len(*out)
		*out = append(*out, "NO_PROXY=127.0.0.1,localhost,::1")
	}
	if idx, ok := indexByKey["no_proxy"]; ok {
		_, val, _ := strings.Cut(entries[idx], "=")
		(*out)[idx] = "no_proxy=" + appendMissing(val)
	}
}

func writeTempMCPConfigFile(raw json.RawMessage, prefix string) (string, func(), error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", func() {}, nil
	}
	dir, err := os.MkdirTemp(safeTempDir(), prefix)
	if err != nil {
		return "", func() {}, fmt.Errorf("create mcp temp dir: %w", err)
	}
	cfgPath := filepath.Join(dir, "mcp-config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", func() {}, fmt.Errorf("write mcp config: %w", err)
	}
	return cfgPath, func() { _ = os.RemoveAll(dir) }, nil
}
