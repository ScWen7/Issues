package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// RunRunnerCommand is the same-binary entry point for member-hosted runners.
func RunRunnerCommand(args []string) error {
	c, err := parseRunnerArgs(args)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	health := runtime.ProbeLocalProvidersWithOptions(ctx, runtime.AliasConfig{}, nil, false)
	return serveRunner(ctx, c, health.Providers)
}

func serveRunner(ctx context.Context, c runner.Client, providers []runtime.ProviderHealth) error {
	c.Hello.ProviderDetails = slices.Clone(providers)
	for _, p := range providers {
		if p.Executable && p.Available {
			c.Hello.Providers = append(c.Hello.Providers, p.Provider)
		}
	}
	c.ProbeProvidersFunc = func(probeCtx context.Context) []runtime.ProviderHealth {
		return runtime.ProbeLocalProvidersWithOptions(probeCtx, runtime.AliasConfig{}, nil, true).Providers
	}
	executor, err := resolveExecutor("local")
	if err != nil {
		return err
	}
	c.Executor = executor
	c.Workspace.CheckFunc = checker.Run
	c.Workspace.OpenFunc = runtime.OpenWorkspaceInTool
	if err := c.Run(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func parseRunnerArgs(args []string) (runner.Client, error) {
	var c runner.Client
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	fs.StringVar(&c.Server, "server", "", "AgentPlatform server URL")
	fs.StringVar(&c.Token, "token", "", "member token (default AGENTPLATFORM_RUNNER_TOKEN)")
	fs.StringVar(&c.Hello.RunnerID, "id", "", "stable runner ID (default machine ID)")
	fs.StringVar(&c.Workspace.WorktreeRoot, "worktree-root", filepath.Join(".agentplatform", "worktrees"), "local worktree directory")
	fs.BoolVar(&c.Hello.ShareNoCode, "share-nocode", false, "share this runner for code-free tasks")
	fs.BoolVar(&c.AllowProxy, "allow-proxy", false, "use environment HTTP proxy settings")
	c.Hello.Repos = make(map[string]string)
	fs.Func("repo", "repeatable project[:repoKey]=localPath mapping", func(value string) error {
		key, path, ok := strings.Cut(value, "=")
		key, path = strings.TrimSpace(key), strings.TrimSpace(path)
		project, repo, hasRepo := strings.Cut(key, ":")
		if !ok || project == "" || path == "" || (hasRepo && repo == "") || strings.ContainsAny(key, "/\\= \t\r\n") || strings.Contains(repo, ":") {
			return errors.New("expected project[:repoKey]=localPath")
		}
		if _, exists := c.Hello.Repos[key]; exists {
			return fmt.Errorf("duplicate mapping for %q", key)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		c.Hello.Repos[key] = absolute
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, errors.New("unexpected runner arguments")
	}
	server, err := url.Parse(c.Server)
	if err != nil || (server.Scheme != "https" && server.Scheme != "http") || server.Hostname() == "" || server.User != nil || server.RawQuery != "" || server.Fragment != "" {
		return c, errors.New("--server requires an HTTP or HTTPS server URL")
	}
	if c.Token == "" {
		c.Token = os.Getenv("AGENTPLATFORM_RUNNER_TOKEN")
	}
	if strings.TrimSpace(c.Token) == "" {
		return c, errors.New("--token or AGENTPLATFORM_RUNNER_TOKEN required")
	}
	if strings.TrimSpace(c.Workspace.WorktreeRoot) == "" {
		return c, errors.New("--worktree-root requires a directory")
	}
	c.Hello.Version = runner.ProtocolVersion
	c.Hello.Hostname, err = os.Hostname()
	if err != nil {
		return c, err
	}
	c.Hello.RunnerID = strings.TrimSpace(c.Hello.RunnerID)
	if c.Hello.RunnerID == "" {
		c.Hello.RunnerID = machineRunnerID(c.Hello.Hostname)
	}
	return c, nil
}

// Hash the machine identifier so hello does not publish a hardware identifier.
func machineRunnerID(hostname string) string {
	id := hostname
	switch goruntime.GOOS {
	case "linux":
		if b, err := os.ReadFile("/etc/machine-id"); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			id = strings.TrimSpace(string(b))
		}
	case "darwin":
		if b, err := exec.Command("/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output(); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if _, value, ok := strings.Cut(line, "\"IOPlatformUUID\" = "); ok {
					id = strings.Trim(value, " \"")
					break
				}
			}
		}
	}
	hash := sha256.Sum256([]byte(id))
	return fmt.Sprintf("runner-%x", hash[:12])
}
