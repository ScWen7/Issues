package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

// ErrSessionBusy indicates a chat turn is already streaming for this session.
var ErrSessionBusy = errors.New("该会话正在生成回复，请稍候或点击停止")

// StreamEvent represents a live SSE event emitted during a Chatbot turn.
type StreamEvent struct {
	SessionID string           `json:"sessionId"`
	MessageID string           `json:"messageId"`
	Seq       int64            `json:"seq"`
	Version   int              `json:"version,omitempty"`
	Type      string           `json:"type"` // snapshot | delta | step | done | error
	Content   string           `json:"content,omitempty"`
	Step      *domain.ChatStep `json:"step,omitempty"`
	Error     string           `json:"error,omitempty"`
}

// EventHub fans out live chat stream events to SSE subscribers.
type EventHub struct {
	mu   sync.RWMutex
	subs map[string]map[chan StreamEvent]struct{}
}

func NewEventHub() *EventHub {
	return &EventHub{subs: make(map[string]map[chan StreamEvent]struct{})}
}

func (h *EventHub) Subscribe(sessionID string) (<-chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 128)
	h.mu.Lock()
	if h.subs[sessionID] == nil {
		h.subs[sessionID] = make(map[chan StreamEvent]struct{})
	}
	h.subs[sessionID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if m, ok := h.subs[sessionID]; ok {
			delete(m, ch)
			if len(m) == 0 {
				delete(h.subs, sessionID)
			}
		}
		h.mu.Unlock()
	}
}

func (h *EventHub) Publish(ev StreamEvent) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[ev.SessionID] {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Service powers the built-in Platform Copilot scoped to a Project repository,
// combining read-only code inspection with audited MCP platform orchestration tools
// (Projects, Agents, Project SOPs, Tasks, Runs, Knowledge), persisted steps, and safe regenerate.
type Service struct {
	store         repo.Store
	executor      runtime.AgentExecutor
	engine        *workflow.Engine
	aliases       runtime.AliasConfig
	hub           *EventHub
	copilotAPIURL string
	mintToken     func(sessionID, projectID string) (string, func())
	mu            sync.Mutex
	streams       sync.Map // session ID -> *sessionStream
	activeTurns   map[string]activeTurn
	deleting      map[string]bool
}

// A snapshot reads the messages and their persisted event cursor under the same session lock.
type sessionStream struct {
	mu          sync.Mutex
	seq         int64
	snapshotSeq int64
	flush       func() error
}

func (s *Service) sessionStream(id string) *sessionStream {
	stream, _ := s.streams.LoadOrStore(id, &sessionStream{})
	return stream.(*sessionStream)
}

type activeTurn struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func NewService(
	store repo.Store,
	executor runtime.AgentExecutor,
	engine *workflow.Engine,
	aliases runtime.AliasConfig,
) *Service {
	if executor == nil {
		executor = &runtime.MockExecutor{}
	}
	if engine == nil {
		engine = workflow.NewEngine(store, executor, nil, aliases, nil)
	}
	return &Service{
		store:       store,
		executor:    executor,
		engine:      engine,
		aliases:     aliases,
		hub:         NewEventHub(),
		activeTurns: make(map[string]activeTurn),
		deleting:    make(map[string]bool),
	}
}

// SetCopilotBridge connects the Chat service to the running HTTP server's loopback Copilot MCP bridge.
func (s *Service) SetCopilotBridge(apiBaseURL string, mint func(sessionID, projectID string) (string, func())) {
	s.copilotAPIURL = strings.TrimRight(apiBaseURL, "/")
	s.mintToken = mint
}

func (s *Service) Hub() *EventHub { return s.hub }

// Aliases returns a safe copy of the live global alias configuration.
func (s *Service) Aliases() runtime.AliasConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aliases.Clone()
}

// UpdateAliases atomically updates the live global alias configuration.
func (s *Service) UpdateAliases(cfg runtime.AliasConfig) {
	s.mu.Lock()
	s.aliases = cfg.Clone()
	s.mu.Unlock()
}

// CreateSession opens a fresh Platform Copilot session bound to a project (and optional Agent).
func (s *Service) CreateSession(ctx context.Context, projectID, title, modelAlias, agentID string) (domain.ChatSession, error) {
	if strings.TrimSpace(projectID) == "" {
		return domain.ChatSession{}, fmt.Errorf("projectId is required")
	}
	if _, err := s.store.GetProject(ctx, projectID); err != nil {
		return domain.ChatSession{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "新对话"
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		if _, err := s.store.GetAgent(ctx, "agent-copilot"); err == nil {
			agentID = "agent-copilot"
		}
	}
	if strings.TrimSpace(modelAlias) == "" {
		modelAlias = "fast"
	}
	now := time.Now().UTC()
	sess := domain.ChatSession{
		ID:         uuid.NewString(),
		ProjectID:  projectID,
		Title:      title,
		AgentID:    agentID,
		ModelAlias: modelAlias,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.store.CreateChatSession(ctx, sess); err != nil {
		return domain.ChatSession{}, err
	}
	return sess, nil
}

// UpdateSession updates only title / pinned / modelAlias / agentId without racing with CLI credentials.
func (s *Service) UpdateSession(ctx context.Context, id string, title *string, pinned *bool, modelAlias *string, agentID *string) (domain.ChatSession, error) {
	if title != nil && strings.TrimSpace(*title) == "" {
		return domain.ChatSession{}, fmt.Errorf("会话标题不能为空")
	}
	return s.store.UpdateChatSessionMeta(ctx, id, title, pinned, modelAlias, agentID)
}

func (s *Service) ListSessions(ctx context.Context, projectID string) ([]domain.ChatSession, error) {
	return s.store.ListChatSessions(ctx, projectID)
}

// SessionDetail bundles a session with its ordered messages and live running status.
type SessionDetail struct {
	SnapshotSeq int64                `json:"snapshotSeq"`
	Session     domain.ChatSession   `json:"session"`
	Messages    []domain.ChatMessage `json:"messages"`
	Running     bool                 `json:"running"`
}

func (s *Service) GetSessionDetail(ctx context.Context, sessionID string) (SessionDetail, error) {
	sess, err := s.store.GetChatSession(ctx, sessionID)
	if err != nil {
		return SessionDetail{}, err
	}
	stream := s.sessionStream(sessionID)
	stream.mu.Lock()
	defer stream.mu.Unlock()
	// Include buffered text emitted before the subscriber connected.
	if stream.flush != nil && stream.seq > stream.snapshotSeq {
		if err := stream.flush(); err != nil {
			return SessionDetail{}, err
		}
	}
	msgs, err := s.store.ListChatMessages(ctx, sessionID)
	if err != nil {
		return SessionDetail{}, err
	}
	if msgs == nil {
		msgs = []domain.ChatMessage{}
	}
	s.mu.Lock()
	_, running := s.activeTurns[sessionID]
	s.mu.Unlock()
	return SessionDetail{
		Session:     sess,
		SnapshotSeq: stream.snapshotSeq,
		Messages:    msgs,
		Running:     running,
	}, nil
}

func (s *Service) DeleteSession(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	if s.deleting[sessionID] {
		s.mu.Unlock()
		return ErrSessionBusy
	}
	s.deleting[sessionID] = true
	turn, active := s.activeTurns[sessionID]
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.deleting, sessionID)
		s.mu.Unlock()
	}()
	if active {
		turn.cancel()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-turn.done:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return ErrSessionBusy
		}
	}
	if err := s.store.DeleteChatSession(ctx, sessionID); err != nil {
		return err
	}
	s.streams.Delete(sessionID)
	return nil
}

