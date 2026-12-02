package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/multicaplugin"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
	"github.com/ScWen7/AgentPlatform/web"
)

const version = "0.1.0-m1"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "migrate-from-sqlite":
		err = runMigrateFromSQLite(os.Args[2:])
	case "serve":
		err = runServe(os.Args[2:])
	case "runner":
		err = RunRunnerCommand(os.Args[2:])
		if errors.Is(err, flag.ErrHelp) {
			return
		}
	case "plugin-serve":
		err = runPluginServe(os.Args[2:])
	case "gate-mcp":
		err = runGateMCP(os.Args[2:])
	case "copilot-mcp":
		err = runCopilotMCP(os.Args[2:])
	case "context-mcp":
		err = runContextMCP(os.Args[2:])
	case "check":
		err = runCheck(os.Args[2:])
	case "run":
		err = runCLI(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("agentplatform %s\n", version)
		return
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`AgentPlatform · Local-first AI Engineering Delivery & Knowledge Platform

Usage:
  agentplatform serve [flags]        Start standalone HTTP API, SSE bus, and embedded Web UI
  agentplatform runner [flags]       Connect a user execution host to the server
  agentplatform plugin-serve [flags] Start headless Multica Plugin HTTPS Hook server + loopback admin API
  agentplatform check [flags]        Run repeatable --cmd checks or collect a change snapshot
  agentplatform gate-mcp [flags]     Run built-in Gate & Knowledge MCP JSON-RPC server over stdio
  agentplatform copilot-mcp [flags]  Run the platform Copilot MCP bridge over stdio
  agentplatform context-mcp [flags]  Run read-only Context & Knowledge MCP over stdio (for human takeover)
  agentplatform run [flags]          Create and start a Task/Run from CLI
  agentplatform migrate-from-sqlite [flags] Import an existing SQLite database into PostgreSQL
  agentplatform version              Print version`)
}

