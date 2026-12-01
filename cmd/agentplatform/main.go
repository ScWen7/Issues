package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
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
  agentplatform plugin-serve [flags] Start headless Multica Plugin HTTPS Hook server + loopback admin API
  agentplatform check [flags]        Run deterministic checks & incremental diff redlines, printing receipt
  agentplatform gate-mcp [flags]     Run built-in Gate & Knowledge MCP JSON-RPC server over stdio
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
	dsn := fs.String("dsn", "", "PostgreSQL connection URL (default: AGENTPLATFORM_DATABASE_URL or local agentplatform database)")
	dbPath := fs.String("db", "", "Compatibility alias for --dsn")
	aliasesPath := fs.String("aliases", "aliases.yaml", "Model aliases YAML path")
	executorMode := fs.String("executor", "local", "Agent executor mode: local (native multi-CLI) | mock")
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

	aliases, err := loadEffectiveAliases(ctx, store, *aliasesPath)
	if err != nil {
		return fmt.Errorf("load aliases: %w", err)
	}

	var execImpl runtime.AgentExecutor
	switch *executorMode {
	case "mock":
		execImpl = &runtime.MockExecutor{}
	default:
		ge := runtime.NewGateEnforcingExecutor(runtime.NewLocalCLIBackend(slog.Default()), "")
		execImpl = ge
	}

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		return fmt.Errorf("bootstrap defaults: %w", err)
	}
	hub := workflow.NewEventHub()
	engine := workflow.NewEngine(store, execImpl, knowledgeSvc, aliases, hub)
	if reconciled := engine.ReconcileOrphanedRuns(ctx); reconciled > 0 {
		slog.Warn("reconciled orphaned running runs on startup", "count", reconciled)
	}
	chatSvc := chat.NewService(store, execImpl, engine, aliases)

	webAssets, err := web.Assets()
	if err != nil {
		slog.Warn("embedded web assets unavailable", "err", err)
	}

	apiServer := httpapi.NewServer(store, engine, knowledgeSvc, webAssets)
	apiServer.SetChatService(chatSvc)
	loopbackBase := "http://" + *addr
	if len(*addr) > 0 && (*addr)[0] == ':' {
		loopbackBase = "http://127.0.0.1" + *addr
	}
	chatSvc.SetCopilotBridge(loopbackBase, apiServer.MintCopilotToken)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           apiServer,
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
		_ = srv.Shutdown(shutCtx)
	})

	slog.Info("agentplatform serving",
		"url", "http://"+*addr,
		"database", "postgresql",
		"executor", *executorMode,
		"seeded_project", bootstrap.DefaultReportHubProjectID,
	)
	err = srv.ListenAndServe()
	stop()
	cancelServe()
	shutdown.Wait()
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func runGateMCP(args []string) error {
	fs := flag.NewFlagSet("gate-mcp", flag.ExitOnError)
	tool := fs.String("tool", "", "Restrict MCP server to a single gate tool name")
	output := fs.String("output", "", "File path where validated GateSubmission JSON is persisted")
	_ = fs.String("project", "", "Project ID")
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
		raw, err := os.ReadFile(*taskContextPath)
		if err != nil {
			return fmt.Errorf("read --task-context %q: %w", *taskContextPath, err)
		}
		var snapshot runtime.TaskContextSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return fmt.Errorf("parse --task-context %q: %w", *taskContextPath, err)
		}
		mcp.TaskContext = &snapshot
	}
	if *planCatalogPath != "" {
		if raw, err := os.ReadFile(*planCatalogPath); err == nil {
			var cat domain.PlanCatalog
			if jsonErr := json.Unmarshal(raw, &cat); jsonErr == nil {
				mcp.PlanCatalog = &cat
			}
		}
	}
	if *reviewContextPath != "" {
		raw, err := os.ReadFile(*reviewContextPath)
		if err != nil {
			return fmt.Errorf("read --review-context %q: %w", *reviewContextPath, err)
		}
		var rctx runtime.ReviewGateContext
		if jsonErr := json.Unmarshal(raw, &rctx); jsonErr != nil {
			return fmt.Errorf("parse --review-context %q: %w", *reviewContextPath, jsonErr)
		}
		mcp.ReviewContext = &rctx
	}
	mcp.RulesReceiptPath = *rulesReceiptPath
	if *rulesCatalogPath != "" {
		raw, err := os.ReadFile(*rulesCatalogPath)
		if err != nil {
			return fmt.Errorf("read --rules-catalog %q: %w", *rulesCatalogPath, err)
		}
		var cat runtime.HarnessRuleCatalogFile
		if err := json.Unmarshal(raw, &cat); err != nil {
			return fmt.Errorf("parse --rules-catalog %q: %w", *rulesCatalogPath, err)
		}
		mcp.Rules = cat.Rules
	}
	if *skillsCatalogPath != "" {
		if raw, err := os.ReadFile(*skillsCatalogPath); err == nil {
			var cat runtime.HarnessSkillCatalogFile
			if jsonErr := json.Unmarshal(raw, &cat); jsonErr == nil {
				mcp.Skills = cat.Skills
			}
		}
	}
	if *knowledgeCatalogPath != "" {
		raw, err := os.ReadFile(*knowledgeCatalogPath)
		if err != nil {
			return err
		}
		var cat runtime.KnowledgeCatalogFile
		if err := json.Unmarshal(raw, &cat); err != nil {
			return err
		}
		mcp.Knowledge = &cat
	}
	mcp.KnowledgeReceiptPath = *knowledgeReceiptPath

	return mcp.ServeStdio(ctx, os.Stdin, os.Stdout)
}

func runCopilotMCP(args []string) error {
	fs := flag.NewFlagSet("copilot-mcp", flag.ExitOnError)
	apiURL := fs.String("api", "http://127.0.0.1:8090", "Base URL of the running AgentPlatform HTTP API")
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
	apiURL := fs.String("api", "http://127.0.0.1:8090", "Base URL of the running AgentPlatform HTTP API")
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
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	dir := fs.String("dir", ".", "Target git repository workspace path")
	baseRef := fs.String("base", "", "Explicit base git ref/commit (default: auto merge-base or HEAD)")
	profileArg := fs.String("profile", "reporthub", "Checker profile: reporthub or path to checker YAML file")
	format := fs.String("format", "markdown", "Output format: markdown | json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var (
		profile domain.CheckerProfile
		err     error
	)
	if *profileArg == "" || *profileArg == "reporthub" {
		profile = checker.ReportHubDefaultProfile("reporthub")
	} else {
		profile, err = checker.LoadProfileYAML(*profileArg)
		if err != nil {
			return err
		}
	}
	if *baseRef != "" {
		profile.BaseRef = *baseRef
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	report, err := checker.RunProfile(ctx, *dir, profile)
	if err != nil {
		return err
	}

	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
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
	if err := fs.Parse(args); err != nil {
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

	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), aliases, nil)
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