func (s *Service) DeleteMessage(ctx context.Context, sessionID, messageID string) error {
	s.mu.Lock()
	_, busy := s.activeTurns[sessionID]
	s.mu.Unlock()
	if busy {
		return ErrSessionBusy
	}
	return s.store.DeleteChatMessage(ctx, sessionID, messageID)
}

// StopSession cancels an in-flight streaming turn for sessionID.
func (s *Service) StopSession(sessionID string) bool {
	s.mu.Lock()
	turn, ok := s.activeTurns[sessionID]
	s.mu.Unlock()
	if ok {
		turn.cancel()
		return true
	}
	return false
}

// StopAllSessions cancels all current turns and waits up to timeout for their final writes.
func (s *Service) StopAllSessions(timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	s.mu.Lock()
	turns := make([]activeTurn, 0, len(s.activeTurns))
	for _, turn := range s.activeTurns {
		turn.cancel()
		turns = append(turns, turn)
	}
	s.mu.Unlock()
	for _, turn := range turns {
		select {
		case <-turn.done:
		case <-timer.C:
			return
		}
	}
}

// ReconcileOrphanedMessages finalizes interrupted turns at startup, before serving requests.
func (s *Service) ReconcileOrphanedMessages(ctx context.Context) int {
	sessions, err := s.store.ListChatSessions(ctx, "")
	if err != nil {
		slog.Error("List chat sessions for startup recovery", "err", err)
		return 0
	}
	count := 0
	for _, session := range sessions {
		messages, err := s.store.ListChatMessages(ctx, session.ID)
		if err != nil {
			slog.Error("List messages for startup recovery", "sessionId", session.ID, "err", err)
			continue
		}
		for _, msg := range messages {
			if msg.Status != domain.ChatMessageRunning {
				continue
			}
			msg.Status = domain.ChatMessageFailed
			msg.ErrorMessage = "服务重启中断了本次回复，可重新生成。"
			msg.Version++
			for i := range msg.Steps {
				if msg.Steps[i].Status == "running" {
					msg.Steps[i].Status = "error"
				}
			}
			if err := s.store.UpdateChatMessage(ctx, msg); err != nil {
				slog.Error("Recover interrupted chat message", "messageId", msg.ID, "err", err)
				continue
			}
			count++
		}
	}
	return count
}

// SendMessageInput sends a user turn to a Platform Copilot ChatSession.
// Provider & Model can be passed directly from the local CLI/model picker (takes precedence over alias/agent).
type SendMessageInput struct {
	SessionID          string `json:"sessionId"`
	Content            string `json:"content"`
	Provider           string `json:"provider,omitempty"`
	Model              string `json:"model,omitempty"`
	ThinkingLevel      string `json:"thinkingLevel,omitempty"`
	WorkspacePath      string `json:"workspacePath,omitempty"`
	AllowPlatformTools *bool  `json:"allowPlatformTools,omitempty"`
	AgentID            string `json:"agentId,omitempty"`
	ModelAlias         string `json:"modelAlias,omitempty"`
	Async              bool   `json:"async,omitempty"`
}

// SendMessageResult returns the persisted user message and placeholder/completed assistant message.
type SendMessageResult struct {
	Session          domain.ChatSession `json:"session"`
	UserMessage      domain.ChatMessage `json:"userMessage"`
	AssistantMessage domain.ChatMessage `json:"assistantMessage"`
}