func runPluginServe(args []string) error {
	fs := flag.NewFlagSet("plugin-serve", flag.ExitOnError)
	hookAddr := fs.String("hook-addr", "127.0.0.1:18788", "HTTPS listen address for signed Multica plugin hooks")
	adminAddr := fs.String("admin-addr", "127.0.0.1:18789", "Loopback headless admin JSON API listen address (empty to disable)")
	tlsCert := fs.String("tls-cert", ".tmp/multica-probe/certs/dev-cert.pem", "TLS certificate path for hook server")
	tlsKey := fs.String("tls-key", ".tmp/multica-probe/certs/dev-key.pem", "TLS private key path for hook server")
	credsFile := fs.String("creds", ".tmp/multica-probe/plugin_credentials.json", "JSON file holding Multica install_token (mpi_) and signing_secret (whsec_)")
	dsn := fs.String("dsn", "", "PostgreSQL connection URL (default: AGENTPLATFORM_DATABASE_URL or local agentplatform database)")
	dbPath := fs.String("db", "", "Compatibility alias for --dsn")
	ledgerPath := fs.String("ledger-db", ".agentplatform/agentplatform.db", "SQLite governance ledger path")
	baseRepo := fs.String("repo", "/Users/scwen/ReportExcel/reportHub-api", "Base git repository path for per-issue isolated worktrees")
	worktreeRoot := fs.String("worktree-root", ".tmp/worktrees", "Directory where per-issue isolated git worktrees are created")
	if err := fs.Parse(args); err != nil {
		return err
	}
	databaseURL, err := resolveDatabaseURL(*dsn, *dbPath)
	if err != nil {
		return err
	}

	// Guard against inherited ephemeral TMPDIR paths that may disappear after parent shell exits.
	if st, statErr := os.Stat(os.TempDir()); statErr != nil || !st.IsDir() {
		_ = os.Setenv("TMPDIR", "/tmp")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer store.Close()

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		return fmt.Errorf("bootstrap defaults: %w", err)
	}

	ledger, err := multicaplugin.OpenLedgerStore(ctx, *ledgerPath)
	if err != nil {
		return fmt.Errorf("open governance ledger: %w", err)
	}
	defer ledger.Close()

	mc := multicaplugin.NewMulticaClient(*credsFile, multicaplugin.Credentials{
		PluginAPIURL:  "http://localhost:18180/v1",
		MulticaAppURL: "http://localhost:13100",
		WorkspaceSlug: "dev",
	})

	wtRoot := *worktreeRoot
	if wtRoot != "" && !filepath.IsAbs(wtRoot) {
		if abs, err := filepath.Abs(wtRoot); err == nil {
			wtRoot = abs
		}
	}

	svc := multicaplugin.NewService(ledger, knowledgeSvc, store, mc, multicaplugin.Config{
		BaseRepoPath:     *baseRepo,
		WorktreeRoot:     wtRoot,
		DefaultProjectID: bootstrap.DefaultReportHubProjectID,
	})

	hookSrv := &http.Server{
		Addr:              *hookAddr,
		Handler:           multicaplugin.NewHookHandler(svc),
		ReadHeaderTimeout: 10 * time.Second,
	}
	var adminSrv *http.Server
	if *adminAddr != "" {
		adminSrv = &http.Server{
			Addr:              *adminAddr,
			Handler:           multicaplugin.NewAdminAPIHandler(svc, store),
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	errCh := make(chan error, 2)
	go func() {
		slog.Info("agentplatform multica plugin HTTPS hook server listening", "url", "https://"+*hookAddr, "worktree_root", wtRoot)
		if err := hookSrv.ListenAndServeTLS(*tlsCert, *tlsKey); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("hook server: %w", err)
		}
	}()
	if adminSrv != nil {
		go func() {
			slog.Info("agentplatform headless admin API listening", "url", "http://"+*adminAddr, "database", "postgresql")
			if err := adminSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				errCh <- fmt.Errorf("admin server: %w", err)
			}
		}()
	}

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hookSrv.Shutdown(shutCtx)
		if adminSrv != nil {
			_ = adminSrv.Shutdown(shutCtx)
		}
		return nil
	case err := <-errCh:
		return err
	}
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "HTTP listen address")
	publicURL := fs.String("public-url", "", "Public HTTP(S) origin advertised to users")
	dsn := fs.String("dsn", "", "PostgreSQL connection URL (default: AGENTPLATFORM_DATABASE_URL or local agentplatform database)")
	dbPath := fs.String("db", "", "Compatibility alias for --dsn")
	aliasesPath := fs.String("aliases", "aliases.yaml", "Model aliases YAML path")
	executorMode := fs.String("executor", "local", "Agent executor mode: local (native multi-CLI) | mock")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *publicURL != "" {
		if _, err := domain.ParsePublicBaseURL(*publicURL); err != nil {
			return fmt.Errorf("--public-url: %w", err)
		}
	}
	execImpl, err := resolveExecutor(*executorMode)
	if err != nil {
		return err
	}
	databaseURL, err := resolveDatabaseURL(*dsn, *dbPath)
	if err != nil {
		return err
	}

	// Guard against inherited ephemeral TMPDIR paths that may disappear after parent shell exits.
	if st, statErr := os.Stat(os.TempDir()); statErr != nil || !st.IsDir() {
		_ = os.Setenv("TMPDIR", "/tmp")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()

	store, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer store.Close()
	lock, err := store.AcquireServeLock(ctx)
	if err != nil {
		return fmt.Errorf("acquire serve lock: %w", err)
	}
	defer lock.Close(context.Background())

	aliases, err := loadEffectiveAliases(ctx, store, *aliasesPath)
	if err != nil {
		return fmt.Errorf("load aliases: %w", err)
	}

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		return fmt.Errorf("bootstrap defaults: %w", err)
	}
	hub := workflow.NewEventHub()
	runnerHub := runner.NewHub()
	defer runnerHub.Close()
	routed := runner.RoutingExecutor{Local: execImpl, Hub: runnerHub, PreferRemoteNoCode: true}
	engine := workflow.NewEngine(store, routed, knowledgeSvc, aliases, hub)
	engine.SetRunnerHub(runnerHub)
	if reconciled := engine.ReconcileOrphanedRuns(ctx); reconciled > 0 {
		slog.Warn("reconciled orphaned running runs on startup", "count", reconciled)
	}
	chatSvc := chat.NewService(store, execImpl, engine, aliases)
	if reconciledChat := chatSvc.ReconcileOrphanedMessages(ctx); reconciledChat > 0 {
		slog.Warn("reconciled orphaned running chat messages on startup", "count", reconciledChat)
	}

	webAssets, err := web.Assets()
	if err != nil {
		slog.Warn("embedded web assets unavailable", "err", err)
	}

	apiServer := httpapi.NewServer(store, engine, knowledgeSvc, webAssets)
	apiServer.SetRunnerHub(runnerHub)
	if err := apiServer.SetPublicBaseURL(*publicURL); err != nil {
		return fmt.Errorf("--public-url: %w", err)
	}
	apiServer.SetChatService(chatSvc)
	chatSvc.SetCopilotBridge(resolveLoopbackBase(ln.Addr().String()), apiServer.MintCopilotToken)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           apiServer,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
	}

	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	var shutdown sync.WaitGroup
	shutdown.Go(func() {
		<-serveCtx.Done()
		engine.BeginShutdown()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdown.Go(func() { engine.StopAllRuns(4 * time.Second) })
		shutdown.Go(func() { chatSvc.StopAllSessions(4 * time.Second) })
		_ = srv.Shutdown(shutCtx)
	})

	slog.Info("agentplatform serving",
		"url", "http://"+ln.Addr().String(),
		"database", "postgresql",
		"executor", *executorMode,
		"seeded_project", bootstrap.DefaultReportHubProjectID,
	)
	err = srv.Serve(ln)
	stop()
	cancelServe()
	shutdown.Wait()
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func resolveExecutor(mode string) (runtime.AgentExecutor, error) {
	switch mode {
	case "mock":
		return &runtime.MockExecutor{}, nil
	case "local":
		return runtime.NewGateEnforcingExecutor(&runtime.RoutingBackend{
			Local: runtime.NewLocalCLIBackend(slog.Default()),
			HTTP:  runtime.NewHTTPLLMBackendFromEnv(),
		}, ""), nil
	default:
		return nil, fmt.Errorf("unknown --executor %q (expected local or mock)", mode)
	}
}

