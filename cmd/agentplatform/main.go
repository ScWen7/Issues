package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/sqlite"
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
	case "serve":
		err = runServe(os.Args[2:])
	case "gate-mcp":
		err = runGateMCP(os.Args[2:])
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
  agentplatform serve [flags]      Start HTTP API, SSE bus, and embedded Web UI
  agentplatform check [flags]      Run deterministic checks & incremental diff redlines, printing receipt
  agentplatform gate-mcp [flags]   Run built-in Gate & Knowledge MCP JSON-RPC server over stdio
  agentplatform run [flags]        Create and start a Task/Run from CLI
  agentplatform version            Print version`)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "HTTP listen address")
	dbPath := fs.String("db", ".agentplatform/agentplatform.db", "SQLite database path")
	aliasesPath := fs.String("aliases", "aliases.yaml", "Model aliases YAML path")
	executorMode := fs.String("executor", "local", "Agent executor mode: local (multica pkg/agent) | mock")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := sqlite.Open(ctx, *dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer store.Close()

	aliases, err := runtime.LoadAliasConfig(*aliasesPath)
	if err != nil {
		return fmt.Errorf("load aliases: %w", err)
	}

	var execImpl runtime.AgentExecutor
	switch *executorMode {
	case "mock":
		execImpl = &runtime.MockExecutor{}
	default:
		ge := runtime.NewGateEnforcingExecutor(runtime.NewMulticaAgentBackend(slog.Default()), "")
		ge.DBPath = *dbPath
		execImpl = ge
	}

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		return fmt.Errorf("bootstrap defaults: %w", err)
	}
	hub := workflow.NewEventHub()
	engine := workflow.NewEngine(store, execImpl, knowledgeSvc, aliases, hub)

	webAssets, err := web.Assets()
	if err != nil {
		slog.Warn("embedded web assets unavailable", "err", err)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           httpapi.NewServer(store, engine, knowledgeSvc, webAssets),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	slog.Info("agentplatform serving",
		"url", "http://"+*addr,
		"db", *dbPath,
		"executor", *executorMode,
		"seeded_project", bootstrap.DefaultReportHubProjectID,
	)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

type sqliteKnowledgeReader struct {
	svc       *knowledge.Service
	projectID string
}

func (r *sqliteKnowledgeReader) Search(ctx context.Context, query string, limit int) ([]runtime.KnowledgeSummary, error) {
	items, err := r.svc.SearchItems(ctx, r.projectID, query, limit)
	if err != nil {
		return nil, err
	}
	out := make([]runtime.KnowledgeSummary, 0, len(items))
	for _, it := range items {
		out = append(out, runtime.KnowledgeSummary{
			ID:             it.ID,
			Title:          it.Title,
			Kind:           string(it.Kind),
			Repo:           it.Repo,
			Tags:           it.Tags,
			EvidenceAnchor: it.EvidenceAnchor,
			Version:        it.Version,
		})
	}
	return out, nil
}

func (r *sqliteKnowledgeReader) Read(ctx context.Context, id string) (runtime.KnowledgeDetail, error) {
	it, err := r.svc.GetItem(ctx, id)
	if err != nil {
		return runtime.KnowledgeDetail{}, err
	}
	return runtime.KnowledgeDetail{
		KnowledgeSummary: runtime.KnowledgeSummary{
			ID:             it.ID,
			Title:          it.Title,
			Kind:           string(it.Kind),
			Repo:           it.Repo,
			Tags:           it.Tags,
			EvidenceAnchor: it.EvidenceAnchor,
			Version:        it.Version,
		},
		Content: it.Content,
	}, nil
}

func runGateMCP(args []string) error {
	fs := flag.NewFlagSet("gate-mcp", flag.ExitOnError)
	tool := fs.String("tool", "", "Restrict MCP server to a single gate tool name")
	output := fs.String("output", "", "File path where validated GateSubmission JSON is persisted")
	dbPath := fs.String("db", "", "Optional SQLite path to enable on-demand search_knowledge/read_knowledge tools")
	projectID := fs.String("project", "", "Optional Project ID scoping knowledge lookup")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mcp := runtime.NewGateMCPServer(*tool, *output)
	if *dbPath != "" {
		store, err := sqlite.Open(ctx, *dbPath)
		if err == nil {
			defer store.Close()
			mcp.Knowledge = &sqliteKnowledgeReader{
				svc:       knowledge.NewService(store),
				projectID: *projectID,
			}
		}
	}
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
	dbPath := fs.String("db", ".agentplatform/agentplatform.db", "SQLite database path")
	aliasesPath := fs.String("aliases", "aliases.yaml", "Model aliases YAML path")
	projectID := fs.String("project", "", "Project ID")
	title := fs.String("title", "", "Task title")
	symptom := fs.String("symptom", "", "Business symptom or requirement description")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectID == "" || *title == "" {
		return fmt.Errorf("--project and --title are required")
	}

	ctx := context.Background()
	store, err := sqlite.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	aliases, err := runtime.LoadAliasConfig(*aliasesPath)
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