// SendMessage executes a Platform Copilot turn (read-only on target code repo, full MCP tools on AgentPlatform) serialized per session.
func (s *Service) SendMessage(ctx context.Context, in SendMessageInput) (SendMessageResult, error) {
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return SendMessageResult{}, fmt.Errorf("消息内容不能为空")
	}

	sess, err := s.store.GetChatSession(ctx, in.SessionID)
	if err != nil {
		return SendMessageResult{}, err
	}
	proj, err := s.store.GetProject(ctx, sess.ProjectID)
	if err != nil {
		return SendMessageResult{}, err
	}

	proj.RepoPath, err = s.chatWorkspace(ctx, proj, in.WorkspacePath)
	if err != nil {
		return SendMessageResult{}, err
	}

	resolved, activeAgent, err := s.resolveChatExecution(ctx, proj, sess, in.Provider, in.Model, in.ThinkingLevel, in.AgentID, in.ModelAlias)
	if err != nil {
		return SendMessageResult{}, err
	}

	turnCtx, release, err := s.acquireSessionLock(ctx, sess.ID, in.Async)
	if err != nil {
		return SendMessageResult{}, err
	}

	priorMsgs, _ := s.store.ListChatMessages(ctx, sess.ID)
	now := time.Now().UTC()

	// Only auto-title when still on default title; use column-level meta update so concurrent edits don't collide.
	var newTitle *string
	if sess.Title == "新对话" || sess.Title == "" {
		t := deriveChatTitle(content)
		newTitle = &t
	}
	alias := resolved.Alias
	var agentPatch *string
	if in.AgentID != "" || (in.ModelAlias != "" && in.AgentID == "") {
		aid := ""
		if activeAgent != nil {
			aid = activeAgent.ID
		}
		agentPatch = &aid
	}
	prevAgentID := sess.AgentID
	if updatedSess, uErr := s.store.UpdateChatSessionMeta(ctx, sess.ID, newTitle, nil, &alias, agentPatch); uErr == nil {
		sess = updatedSess
	}

	userMsg := domain.ChatMessage{
		ID:            uuid.NewString(),
		SessionID:     sess.ID,
		Role:          "user",
		WorkspacePath: proj.RepoPath,
		Content:       content,
		Status:        domain.ChatMessageCompleted,
		Version:       1,
		CreatedAt:     now,
	}

	assistantMsg := domain.ChatMessage{
		ID:         uuid.NewString(),
		SessionID:  sess.ID,
		Role:       "assistant",
		Content:    "",
		Steps:      []domain.ChatStep{},
		ModelAlias: resolved.Alias,
		Provider:   resolved.Spec.Provider,
		Model:      resolved.Spec.Model,
		Status:     domain.ChatMessageRunning,
		Version:    1,
		CreatedAt:  now.Add(time.Millisecond),
	}
	if err := s.store.WithTransaction(ctx, func(tx repo.Store) error {
		if err := tx.CreateChatMessage(ctx, userMsg); err != nil {
			return err
		}
		return tx.CreateChatMessage(ctx, assistantMsg)
	}); err != nil {
		release()
		return SendMessageResult{}, err
	}

	resumeID := ""
	agentChanged := prevAgentID != sess.AgentID
	modelChanged := false
	for i := len(priorMsgs) - 1; i >= 0; i-- {
		m := priorMsgs[i]
		if m.Role == "assistant" && m.Provider != "" {
			if !strings.EqualFold(strings.TrimSpace(m.Provider), strings.TrimSpace(resolved.Spec.Provider)) ||
				strings.TrimSpace(m.Model) != strings.TrimSpace(resolved.Spec.Model) {
				modelChanged = true
			}
			break
		}
	}
	sameWorkspace := false
	for i := len(priorMsgs) - 1; i >= 0; i-- {
		if priorMsgs[i].Role == "user" {
			sameWorkspace = priorMsgs[i].WorkspacePath == proj.RepoPath && proj.RepoPath != ""
			break
		}
	}
	if sameWorkspace && !agentChanged && !modelChanged && sess.CLISessionID != "" && sess.CLIProvider == resolved.Spec.Provider {
		resumeID = sess.CLISessionID
	}

	runTurn := func(execCtx context.Context) domain.ChatMessage {
		return s.executeAssistantTurn(execCtx, release, proj, sess, activeAgent, in.AllowPlatformTools, priorMsgs, content, resolved, resumeID, assistantMsg, nil)
	}

	if in.Async {
		go runTurn(turnCtx)
		return SendMessageResult{
			Session:          sess,
			UserMessage:      userMsg,
			AssistantMessage: assistantMsg,
		}, nil
	}

	finalAssistant := runTurn(turnCtx)
	sess, _ = s.store.GetChatSession(ctx, sess.ID)
	return SendMessageResult{
		Session:          sess,
		UserMessage:      userMsg,
		AssistantMessage: finalAssistant,
	}, nil
}

// RegenerateInput regenerates the latest assistant reply using a fresh CLI session from prior context.
type RegenerateInput struct {
	SessionID          string `json:"sessionId"`
	MessageID          string `json:"messageId,omitempty"`
	Provider           string `json:"provider,omitempty"`
	Model              string `json:"model,omitempty"`
	ThinkingLevel      string `json:"thinkingLevel,omitempty"`
	AllowPlatformTools *bool  `json:"allowPlatformTools,omitempty"`
	AgentID            string `json:"agentId,omitempty"`
	ModelAlias         string `json:"modelAlias,omitempty"`
	Async              bool   `json:"async,omitempty"`
	WorkspacePath      string `json:"workspacePath,omitempty"`
}