func resolveLoopbackBase(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err == nil && (host == "" || net.ParseIP(host).IsUnspecified()) {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	return "http://" + addr
}

func readCatalog(flag, path string, dest any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read --%s %q: %w", flag, path, err)
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return fmt.Errorf("parse --%s %q: expected a JSON object", flag, path)
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return fmt.Errorf("parse --%s %q: %w", flag, path, err)
	}
	return nil
}

func runGateMCP(args []string) error {
	fs := flag.NewFlagSet("gate-mcp", flag.ExitOnError)
	tool := fs.String("tool", "", "Restrict MCP server to a single gate tool name")
	output := fs.String("output", "", "File path where validated GateSubmission JSON is persisted")
	projectID := fs.String("project", "", "Project ID")
	knowledgeCatalogPath := fs.String("knowledge-catalog", "", "Frozen knowledge catalog JSON")
	knowledgeReceiptPath := fs.String("knowledge-receipt", "", "Knowledge access receipt JSONL")
	planCatalogPath := fs.String("plan-catalog", "", "Optional PlanCatalog JSON file for validating submit_plan_result execution_plan")
	reviewContextPath := fs.String("review-context", "", "Optional ReviewGateContext JSON file for validating submit_review_result convergence")
	rulesCatalogPath := fs.String("rules-catalog", "", "Frozen RULE.md catalog JSON for read_rule")
	rulesReceiptPath := fs.String("rules-receipt", "", "JSONL output recording read_rule accesses")
	skillsCatalogPath := fs.String("skills-catalog", "", "Optional HarnessSkillCatalogFile JSON file for list_skills/read_skill")
	skillsReceiptPath := fs.String("skills-receipt", "", "Optional JSONL output file recording read_skill accesses")
	taskContextPath := fs.String("task-context", "", "Frozen task context JSON for read_task_context")
	skillsOnly := fs.Bool("skills-only", false, "Expose only rule, skill, knowledge and task context tools without gate submit tools")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Guard against inherited ephemeral TMPDIR paths that may disappear after parent shell exits.
	if st, statErr := os.Stat(os.TempDir()); statErr != nil || !st.IsDir() {
		_ = os.Setenv("TMPDIR", "/tmp")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mcp := runtime.NewGateMCPServer(*tool, *output)
	mcp.DisableGateTools = *skillsOnly
	mcp.SkillsReceiptPath = *skillsReceiptPath
	if *taskContextPath != "" {
		var snapshot runtime.TaskContextSnapshot
		if err := readCatalog("task-context", *taskContextPath, &snapshot); err != nil {
			return err
		}
		mcp.TaskContext = &snapshot
	}
	if *planCatalogPath != "" {
		var cat domain.PlanCatalog
		if err := readCatalog("plan-catalog", *planCatalogPath, &cat); err != nil {
			return err
		}
		if *projectID != "" && cat.ProjectID != "" && cat.ProjectID != *projectID {
			return fmt.Errorf("--plan-catalog project %q differs from --project %q", cat.ProjectID, *projectID)
		}
		mcp.PlanCatalog = &cat
	}
	if *reviewContextPath != "" {
		var rctx runtime.ReviewGateContext
		if err := readCatalog("review-context", *reviewContextPath, &rctx); err != nil {
			return err
		}
		mcp.ReviewContext = &rctx
	}
	mcp.RulesReceiptPath = *rulesReceiptPath
	if *rulesCatalogPath != "" {
		var cat runtime.HarnessRuleCatalogFile
		if err := readCatalog("rules-catalog", *rulesCatalogPath, &cat); err != nil {
			return err
		}
		mcp.Rules = cat.Rules
	}
	if *skillsCatalogPath != "" {
		var cat runtime.HarnessSkillCatalogFile
		if err := readCatalog("skills-catalog", *skillsCatalogPath, &cat); err != nil {
			return err
		}
		mcp.Skills = cat.Skills
	}
	if *knowledgeCatalogPath != "" {
		var cat runtime.KnowledgeCatalogFile
		if err := readCatalog("knowledge-catalog", *knowledgeCatalogPath, &cat); err != nil {
			return err
		}
		if *projectID != "" && cat.ProjectID != "" && cat.ProjectID != *projectID {
			return fmt.Errorf("--knowledge-catalog project %q differs from --project %q", cat.ProjectID, *projectID)
		}
		mcp.Knowledge = &cat
	}
	mcp.KnowledgeReceiptPath = *knowledgeReceiptPath

	return mcp.ServeStdio(ctx, os.Stdin, os.Stdout)
}

func runCopilotMCP(args []string) error {
	fs := flag.NewFlagSet("copilot-mcp", flag.ExitOnError)
	apiURL := fs.String("api", "http://127.0.0.1:8080", "Base URL of the running AgentPlatform HTTP API")
	token := fs.String("token", "", "Per-turn bearer token issued by AgentPlatform serve")
	projectID := fs.String("project", "", "Default Project ID for this Copilot turn")
	sessionID := fs.String("session", "", "Chat session ID for this Copilot turn")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mcp := runtime.NewCopilotMCPServer(*apiURL, *token, *projectID, *sessionID)
	return mcp.ServeStdio(ctx, os.Stdin, os.Stdout)
}

func runContextMCP(args []string) error {
	fs := flag.NewFlagSet("context-mcp", flag.ExitOnError)
	apiURL := fs.String("api", "http://127.0.0.1:8080", "Base URL of the running AgentPlatform HTTP API")
	token := fs.String("token", "", "Run-scoped read-only bearer token minted by POST /api/runs/{id}/context-token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*token) == "" {
		return errors.New("缺少 --token 参数（请在页面「人工接手」横幅复制 MCP 配置或通过 /api/runs/{id}/context-token 签发）")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mcp := runtime.NewContextMCPServer(*apiURL, *token)
	return mcp.ServeStdio(ctx, os.Stdin, os.Stdout)
}

func runCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	dir := fs.String("dir", ".", "Target workspace path")
	baseRef := fs.String("base", "", "Explicit base git ref/commit (default: auto merge-base or HEAD)")
	format := fs.String("format", "markdown", "Output format: markdown | json")
	spec := checker.Spec{ID: "cli-check", Name: "命令行检查"}
	fs.Func("cmd", "Shell command to check (repeatable)", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("检查命令为空")
		}
		n := len(spec.Commands) + 1
		spec.Commands = append(spec.Commands, domain.CheckerCommand{
			ID: fmt.Sprintf("cmd-%d", n), Name: fmt.Sprintf("检查命令 #%d", n), Command: value, Required: true,
		})
		return nil
	})
	var usage strings.Builder
	fs.SetOutput(&usage)
	if err := fs.Parse(args); err != nil {
		if err.Error() == "flag provided but not defined: -profile" {
			return errors.New("已移除 --profile / checker.yaml，请使用 --cmd 显式指定检查命令")
		}
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(usage.String())
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected check argument: %s", fs.Arg(0))
	}
	if *format != "json" && *format != "markdown" {
		return fmt.Errorf("unknown --format %q (expected markdown or json)", *format)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var report domain.CheckerReport
	var err error
	if len(spec.Commands) == 0 {
		report, _, err = checker.CollectDiff(ctx, *dir, *baseRef)
		report.SkippedChecks = append(report.SkippedChecks, "未指定检查命令，仅采集变更快照")
	} else {
		report, _, err = checker.Run(ctx, *dir, spec, *baseRef, 0)
	}
	if err != nil {
		return err
	}
	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		fmt.Print(checker.FormatReceiptMarkdown(report))
	}

	if !report.Passed {
		return fmt.Errorf("checker failed (see report above)")
	}
	return nil
}