// RegenerateLastAssistant shares the per-session lock, verifies the target is still the latest assistant
// message, starts a fresh CLI session from the original user prompt + prior history, and preserves
// the original reply if the regeneration fails or is stopped.
func (s *Service) RegenerateLastAssistant(ctx context.Context, in RegenerateInput) (domain.ChatMessage, error) {
	sess, err := s.store.GetChatSession(ctx, in.SessionID)
	if err != nil {
		return domain.ChatMessage{}, err
	}
	proj, err := s.store.GetProject(ctx, sess.ProjectID)
	if err != nil {
		return domain.ChatMessage{}, err
	}
	resolved, activeAgent, err := s.resolveChatExecution(ctx, proj, sess, in.Provider, in.Model, in.ThinkingLevel, in.AgentID, in.ModelAlias)
	if err != nil {
		return domain.ChatMessage{}, err
	}

	turnCtx, release, err := s.acquireSessionLock(ctx, sess.ID, in.Async)
	if err != nil {
		return domain.ChatMessage{}, err
	}

	msgs, err := s.store.ListChatMessages(ctx, sess.ID)
	if err != nil || len(msgs) < 2 {
		release()
		return domain.ChatMessage{}, fmt.Errorf("当前会话尚无可重新生成的助手回复")
	}

	lastIdx := len(msgs) - 1
	target := msgs[lastIdx]
	if target.Role != "assistant" {
		release()
		return domain.ChatMessage{}, fmt.Errorf("仅支持重新生成最后一条助手回复")
	}
	if in.MessageID != "" && target.ID != in.MessageID {
		release()
		return domain.ChatMessage{}, fmt.Errorf("仅支持重新生成最新一条助手回复（目标消息已不是末条）")
	}

	// Locate the preceding user prompt.
	userIdx := lastIdx - 1
	for userIdx >= 0 && msgs[userIdx].Role != "user" {
		userIdx--
	}
	if userIdx < 0 {
		release()
		return domain.ChatMessage{}, fmt.Errorf("未找到对应的原始用户提问")
	}

	priorHistory := msgs[:userIdx]
	userPrompt := msgs[userIdx].Content
	workspace := strings.TrimSpace(in.WorkspacePath)
	if workspace == "" {
		workspace = msgs[userIdx].WorkspacePath
	}
	proj.RepoPath, err = s.chatWorkspace(ctx, proj, workspace)
	if err != nil {
		release()
		return domain.ChatMessage{}, err
	}
	fallbackBackup := target // preserved if regeneration fails!

	working := target
	working.Content = ""
	working.Steps = []domain.ChatStep{}
	working.Usage = nil
	working.ErrorMessage = ""
	working.ModelAlias = resolved.Alias
	working.Provider = resolved.Spec.Provider
	working.Model = resolved.Spec.Model
	working.Status = domain.ChatMessageRunning
	working.Version = target.Version + 1
	_ = s.store.UpdateChatMessage(ctx, working)

	alias := resolved.Alias
	_, _ = s.store.UpdateChatSessionMeta(ctx, sess.ID, nil, nil, &alias, nil)

	runTurn := func(execCtx context.Context) domain.ChatMessage {
		// Regenerate always starts a fresh CLI session (resumeID = "") so the discarded reply never taints it.
		return s.executeAssistantTurn(execCtx, release, proj, sess, activeAgent, in.AllowPlatformTools, priorHistory, userPrompt, resolved, "", working, &fallbackBackup)
	}

	if in.Async {
		go runTurn(turnCtx)
		return working, nil
	}
	return runTurn(turnCtx), nil
}

// chatWorkspace returns only a configured project root or a workspace recorded on a local project run.
func (s *Service) chatWorkspace(ctx context.Context, proj domain.Project, requested string) (string, error) {
	path := strings.TrimSpace(requested)
	if path == "" {
		path = strings.TrimSpace(proj.RepoPath)
		if path == "" {
			path = strings.TrimSpace(proj.PrimaryGitRepoPath())
		}
		if path == "" {
			return "", nil
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	matches := func(root string) bool {
		if strings.TrimSpace(root) == "" {
			return false
		}
		bound, err := filepath.Abs(strings.TrimSpace(root))
		return err == nil && bound == path
	}
	if matches(proj.RepoPath) {
		return path, nil
	}
	for _, r := range proj.Repos {
		if matches(r.Path) {
			return path, nil
		}
	}
	tasks, err := s.store.ListTasks(ctx, proj.ID)
	if err != nil {
		return "", err
	}
	for _, task := range tasks {
		runs, err := s.store.ListRunsByTask(ctx, task.ID)
		if err != nil {
			return "", err
		}
		for _, run := range runs {
			if run.ProjectID != proj.ID || run.RunnerID != "" {
				continue
			}
			if matches(run.WorkspacePath) {
				return path, nil
			}
			for _, workspace := range run.RepoWorkspaces {
				if matches(workspace.WorkspacePath) {
					return path, nil
				}
			}
		}
	}
	return "", errors.New("所选工作区未绑定到当前项目")
}

func (s *Service) executeAssistantTurn(
	execCtx context.Context,
	release func(),
	proj domain.Project,
	sess domain.ChatSession,
	activeAgent *domain.Agent,
	allowPlatformToolsOverride *bool,
	priorMsgs []domain.ChatMessage,
	userPrompt string,
	resolved runtime.ResolvedModel,
	resumeID string,
	assistantMsg domain.ChatMessage,
	restoreOnFailure *domain.ChatMessage,
) domain.ChatMessage {
	stream := s.sessionStream(sess.ID)
	endTurn := sync.OnceFunc(func() {
		stream.flush = nil
		release()
	})
	defer func() {
		stream.mu.Lock()
		endTurn()
		stream.mu.Unlock()
		if r := recover(); r != nil {
			slog.Error("panic in chat turn", "sessionId", sess.ID, "panic", r)
		}
	}()

	var copilotCfg *runtime.CopilotMCPConfig
	allowPlatformTools := activeAgent == nil || activeAgent.AllowPlatformTools
	if allowPlatformToolsOverride != nil {
		allowPlatformTools = *allowPlatformToolsOverride
	}
	if allowPlatformTools && !strings.EqualFold(strings.TrimSpace(resolved.Spec.Provider), "http-llm") && s.copilotAPIURL != "" && s.mintToken != nil {
		tok, revoke := s.mintToken(sess.ID, proj.ID)
		defer revoke()
		copilotCfg = &runtime.CopilotMCPConfig{
			APIBaseURL: s.copilotAPIURL,
			Token:      tok,
			ProjectID:  proj.ID,
			SessionID:  sess.ID,
		}
	}

	agentsList, _ := s.store.ListAgents(execCtx, proj.ID)
	workflowsList, _ := s.store.ListWorkflowTemplates(execCtx)
	stageSOPs, _ := s.store.ListStageSOPs(execCtx, proj.ID)
	prompt := buildCopilotPrompt(proj, activeAgent, agentsList, workflowsList, stageSOPs, priorMsgs, userPrompt, resumeID != "", copilotCfg != nil)
	var (
		streamed    strings.Builder
		steps       []domain.ChatStep
		stepStartAt = make(map[string]time.Time)
		lastFlushAt = time.Now()
	)
	start := time.Now()

	flushLocked := func() error {
		msg := assistantMsg
		msg.Content = streamed.String()
		msg.Steps = append([]domain.ChatStep(nil), steps...)
		msg.Version++
		if err := s.store.UpdateChatMessage(context.Background(), msg); err != nil {
			return err
		}
		assistantMsg = msg
		stream.snapshotSeq = stream.seq
		lastFlushAt = time.Now()
		return nil
	}
	stream.mu.Lock()
	stream.flush = flushLocked
	stream.mu.Unlock()

	publishLocked := func(ev StreamEvent, forceFlush bool) {
		stream.seq++
		if forceFlush || time.Since(lastFlushAt) >= 350*time.Millisecond {
			if err := flushLocked(); err != nil {
				slog.Error("Persist chat stream", "messageId", assistantMsg.ID, "err", err)
			}
		}
		ev.SessionID, ev.MessageID = sess.ID, assistantMsg.ID
		ev.Seq, ev.Version = stream.seq, assistantMsg.Version
		s.hub.Publish(ev)
	}

	closeOpenThinkingLocked := func(forceFlush bool) {
		for i := range steps {
			if steps[i].Kind == "thinking" && steps[i].Status == "running" {
				steps[i].Status = "done"
				if t0, ok := stepStartAt[steps[i].ID]; ok {
					steps[i].DurationMS = time.Since(t0).Milliseconds()
				}
				stepCopy := steps[i]
				publishLocked(StreamEvent{Type: "step", Step: &stepCopy}, forceFlush)
			}
		}
	}

	res, execErr := s.executor.Execute(execCtx, runtime.ExecuteRequest{
		AttemptID:     assistantMsg.ID,
		ProjectID:     proj.ID,
		WorkspacePath: proj.RepoPath,
		Model:         resolved.Spec,
		Prompt:        prompt,
		GateTool:      "",
		CopilotMCP:    copilotCfg,
		ReadOnly:      true,
		NoCodeAccess:  proj.RepoPath == "",
		ResumeSession: resumeID,
		OnEvent: func(se runtime.StreamEvent) {
			stream.mu.Lock()
			defer stream.mu.Unlock()

			switch se.Type {
			case domain.EventTypeStdout:
				if chunk, ok := se.Payload["content"].(string); ok && chunk != "" {
					closeOpenThinkingLocked(false)
					streamed.WriteString(chunk)
					publishLocked(StreamEvent{Type: "delta", Content: chunk}, false)
				}
			case domain.EventTypeThinking:
				chunk, _ := se.Payload["content"].(string)
				if chunk == "" {
					return
				}
				// Merge consecutive thinking chunks seamlessly without breaking tokens across lines.
				if len(steps) > 0 && steps[len(steps)-1].Kind == "thinking" && steps[len(steps)-1].Status == "running" {
					steps[len(steps)-1].OutputSummary = capRedact(steps[len(steps)-1].OutputSummary+chunk, 8000)
				} else {
					initial := strings.TrimLeft(chunk, "\r\n")
					if strings.TrimSpace(initial) == "" {
						return
					}
					id := uuid.NewString()
					st := domain.ChatStep{
						ID:            id,
						Kind:          "thinking",
						OutputSummary: capRedact(initial, 8000),
						Status:        "running",
						StartedAt:     time.Now().UTC().Format(time.RFC3339),
					}
					stepStartAt[id] = time.Now()
					steps = append(steps, st)
				}
				stepCopy := steps[len(steps)-1]
				publishLocked(StreamEvent{Type: "step", Step: &stepCopy}, false)
			case domain.EventTypeToolCall:
				closeOpenThinkingLocked(false)
				toolName, _ := se.Payload["tool"].(string)
				callID, _ := se.Payload["callId"].(string)
				if callID == "" {
					callID = uuid.NewString()
				}
				inSummary := summarizeToolInput(se.Payload["input"])
				st := domain.ChatStep{
					ID:           callID,
					Kind:         "tool",
					Tool:         toolName,
					CallID:       callID,
					InputSummary: capRedact(inSummary, 1000),
					Status:       "running",
					StartedAt:    time.Now().UTC().Format(time.RFC3339),
				}
				stepStartAt[callID] = time.Now()
				steps = append(steps, st)
				publishLocked(StreamEvent{Type: "step", Step: &st}, true)
			case domain.EventTypeToolResult:
				callID, _ := se.Payload["callId"].(string)
				toolName, _ := se.Payload["tool"].(string)
				outStr, _ := se.Payload["output"].(string)
				cleanedOut, parsedAction := extractPlatformAction(outStr)
				outSummary := capRedact(strings.TrimSpace(cleanedOut), 3000)

				idx := -1
				for i := len(steps) - 1; i >= 0; i-- {
					if steps[i].Kind == "tool" && ((callID != "" && steps[i].CallID == callID) || (callID == "" && steps[i].Tool == toolName && steps[i].Status == "running")) {
						idx = i
						break
					}
				}
				if idx >= 0 {
					steps[idx].OutputSummary = outSummary
					steps[idx].Status = "done"
					if parsedAction != nil {
						steps[idx].Action = parsedAction
					}
					if t0, ok := stepStartAt[steps[idx].CallID]; ok {
						steps[idx].DurationMS = time.Since(t0).Milliseconds()
					}
					stepCopy := steps[idx]
					publishLocked(StreamEvent{Type: "step", Step: &stepCopy}, true)
				}
			}
		},
	})

	stream.mu.Lock()
	defer stream.mu.Unlock()
	for i := range steps {
		if steps[i].Status == "running" {
			steps[i].Status = "done"
			key := steps[i].CallID
			if key == "" {
				key = steps[i].ID
			}
			if t0, ok := stepStartAt[key]; ok && steps[i].DurationMS == 0 {
				steps[i].DurationMS = time.Since(t0).Milliseconds()
			}
		}
	}
	finalSteps := append([]domain.ChatStep(nil), steps...)
	streamedText := strings.TrimSpace(streamed.String())

	durMS := res.DurationMS
	if durMS <= 0 {
		durMS = time.Since(start).Milliseconds()
	}

	finish := func(msg domain.ChatMessage, ev StreamEvent) {
		stream.seq++
		if err := s.store.UpdateChatMessage(context.Background(), msg); err != nil {
			slog.Error("Finalize chat message", "messageId", msg.ID, "err", err)
		} else {
			stream.snapshotSeq = stream.seq
		}
		// Release before the terminal event and cursor are visible to a reconnecting client.
		endTurn()
		ev.SessionID, ev.MessageID = sess.ID, msg.ID
		ev.Seq, ev.Version = stream.seq, msg.Version
		s.hub.Publish(ev)
	}

	if execErr != nil {
		if restoreOnFailure != nil && restoreOnFailure.Content != "" {
			// Preserve original answer when regeneration fails or is stopped!
			restored := *restoreOnFailure
			restored.Version = assistantMsg.Version + 1
			finish(restored, StreamEvent{Type: "error", Error: "重新生成未完成，已保留原回答：" + execErr.Error()})
			return restored
		}
		assistantMsg.Status = domain.ChatMessageFailed
		assistantMsg.ErrorMessage = execErr.Error()
		assistantMsg.DurationMS = durMS
		assistantMsg.Steps = finalSteps
		assistantMsg.Usage = res.Usage
		if streamedText != "" {
			assistantMsg.Content = streamedText
		}
		assistantMsg.Version++
		finish(assistantMsg, StreamEvent{Type: "error", Error: execErr.Error()})
		return assistantMsg
	}

	finalText := strings.TrimSpace(res.RawOutput)
	if finalText == "" {
		finalText = streamedText
	}
	if finalText == "" {
		finalText = "（已完成只读分析，但模型未返回文本输出）"
	}
	assistantMsg.Content = finalText
	assistantMsg.Steps = finalSteps
	assistantMsg.Usage = res.Usage
	assistantMsg.DurationMS = durMS
	assistantMsg.Status = domain.ChatMessageCompleted
	assistantMsg.ErrorMessage = ""
	assistantMsg.Version++

	// Persist provider + sessionId via column-level update (never clobbering title/pinned!).
	if res.SessionID != "" {
		_ = s.store.UpdateChatSessionCLI(context.Background(), sess.ID, resolved.Spec.Provider, res.SessionID)
	}

	finish(assistantMsg, StreamEvent{Type: "done", Content: finalText})
	return assistantMsg
}

// PromoteToTask converts a read-only ChatSession directly into a deterministic SOP Task + Run.
func (s *Service) PromoteToTask(ctx context.Context, sessionID, customTitle, workflowTemplateID string, autoStart bool) (workflow.CreateTaskResult, domain.ChatSession, error) {
	var created workflow.CreateTaskResult
	var sess domain.ChatSession
	var publishCreation func()
	err := s.store.WithTransaction(ctx, func(tx repo.Store) error {
		// GetChatSession locks this session row until the task, run and association commit.
		var err error
		sess, err = tx.GetChatSession(ctx, sessionID)
		if err != nil {
			return err
		}
		if sess.PromotedTaskID != "" {
			created.Task, err = tx.GetTask(ctx, sess.PromotedTaskID)
			if err != nil {
				return err
			}
			runs, err := tx.ListRunsByTask(ctx, created.Task.ID)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				return repo.ErrNotFound
			}
			created.Run = runs[0]
			return nil
		}
		msgs, err := tx.ListChatMessages(ctx, sessionID)
		if err != nil {
			return err
		}
		input := promotionInput(sess, msgs, customTitle, workflowTemplateID)
		input.PreferredMemberID = workflow.PreferredMemberID(ctx)
		input.CreatedBy = input.PreferredMemberID
		created, publishCreation, err = s.engine.CreateTaskAndRunInTransaction(ctx, tx, input)
		if err != nil {
			return err
		}
		sess.PromotedTaskID = created.Task.ID
		sess.UpdatedAt = time.Now().UTC()
		return tx.UpdateChatSession(ctx, sess)
	})
	if err != nil {
		return workflow.CreateTaskResult{}, domain.ChatSession{}, err
	}

	if publishCreation == nil {
		return created, sess, nil
	}
	publishCreation()
	if autoStart && len(created.Run.TemplateSnapshot.Nodes) > 0 {
		entry := created.Run.TemplateSnapshot.Nodes[0]
		if entry.Kind == "implement" {
			_, _ = s.engine.StartAdvanceAsync(ctx, workflow.AdvanceRunInput{
				RunID: created.Run.ID,
				Async: true,
			})
		} else {
			_ = s.engine.StartNodeAsync(workflow.ExecuteNodeInput{
				PreferredMemberID: workflow.PreferredMemberID(ctx),
				RunID:             created.Run.ID,
				NodeKey:           entry.Key,
				TriggeredBy:       "initial",
			})
		}
	}

	return created, sess, nil
}

func promotionInput(sess domain.ChatSession, msgs []domain.ChatMessage, customTitle, workflowTemplateID string) workflow.CreateTaskInput {
	var transcript strings.Builder
	transcript.WriteString("【来源：只读对话助手沉淀上下文】\n")
	if len(msgs) == 0 {
		transcript.WriteString(sess.Title)
	} else {
		for _, m := range msgs {
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
			roleLabel := "用户"
			if m.Role == "assistant" {
				roleLabel = "助手分析"
			}
			content := m.Content
			if len(content) > 2500 {
				content = content[:2500] + "…"
			}
			fmt.Fprintf(&transcript, "\n[%s]\n%s\n", roleLabel, content)
		}
	}

	title := strings.TrimSpace(customTitle)
	if title == "" {
		title = sess.Title
	}
	if title == "" || title == "新对话" {
		for _, m := range msgs {
			if m.Role == "user" && strings.TrimSpace(m.Content) != "" {
				title = deriveChatTitle(m.Content)
				break
			}
		}
	}

	return workflow.CreateTaskInput{
		ProjectID:          sess.ProjectID,
		Title:              title,
		BusinessSymptom:    strings.TrimSpace(transcript.String()),
		WorkflowTemplateID: workflowTemplateID,
		ExternalRef: &domain.ExternalRef{
			Adapter:     "chat_session",
			ExternalID:  sess.ID,
			ExternalKey: title,
		},
	}

}

func (s *Service) resolveChatExecution(
	ctx context.Context,
	proj domain.Project,
	sess domain.ChatSession,
	reqProvider string,
	reqModel string,
	reqThinkingLevel string,
	reqAgentID string,
	reqAlias string,
) (runtime.ResolvedModel, *domain.Agent, error) {
	thinking := strings.TrimSpace(reqThinkingLevel)
	// 1. Direct local CLI provider + model selected from the LoopForge-style CLI/Model picker.
	if p := strings.TrimSpace(reqProvider); p != "" {
		m := strings.TrimSpace(reqModel)
		aliasLabel := p
		if m != "" {
			aliasLabel = p + ":" + m
		}
		return runtime.ResolvedModel{
			Alias: aliasLabel,
			Spec: domain.ModelSpec{
				Provider:      p,
				Model:         m,
				ThinkingLevel: thinking,
				SandboxMode:   "read-only",
			},
		}, nil, nil
	}

	userAliases := runtime.LoadUserAliases(ctx, s.store.GetSetting, workflow.PreferredMemberID(ctx))

	// 2. Explicit modelAlias without explicit agentId overrides the bound agent for ad-hoc model switching.
	agentID := strings.TrimSpace(reqAgentID)
	if agentID == "" && strings.TrimSpace(reqAlias) == "" {
		agentID = strings.TrimSpace(sess.AgentID)
	}
	if agentID != "" {
		ag, err := s.store.GetAgent(ctx, agentID)
		if err == nil && (ag.ProjectID == "" || ag.ProjectID == proj.ID) {
			if alias := ag.EffectiveModelAlias(); alias != "" {
				res, resErr := runtime.ResolveModel(runtime.ModelResolutionInput{
					AttemptOverrideAlias: alias,
					UserDefaultAlias:     userAliases.DefaultAlias,
					UserAliases:          userAliases.Aliases,
					ProjectDefaultAlias:  proj.DefaultModelAlias,
					ProjectAliases:       proj.ModelAliases,
					Global:               s.Aliases(),
				})
				if resErr != nil {
					return runtime.ResolvedModel{}, &ag, fmt.Errorf("Agent %q 引用的模型别名 %q 尚未在本机映射: %w", ag.Name, alias, resErr)
				}
				res.Spec = ag.ApplyToModelSpec(res.Spec)
				if thinking != "" {
					res.Spec.ThinkingLevel = thinking
				}
				return res, &ag, nil
			}
			spec := ag.ToModelSpec()
			if thinking != "" {
				spec.ThinkingLevel = thinking
			}
			return runtime.ResolvedModel{
				Alias: "agent:" + ag.ID,
				Spec:  spec,
			}, &ag, nil
		}
	}
	alias := strings.TrimSpace(reqAlias)
	if alias == "" {
		alias = sess.ModelAlias
	}
	if alias == "" || strings.HasPrefix(alias, "agent:") || strings.Contains(alias, ":") {
		alias = "fast"
	}
	res, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		AttemptOverrideAlias: alias,
		UserDefaultAlias:     userAliases.DefaultAlias,
		UserAliases:          userAliases.Aliases,
		ProjectDefaultAlias:  proj.DefaultModelAlias,
		ProjectAliases:       proj.ModelAliases,
		Global:               s.Aliases(),
	})
	if err == nil && thinking != "" {
		res.Spec.ThinkingLevel = thinking
	}
	return res, nil, err
}