func runCLI(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dsn := fs.String("dsn", "", "PostgreSQL connection URL (default: AGENTPLATFORM_DATABASE_URL or local agentplatform database)")
	dbPath := fs.String("db", "", "Compatibility alias for --dsn")
	aliasesPath := fs.String("aliases", "aliases.yaml", "Model aliases YAML path")
	projectID := fs.String("project", "", "Project ID")
	title := fs.String("title", "", "Task title")
	symptom := fs.String("symptom", "", "Business symptom or requirement description")
	executorMode := fs.String("executor", "local", "Agent executor mode: local | mock")
	noStart := fs.Bool("no-start", false, "Create the run without starting its first step")
	if err := fs.Parse(args); err != nil {
		return err
	}
	execImpl, err := resolveExecutor(*executorMode)
	if err != nil {
		return err
	}
	databaseURL, err := resolveDatabaseURL(*dsn, *dbPath)
	if err != nil {
		return err
	}
	if *projectID == "" || *title == "" {
		return fmt.Errorf("--project and --title are required")
	}

	ctx := context.Background()
	store, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer store.Close()

	aliases, err := loadEffectiveAliases(ctx, store, *aliasesPath)
	if err != nil {
		return err
	}

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		return fmt.Errorf("bootstrap defaults: %w", err)
	}
	engine := workflow.NewEngine(store, execImpl, knowledgeSvc, aliases, nil)
	res, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       *projectID,
		Title:           *title,
		BusinessSymptom: *symptom,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Created Task %s and Run %s (workflow=%s workspace=%s)\n",
		res.Task.ID, res.Run.ID, res.Run.WorkflowTemplateID, res.Run.WorkspacePath)
	if *noStart {
		return nil
	}
	attempt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: res.Run.ID})
	if err != nil {
		return err
	}
	fmt.Printf("Run %s advanced to %s (attempt=%s status=%s)\n", res.Run.ID, attempt.StepKey, attempt.ID, attempt.Status)
	return nil
}