func (s *Service) acquireSessionLock(ctx context.Context, sessionID string, async bool) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.activeTurns[sessionID]; busy || s.deleting[sessionID] {
		return nil, nil, ErrSessionBusy
	}
	if async {
		ctx = context.WithoutCancel(ctx)
	}
	turnCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	turn := activeTurn{cancel: cancel, done: make(chan struct{})}
	s.activeTurns[sessionID] = turn
	return turnCtx, func() {
		cancel()
		s.mu.Lock()
		delete(s.activeTurns, sessionID)
		close(turn.done)
		s.mu.Unlock()
	}, nil
}

func extractPlatformAction(raw string) (string, *domain.PlatformAction) {
	const marker = "__PLATFORM_ACTION__:"
	idx := strings.Index(raw, marker)
	if idx < 0 {
		return raw, nil
	}
	before := strings.TrimSpace(raw[:idx])
	jsonPart := strings.TrimSpace(raw[idx+len(marker):])
	// Trim any trailing closing quotes/newlines if wrapped by CLI JSON output.
	if nl := strings.IndexByte(jsonPart, '\n'); nl >= 0 {
		jsonPart = strings.TrimSpace(jsonPart[:nl])
	}
	var act domain.PlatformAction
	if err := json.Unmarshal([]byte(jsonPart), &act); err != nil || act.Title == "" {
		return raw, nil
	}
	return before, &act
}

func buildCopilotPrompt(
	proj domain.Project,
	activeAgent *domain.Agent,
	agents []domain.Agent,
	workflows []domain.WorkflowTemplate,
	stageSOPs []domain.StageSOP,
	history []domain.ChatMessage,
	userMessage string,
	usingCLIResume bool,
	hasCopilotMCP bool,
) string {
	var b strings.Builder
	if activeAgent != nil {
		fmt.Fprintf(&b, "你是 AgentPlatform 研发平台中的 **%s**（当前项目：%s，仓库：%s）。\n", activeAgent.Name, proj.Name, proj.RepoPath)
		if strings.TrimSpace(activeAgent.SystemPrompt) != "" {
			fmt.Fprintf(&b, "角色设定：%s\n\n", strings.TrimSpace(activeAgent.SystemPrompt))
		}
	} else {
		fmt.Fprintf(&b, "你是 **AgentPlatform 研发平台编排助手（Platform Copilot）**，当前绑定项目：%s（仓库：%s）。\n\n", proj.Name, proj.RepoPath)
	}

	b.WriteString("## 你的定位与能力边界\n")
	if proj.RepoPath == "" {
		b.WriteString("1. 当前项目尚未绑定仓库，本轮仅使用对话和平台上下文。\n")
	} else {
		b.WriteString("1. **代码仓库安全只读**：你可以自由阅读、检索代码库、梳理调用链和诊断问题，但严禁直接修改本机代码文件；真正的代码修改一律通过创建 SOP 需求任务在隔离 Git Worktree 中完成。\n")
	}
	if hasCopilotMCP {
		b.WriteString("2. **研发平台全权编排（内置 `agentplatform-copilot` MCP 工具）**：你**不是**只读问答机器人！你拥有直接操作 AgentPlatform 平台的原生 MCP 工具，当用户需要时应主动调用对应工具直接落地，而不是只口头建议：\n")
		b.WriteString("   - **项目管理**：`project_list`、`project_git_status`、`project_create`、`project_update`\n")
		b.WriteString("   - **Agent 角色管理**：`runtime_providers`（探测本机 CLI）、`agent_list`、`agent_create`（创建项目专属或全局 Agent）、`agent_update`\n")
		b.WriteString("   - **阶段子 SOP / 开发模板（L2，推荐用于定制领域流程）**：`stage_sop_list`、`stage_sop_upsert`（创建或更新 `clarify`/`plan`/`implement` 阶段模板、`backend-dev`/`frontend-dev` 等领域子 SOP 或 `_final_gate`，无需也不包含外层澄清/方案/验收节点，保存后自动展示在「研发流程」页面并供技术方案阶段调用）、`stage_sop_delete`\n")
		b.WriteString("   - **宏观四阶段交付流（L1）**：`workflow_list`、`workflow_get`、`workflow_create`、`workflow_update`（仅用于必须包含 `clarify → plan → implement → accept` 四阶段的宏观交付流，不要用来建子 SOP）\n")
		b.WriteString("   - **需求与 Run 协作**：`task_list`、`task_create`（直接建单并启动 SOP 首节点）、`run_advance`、`run_return_to_implement`、`run_diff`\n")
		b.WriteString("   - **知识飞轮**：按需使用 `knowledge_search` → `knowledge_read` 检索并引用知识 ID，发现过时或冲突使用 `knowledge_flag`，通过 `knowledge_create` 提交待采纳候选\n")
	}
	b.WriteString("3. 使用清晰精炼的 **GitHub 风格 Markdown** 回复；若调用了平台工具创建或更新了实体，简明汇报结果即可，界面会自动渲染可点击的实体卡片。\n\n")

	if len(agents) > 0 || len(workflows) > 0 {
		b.WriteString("## 当前平台状态快照\n")
		if len(workflows) > 0 {
			var wfNames []string
			for _, w := range workflows {
				if w.ProjectID == "" || w.ProjectID == proj.ID {
					scope := "全局"
					if w.ProjectID != "" {
						scope = "项目专属"
					}
					wfNames = append(wfNames, fmt.Sprintf("`%s`(%s/%s)", w.ID, w.Name, scope))
				}
			}
			if len(wfNames) > 0 {
				fmt.Fprintf(&b, "- **可用 SOP 流程**：%s（项目默认：`%s`）\n", strings.Join(wfNames, "、"), proj.DefaultWorkflowID)
			}
		}
		if len(stageSOPs) > 0 {
			var subNames []string
			for _, sop := range stageSOPs {
				if sop.ProjectID != proj.ID {
					continue
				}
				label := fmt.Sprintf("`%s/%s`(%s", sop.StageKey, sop.EffectiveSOPKey(), sop.Name)
				if sop.TargetRepo != "" {
					label += " · " + sop.TargetRepo
				}
				label += ")"
				subNames = append(subNames, label)
			}
			if len(subNames) > 0 {
				fmt.Fprintf(&b, "- **当前项目阶段 SOP / 子模板**：%s\n", strings.Join(subNames, "、"))
			}
		}
		if len(agents) > 0 {
			var agNames []string
			for _, a := range agents {
				slot := a.EffectiveModelAlias()
				if slot == "" {
					slot = a.Provider
				}
				agNames = append(agNames, fmt.Sprintf("`%s`(%s · 槽位:%s)", a.ID, a.Name, slot))
			}
			fmt.Fprintf(&b, "- **可用 Agent 角色**：%s\n", strings.Join(agNames, "、"))
		}
		b.WriteString("\n")
	}

	if !usingCLIResume && len(history) > 0 {
		b.WriteString("## 历史对话上下文\n")
		start := 0
		if len(history) > 12 {
			start = len(history) - 12
		}
		for _, m := range history[start:] {
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
			label := "用户"
			if m.Role == "assistant" {
				label = "助手"
			}
			body := m.Content
			if len(body) > 1800 {
				body = body[:1800] + "…"
			}
			fmt.Fprintf(&b, "- [%s]: %s\n", label, body)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "## 用户当前诉求\n%s\n", userMessage)
	return b.String()
}

func summarizeToolInput(input any) string {
	if input == nil {
		return ""
	}
	if m, ok := input.(map[string]any); ok {
		for _, k := range []string{"file_path", "path", "pattern", "command", "query", "glob"} {
			if v, exists := m[k]; exists && v != nil {
				s := strings.TrimSpace(fmt.Sprint(v))
				if s != "" {
					return fmt.Sprintf("%s: %s", k, s)
				}
			}
		}
		raw, _ := json.Marshal(m)
		return string(raw)
	}
	return fmt.Sprint(input)
}

var secretRedactRe = regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password|authorization)\s*([:=])\s*["']?[^\s"',;]{6,}["']?`)

func capRedact(s string, maxLen int) string {
	s = secretRedactRe.ReplaceAllString(s, "$1$2***")
	if len(s) > maxLen {
		return s[:maxLen] + "…"
	}
	return s
}

func deriveChatTitle(text string) string {
	line := strings.Split(strings.TrimSpace(text), "\n")[0]
	runes := []rune(strings.TrimSpace(line))
	if len(runes) > 32 {
		return string(runes[:32]) + "…"
	}
	if len(runes) == 0 {
		return "新对话"
	}
	return string(runes)
}