func loadEffectiveAliases(ctx context.Context, store repo.Store, aliasesPath string) (runtime.AliasConfig, error) {
	cfg, err := runtime.LoadAliasConfig(aliasesPath)
	if err != nil {
		return cfg, err
	}
	raw, err := store.GetSetting(ctx, httpapi.SettingKeyGlobalAliases)
	if err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read persisted global aliases: %w", err)
	}
	var saved runtime.AliasConfig
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		slog.Warn("ignoring malformed persisted global aliases", "err", err)
		return cfg, nil
	}
	if saved.Aliases == nil {
		saved.Aliases = map[string]domain.ModelSpec{}
	}
	if saved.DefaultAlias == "" {
		saved.DefaultAlias = cfg.DefaultAlias
	}
	return saved, nil
}

func defaultDatabaseURL() string {
	if dsn := os.Getenv("AGENTPLATFORM_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return postgres.DefaultDSN
}

func resolveDatabaseURL(dsn, legacyDB string) (string, error) {
	if dsn == "" {
		dsn = defaultDatabaseURL()
	}
	if legacyDB != "" {
		dsn = legacyDB
	}
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return "", fmt.Errorf("database must be a PostgreSQL URL. For an existing SQLite file, first run agentplatform migrate-from-sqlite --sqlite <path>, then start with --dsn postgres://localhost:5432/agentplatform?sslmode=disable")
	}
	return dsn, nil
}
