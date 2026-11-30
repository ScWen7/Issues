package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

type analyticsUsageTotals struct {
	input      int64
	output     int64
	cacheRead  int64
	cacheWrite int64
	costTicks  int64
}

func (u analyticsUsageTotals) tokens() int64 {
	return u.input + u.output + u.cacheRead + u.cacheWrite
}

func (u analyticsUsageTotals) empty() bool {
	return u.input == 0 && u.output == 0 && u.cacheRead == 0 && u.cacheWrite == 0 && u.costTicks == 0
}

func addTokenUsage(dst *analyticsUsageTotals, usage map[string]domain.TokenUsage) {
	for _, item := range usage {
		dst.input += item.InputTokens
		dst.output += item.OutputTokens
		dst.cacheRead += item.CacheReadTokens
		dst.cacheWrite += item.CacheWriteTokens
		dst.costTicks += item.CostUSDTicks
	}
}

func addOneTokenUsage(dst *analyticsUsageTotals, usage domain.TokenUsage) {
	dst.input += usage.InputTokens
	dst.output += usage.OutputTokens
	dst.cacheRead += usage.CacheReadTokens
	dst.cacheWrite += usage.CacheWriteTokens
	dst.costTicks += usage.CostUSDTicks
}

type analyticsBreakdownAcc struct {
	item  domain.AnalyticsBreakdown
	tasks map[string]bool
	runs  map[string]bool
}

func ensureAnalyticsBreakdown(m map[string]*analyticsBreakdownAcc, key, name string) *analyticsBreakdownAcc {
	if key == "" {
		key = "unknown"
	}
	if name == "" {
		name = key
	}
	acc := m[key]
	if acc == nil {
		acc = &analyticsBreakdownAcc{
			item:  domain.AnalyticsBreakdown{Key: key, Name: name},
			tasks: map[string]bool{},
			runs:  map[string]bool{},
		}
		m[key] = acc
	}
	if acc.item.Name == "" || acc.item.Name == acc.item.Key {
		acc.item.Name = name
	}
	return acc
}

func (a *analyticsBreakdownAcc) addUsage(u analyticsUsageTotals) {
	a.item.Tokens += u.tokens()
	a.item.InputTokens += u.input
	a.item.OutputTokens += u.output
	a.item.CacheReadTokens += u.cacheRead
	a.item.CacheWriteTokens += u.cacheWrite
	a.item.CostUSDTicks += u.costTicks
	if u.tokens() > 0 && u.costTicks == 0 {
		a.item.CostUnknownRuns++
	}
}

func finalizeAnalyticsBreakdowns(m map[string]*analyticsBreakdownAcc) []domain.AnalyticsBreakdown {
	out := make([]domain.AnalyticsBreakdown, 0, len(m))
	for _, acc := range m {
		acc.item.Tasks = len(acc.tasks)
		acc.item.Runs = len(acc.runs)
		out = append(out, acc.item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tokens != out[j].Tokens {
			return out[i].Tokens > out[j].Tokens
		}
		if out[i].Runs != out[j].Runs {
			return out[i].Runs > out[j].Runs
		}
		return out[i].Name < out[j].Name
	})
	return out
}

type analyticsFailureAcc struct {
	code    string
	nodes   map[string]bool
	count   int
	latest  time.Time
	latestT time.Time
}

type analyticsRunAggregate struct {
	trace      domain.AnalyticsRunTrace
	usage      analyticsUsageTotals
	eventCount int
}

func normalizeAnalyticsGrain(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "day":
		return "day"
	case "week":
		return "week"
	case "month", "all", "":
		return "month"
	default:
		return "month"
	}
}

func analyticsBucketKey(at time.Time, grain string) string {
	local := at.Local()
	switch grain {
	case "day":
		return local.Format("2006-01-02")
	case "week":
		year, week := local.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", year, week)
	default:
		return local.Format("2006-01")
	}
}

func analyticsTrendPoint(points map[string]*domain.AnalyticsTrendPoint, key string) *domain.AnalyticsTrendPoint {
	p := points[key]
	if p == nil {
		p = &domain.AnalyticsTrendPoint{Date: key}
		points[key] = p
	}
	return p
}

func percentileInt64(values []int64, pct float64) int64 {
	list := make([]int64, 0, len(values))
	for _, v := range values {
		if v > 0 {
			list = append(list, v)
		}
	}
	if len(list) == 0 {
		return 0
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	idx := int((float64(len(list)-1) * pct) + 0.5)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(list) {
		idx = len(list) - 1
	}
	return list[idx]
}

func averageInt64(values []int64) int64 {
	var sum int64
	var n int64
	for _, v := range values {
		if v > 0 {
			sum += v
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

var analyticsNonzeroExitRe = regexp.MustCompile(`(?i)exit code:\s*[1-9][0-9]*`)

func analyticsToolResultFailed(payload string) bool {
	lower := strings.ToLower(payload)
	return analyticsNonzeroExitRe.MatchString(lower) ||
		strings.Contains(lower, `"is_error":true`) ||
		strings.Contains(lower, `"status":"error"`) ||
		strings.Contains(lower, `"status":"failed"`)
}

func analyticsFailureCode(msg string) string {
	code := strings.Join(strings.Fields(strings.TrimSpace(msg)), " ")
	if code == "" {
		code = "执行失败（未记录错误细节）"
	}
	runes := []rune(code)
	if len(runes) > 96 {
		code = string(runes[:96]) + "…"
	}
	return code
}

func analyticsIsActiveRun(status domain.RunStatus) bool {
	switch status {
	case domain.RunStatusPending, domain.RunStatusRunning, domain.RunStatusWaitingHuman, domain.RunStatusReadyForAccept:
		return true
	default:
		return false
	}
}

func analyticsIsActiveTask(status domain.TaskStatus) bool {
	switch status {
	case domain.TaskStatusAccepted, domain.TaskStatusRejected, domain.TaskStatusCancelled:
		return false
	default:
		return true
	}
}

func copyAnalyticsTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

func (s *Server) handleGetAnalytics(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectId"))
	grain := normalizeAnalyticsGrain(r.URL.Query().Get("grain"))
	resp, err := s.buildAnalytics(r.Context(), projectID, grain)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) buildAnalytics(ctx context.Context, projectID, grain string) (domain.AnalyticsResponse, error) {
	now := time.Now()
	tasks, err := s.store.ListTasks(ctx, projectID)
	if err != nil {
		return domain.AnalyticsResponse{}, err
	}
	sessions, err := s.store.ListChatSessions(ctx, projectID)
	if err != nil {
		return domain.AnalyticsResponse{}, err
	}

	resp := domain.AnalyticsResponse{
		ProjectID:   projectID,
		Grain:       grain,
		GeneratedAt: now.UTC(),
		Trend:       []domain.AnalyticsTrendPoint{},
		Workflows:   []domain.AnalyticsBreakdown{},
		Models:      []domain.AnalyticsBreakdown{},
		Nodes:       []domain.AnalyticsBreakdown{},
		Channels:    []domain.AnalyticsBreakdown{},
		Failures:    []domain.AnalyticsFailureGroup{},
		RunTraces:   []domain.AnalyticsRunTrace{},
	}

	trendPoints := map[string]*domain.AnalyticsTrendPoint{}
	trendTasks := map[string]map[string]bool{}
	workflowAccs := map[string]*analyticsBreakdownAcc{}
	modelAccs := map[string]*analyticsBreakdownAcc{}
	nodeAccs := map[string]*analyticsBreakdownAcc{}
	failureAccs := map[string]*analyticsFailureAcc{}
	runAggs := map[string]analyticsRunAggregate{}
	uniqueTasks := map[string]bool{}
	execDurations := []int64{}
	endToEndDurations := []int64{}
	deliveryExecDurations := []int64{}

	for _, task := range tasks {
		runs, err := s.store.ListRunsByTask(ctx, task.ID)
		if err != nil {
			return resp, err
		}
		receipts, err := s.store.ListDeliveryReceiptsByTask(ctx, task.ID)
		if err != nil {
			return resp, err
		}
		decisions, err := s.store.ListAcceptanceDecisionsByTask(ctx, task.ID)
		if err != nil {
			return resp, err
		}
		breakpoints, err := s.store.ListBreakpointEvents(ctx, task.ID)
		if err != nil {
			return resp, err
		}

		sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.Before(runs[j].CreatedAt) })
		item := domain.AnalyticsDeliveryItem{
			TaskID:           task.ID,
			Title:            task.Title,
			Status:           string(task.Status),
			CreatedAt:        task.CreatedAt,
			UpdatedAt:        task.UpdatedAt,
			ReadyForAcceptAt: copyAnalyticsTime(task.ReadyForAcceptAt),
			AcceptedAt:       copyAnalyticsTime(task.AcceptedAt),
			RunCount:         len(runs),
			ReceiptCount:     len(receipts),
			DecisionCount:    len(decisions),
			Accepted:         task.Status == domain.TaskStatusAccepted || task.AcceptedAt != nil,
		}

		breakpointCountByRun := map[string]int{}
		reworkBreakpoints := 0
		for _, bp := range breakpoints {
			switch bp.Kind {
			case domain.BreakpointRework, domain.BreakpointStaleEvidence, domain.BreakpointGateRetry, domain.BreakpointCheckerFail, domain.BreakpointAcceptanceReject:
				reworkBreakpoints++
				if bp.RunID != "" {
					breakpointCountByRun[bp.RunID]++
				}
			}
		}
		item.ReworkCount = reworkBreakpoints

		for _, receipt := range receipts {
			resp.Delivery.Receipts++
			if receipt.Stale {
				resp.Delivery.StaleReceipts++
				item.StaleReceiptCount++
			}
		}
		var lastDecision *domain.AcceptanceDecision
		for idx := range decisions {
			decision := &decisions[idx]
			resp.Delivery.AcceptanceDecisions++
			if decision.Outcome == domain.AcceptanceOutcomeAccepted {
				resp.Delivery.AcceptedDecisions++
			} else if decision.Outcome == domain.AcceptanceOutcomeRejected {
				resp.Delivery.RejectedDecisions++
			}
			if lastDecision == nil || decision.CreatedAt.After(lastDecision.CreatedAt) {
				lastDecision = decision
			}
		}
		if lastDecision != nil {
			item.LastDecisionOutcome = string(lastDecision.Outcome)
			item.LastDecisionAt = copyAnalyticsTime(&lastDecision.CreatedAt)
			item.LastDecisionReason = lastDecision.Reason
		}

		var latestRun *domain.Run
		var firstRunAt time.Time
		var lastRunEnd time.Time
		for runIdx := range runs {
			run := runs[runIdx]
			if latestRun == nil || run.CreatedAt.After(latestRun.CreatedAt) {
				runCopy := run
				latestRun = &runCopy
			}
			if firstRunAt.IsZero() || run.CreatedAt.Before(firstRunAt) {
				firstRunAt = run.CreatedAt
			}
			if run.CompletedAt != nil && run.CompletedAt.After(lastRunEnd) {
				lastRunEnd = *run.CompletedAt
			}

			attempts, err := s.store.ListNodeAttempts(ctx, run.ID)
			if err != nil {
				return resp, err
			}
			gates, err := s.store.ListHumanGatesByRun(ctx, run.ID)
			if err != nil {
				return resp, err
			}
			events, err := s.store.ListRunEvents(ctx, run.ID, 0)
			if err != nil {
				return resp, err
			}

			usage := analyticsUsageTotals{}
			execMS := int64(0)
			staleAttempts := 0
			errorNode := ""
			errorMessage := ""
			for _, attempt := range attempts {
				resp.Coverage.AttemptsTotal++
				attemptUsage := analyticsUsageTotals{}
				addTokenUsage(&attemptUsage, attempt.Usage)
				if !attemptUsage.empty() {
					resp.Coverage.AttemptsWithUsage++
				}
				addTokenUsage(&usage, attempt.Usage)
				execMS += attempt.DurationMS
				if attempt.Stale {
					staleAttempts++
				}
				if errorMessage == "" && (attempt.Status == domain.NodeStatusFailed || strings.TrimSpace(attempt.ErrorMessage) != "") {
					errorNode = attempt.NodeKey
					errorMessage = analyticsFailureCode(attempt.ErrorMessage)
				}
				if strings.TrimSpace(attempt.ErrorMessage) != "" || attempt.Status == domain.NodeStatusFailed {
					code := analyticsFailureCode(attempt.ErrorMessage)
					fa := failureAccs[code]
					if fa == nil {
						fa = &analyticsFailureAcc{code: code, nodes: map[string]bool{}}
						failureAccs[code] = fa
					}
					fa.count++
					if attempt.NodeKey != "" {
						fa.nodes[attempt.NodeKey] = true
					}
					at := attempt.StartedAt
					if attempt.FinishedAt != nil {
						at = *attempt.FinishedAt
					}
					if at.After(fa.latest) {
						fa.latest = at
					}
				}

				nodeName := attempt.NodeKey
				if spec, ok := run.TemplateSnapshot.NodeByKey(attempt.NodeKey); ok && spec.Name != "" {
					nodeName = spec.Name
				}
				nodeAcc := ensureAnalyticsBreakdown(nodeAccs, attempt.NodeKey, nodeName)
				nodeAcc.addUsage(attemptUsage)
				nodeAcc.item.DurationMS += attempt.DurationMS
				nodeAcc.tasks[task.ID] = true
				nodeAcc.runs[run.ID] = true
				switch attempt.Status {
				case domain.NodeStatusSucceeded:
					nodeAcc.item.Succeeded++
				case domain.NodeStatusFailed:
					nodeAcc.item.Failed++
				}

				for modelName, modelUsage := range attempt.Usage {
					key := strings.TrimSpace(modelName)
					if key == "" {
						key = strings.TrimSpace(attempt.ResolvedModel)
					}
					if key == "" {
						key = "未上报模型"
					}
					modelAcc := ensureAnalyticsBreakdown(modelAccs, key, key)
					one := analyticsUsageTotals{}
					addOneTokenUsage(&one, modelUsage)
					modelAcc.addUsage(one)
					modelAcc.tasks[task.ID] = true
					modelAcc.runs[run.ID] = true
				}
			}

			humanInterventions := 0
			for _, gate := range gates {
				resp.Coverage.HumanGates++
				if gate.Status == domain.HumanGateResolved {
					humanInterventions++
				}
			}

			toolOK := 0
			toolFailed := 0
			for _, ev := range events {
				if ev.Type != domain.EventTypeToolResult {
					continue
				}
				resp.Coverage.ToolResultEvents++
				if analyticsToolResultFailed(ev.PayloadJSON) {
					toolFailed++
				} else {
					toolOK++
				}
			}

			durationMS := int64(0)
			if run.CompletedAt != nil && run.CompletedAt.After(run.CreatedAt) {
				durationMS = run.CompletedAt.Sub(run.CreatedAt).Milliseconds()
			} else if analyticsIsActiveRun(run.Status) && run.CreatedAt.Before(now) {
				durationMS = now.Sub(run.CreatedAt).Milliseconds()
			}
			workflowName := run.TemplateSnapshot.Name
			if workflowName == "" {
				workflowName = run.WorkflowTemplateID
			}
			if workflowName == "" {
				workflowName = "未命名 SOP"
			}
			trace := domain.AnalyticsRunTrace{
				RunID:               run.ID,
				TaskID:              task.ID,
				TaskTitle:           task.Title,
				WorkflowTemplateID:  run.WorkflowTemplateID,
				WorkflowName:        workflowName,
				Status:              string(run.Status),
				CreatedAt:           run.CreatedAt,
				CompletedAt:         copyAnalyticsTime(run.CompletedAt),
				DurationMS:          durationMS,
				ExecutionDurationMS: execMS,
				Tokens:              usage.tokens(),
				InputTokens:         usage.input,
				OutputTokens:        usage.output,
				CacheReadTokens:     usage.cacheRead,
				CacheWriteTokens:    usage.cacheWrite,
				CostUSDTicks:        usage.costTicks,
				CostKnown:           usage.costTicks > 0,
				AttemptCount:        len(attempts),
				StaleAttempts:       staleAttempts,
				ReworkCount:         breakpointCountByRun[run.ID],
				HumanInterventions:  humanInterventions,
				ToolCallsSucceeded:  toolOK,
				ToolCallsFailed:     toolFailed,
				ErrorNodeKey:        errorNode,
				ErrorMessage:        errorMessage,
			}
			resp.RunTraces = append(resp.RunTraces, trace)
			runAggs[run.ID] = analyticsRunAggregate{trace: trace, usage: usage, eventCount: len(events)}

			resp.Summary.TotalRuns++
			uniqueTasks[task.ID] = true
			resp.Coverage.RunsTotal++
			if usage.tokens() > 0 {
				resp.Coverage.RunsWithUsage++
			} else {
				resp.Coverage.RunsMissingUsage++
			}
			if usage.costTicks > 0 {
				resp.Coverage.CostReportedRuns++
			} else if usage.tokens() > 0 {
				resp.Summary.CostUnknownRuns++
			}
			if analyticsIsActiveRun(run.Status) {
				resp.Summary.ActiveRuns++
			}
			if run.Status == domain.RunStatusWaitingHuman || run.Status == domain.RunStatusReadyForAccept {
				resp.Summary.WaitingRuns++
			}
			succeeded := run.Status == domain.RunStatusCompleted
			switch run.Status {
			case domain.RunStatusCompleted:
				resp.Summary.CompletedRuns++
			case domain.RunStatusFailed:
				resp.Summary.FailedRuns++
			case domain.RunStatusCancelled:
				resp.Summary.CancelledRuns++
			}
			if trace.ReworkCount > 0 {
				resp.Summary.ReworkedRuns++
			}
			resp.Summary.SopTokens += usage.tokens()
			resp.Summary.InputTokens += usage.input
			resp.Summary.OutputTokens += usage.output
			resp.Summary.CacheReadTokens += usage.cacheRead
			resp.Summary.CacheWriteTokens += usage.cacheWrite
			resp.Summary.CostUSDTicks += usage.costTicks
			resp.Summary.ToolCallsObserved += toolOK + toolFailed
			resp.Summary.ToolCallsSucceeded += toolOK
			resp.Summary.ToolCallsFailed += toolFailed
			resp.Summary.HumanInterventions += humanInterventions
			if len(events) > 0 || len(attempts) > 0 {
				resp.Summary.CoveredRuns++
				if succeeded {
					resp.Summary.CoveredSucceededRuns++
					if humanInterventions == 0 {
						resp.Summary.AutomatedSucceededRuns++
					}
				}
			}
			if execMS > 0 {
				execDurations = append(execDurations, execMS)
				deliveryExecDurations = append(deliveryExecDurations, execMS)
			}

			bucket := analyticsBucketKey(run.CreatedAt, grain)
			point := analyticsTrendPoint(trendPoints, bucket)
			point.Runs++
			if trendTasks[bucket] == nil {
				trendTasks[bucket] = map[string]bool{}
			}
			trendTasks[bucket][task.ID] = true
			if succeeded {
				point.Succeeded++
			} else if run.Status == domain.RunStatusFailed {
				point.Failed++
			} else if run.Status == domain.RunStatusCancelled {
				point.Cancelled++
			}
			point.SopTokens += usage.tokens()
			point.InputTokens += usage.input
			point.OutputTokens += usage.output
			point.CacheReadTokens += usage.cacheRead
			point.CacheWriteTokens += usage.cacheWrite
			point.CostUSDTicks += usage.costTicks
			if usage.tokens() > 0 && usage.costTicks == 0 {
				point.CostUnknownRuns++
			}

			workflowKey := run.WorkflowTemplateID
			if workflowKey == "" {
				workflowKey = run.TemplateSnapshot.ID
			}
			workflowAcc := ensureAnalyticsBreakdown(workflowAccs, workflowKey, workflowName)
			workflowAcc.addUsage(usage)
			workflowAcc.tasks[task.ID] = true
			workflowAcc.runs[run.ID] = true
			workflowAcc.item.DurationMS += execMS
			if succeeded {
				workflowAcc.item.Succeeded++
			} else if run.Status == domain.RunStatusFailed {
				workflowAcc.item.Failed++
			}
		}

		if latestRun != nil {
			item.LatestRunID = latestRun.ID
			item.LatestRunStatus = string(latestRun.Status)
			item.WorkflowName = latestRun.TemplateSnapshot.Name
			if item.WorkflowName == "" {
				item.WorkflowName = latestRun.WorkflowTemplateID
			}
		}
		for _, run := range runs {
			if agg, ok := runAggs[run.ID]; ok {
				item.Tokens += agg.usage.tokens()
				item.CostUSDTicks += agg.usage.costTicks
				item.ExecutionDurationMS += agg.trace.ExecutionDurationMS
			}
		}
		item.CostKnown = item.CostUSDTicks > 0
		if item.Accepted && task.AcceptedAt != nil && task.AcceptedAt.After(task.CreatedAt) {
			item.EndToEndMS = task.AcceptedAt.Sub(task.CreatedAt).Milliseconds()
		} else if latestRun != nil && latestRun.CompletedAt != nil && latestRun.CompletedAt.After(latestRun.CreatedAt) {
			item.EndToEndMS = latestRun.CompletedAt.Sub(latestRun.CreatedAt).Milliseconds()
		} else if !firstRunAt.IsZero() && !lastRunEnd.IsZero() && lastRunEnd.After(firstRunAt) {
			item.EndToEndMS = lastRunEnd.Sub(firstRunAt).Milliseconds()
		}
		if item.EndToEndMS > 0 {
			endToEndDurations = append(endToEndDurations, item.EndToEndMS)
		}
		resp.Delivery.Items = append(resp.Delivery.Items, item)
	}

	chatStats := domain.AnalyticsChatStats{Models: []domain.AnalyticsBreakdown{}, Recent: []domain.AnalyticsChatTrace{}}
	chatModelAccs := map[string]*analyticsBreakdownAcc{}
	chatDurations := []int64{}
	for _, session := range sessions {
		chatStats.Sessions++
		if strings.TrimSpace(session.PromotedTaskID) != "" {
			chatStats.PromotedTasks++
		}
		sessionBucket := analyticsBucketKey(session.CreatedAt, grain)
		analyticsTrendPoint(trendPoints, sessionBucket).ChatSessions++

		messages, err := s.store.ListChatMessages(ctx, session.ID)
		if err != nil {
			return resp, err
		}
		for _, msg := range messages {
			chatStats.Messages++
			if msg.Role != "assistant" {
				continue
			}
			chatStats.AssistantMessages++
			if msg.Status == domain.ChatMessageFailed {
				chatStats.FailedMessages++
			}
			usage := analyticsUsageTotals{}
			addTokenUsage(&usage, msg.Usage)
			if usage.empty() {
				resp.Coverage.ChatMessagesMissingUsage++
			} else {
				resp.Coverage.ChatMessagesWithUsage++
			}
			resp.Coverage.ChatAssistantMessages++
			chatStats.Tokens += usage.tokens()
			chatStats.InputTokens += usage.input
			chatStats.OutputTokens += usage.output
			chatStats.CacheReadTokens += usage.cacheRead
			chatStats.CacheWriteTokens += usage.cacheWrite
			chatStats.CostUSDTicks += usage.costTicks
			if usage.tokens() > 0 && usage.costTicks == 0 {
				chatStats.CostUnknownMessages++
			}
			if msg.DurationMS > 0 {
				chatDurations = append(chatDurations, msg.DurationMS)
			}

			modelName := strings.TrimSpace(msg.Model)
			if modelName == "" {
				for key := range msg.Usage {
					modelName = key
					break
				}
			}
			if modelName == "" {
				modelName = "未上报模型"
			}
			chatModelAcc := ensureAnalyticsBreakdown(chatModelAccs, modelName, modelName)
			chatModelAcc.addUsage(usage)

			trace := domain.AnalyticsChatTrace{
				SessionID:        session.ID,
				SessionTitle:     session.Title,
				MessageID:        msg.ID,
				PromotedTaskID:   session.PromotedTaskID,
				Provider:         msg.Provider,
				Model:            modelName,
				Status:           string(msg.Status),
				CreatedAt:        msg.CreatedAt,
				DurationMS:       msg.DurationMS,
				Tokens:           usage.tokens(),
				InputTokens:      usage.input,
				OutputTokens:     usage.output,
				CacheReadTokens:  usage.cacheRead,
				CacheWriteTokens: usage.cacheWrite,
				CostUSDTicks:     usage.costTicks,
				CostKnown:        usage.costTicks > 0,
				ErrorMessage:     msg.ErrorMessage,
			}
			chatStats.Recent = append(chatStats.Recent, trace)

			bucket := analyticsBucketKey(msg.CreatedAt, grain)
			point := analyticsTrendPoint(trendPoints, bucket)
			point.ChatMessages++
			point.ChatTokens += usage.tokens()
			point.InputTokens += usage.input
			point.OutputTokens += usage.output
			point.CacheReadTokens += usage.cacheRead
			point.CacheWriteTokens += usage.cacheWrite
			point.CostUSDTicks += usage.costTicks
		}
	}
	chatStats.AverageDurationMS = averageInt64(chatDurations)
	chatStats.Models = finalizeAnalyticsBreakdowns(chatModelAccs)
	sort.Slice(chatStats.Recent, func(i, j int) bool { return chatStats.Recent[i].CreatedAt.After(chatStats.Recent[j].CreatedAt) })
	resp.Chat = chatStats

	resp.Summary.ChatTokens = chatStats.Tokens
	resp.Summary.TotalTokens = resp.Summary.SopTokens + chatStats.Tokens
	resp.Summary.InputTokens += chatStats.InputTokens
	resp.Summary.OutputTokens += chatStats.OutputTokens
	resp.Summary.CacheReadTokens += chatStats.CacheReadTokens
	resp.Summary.CacheWriteTokens += chatStats.CacheWriteTokens
	resp.Summary.CostUSDTicks += chatStats.CostUSDTicks
	resp.Summary.UniqueTasks = len(uniqueTasks)
	if resp.Summary.UniqueTasks > 0 {
		resp.Summary.RunsPerTask = float64(resp.Summary.TotalRuns) / float64(resp.Summary.UniqueTasks)
	}
	if resp.Summary.TotalRuns > 0 {
		resp.Summary.AverageTokensPerRun = float64(resp.Summary.SopTokens) / float64(resp.Summary.TotalRuns)
	}
	if resp.Summary.ToolCallsObserved > 0 {
		resp.Summary.ToolSuccessRate = float64(resp.Summary.ToolCallsSucceeded) * 100 / float64(resp.Summary.ToolCallsObserved)
	}
	if resp.Summary.CoveredRuns > 0 {
		resp.Summary.AverageHumanInterventions = float64(resp.Summary.HumanInterventions) / float64(resp.Summary.CoveredRuns)
	}
	if resp.Summary.CoveredSucceededRuns > 0 {
		resp.Summary.AutomationRate = float64(resp.Summary.AutomatedSucceededRuns) * 100 / float64(resp.Summary.CoveredSucceededRuns)
	}
	resp.Summary.AverageExecutionDurationMS = averageInt64(execDurations)
	resp.Summary.P50ExecutionDurationMS = percentileInt64(execDurations, 0.50)
	resp.Summary.P95ExecutionDurationMS = percentileInt64(execDurations, 0.95)

	keys := make([]string, 0, len(trendPoints))
	for key := range trendPoints {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		point := trendPoints[key]
		point.Tasks = len(trendTasks[key])
		point.Tokens = point.SopTokens + point.ChatTokens
		resp.Trend = append(resp.Trend, *point)
	}

	resp.Workflows = finalizeAnalyticsBreakdowns(workflowAccs)
	resp.Models = finalizeAnalyticsBreakdowns(modelAccs)
	resp.Nodes = finalizeAnalyticsBreakdowns(nodeAccs)

	resp.Channels = []domain.AnalyticsBreakdown{
		{
			Key:             "sop",
			Name:            "SOP 执行",
			Runs:            resp.Summary.TotalRuns,
			Tasks:           resp.Summary.UniqueTasks,
			Succeeded:       resp.Summary.CompletedRuns,
			Failed:          resp.Summary.FailedRuns,
			Tokens:          resp.Summary.SopTokens,
			CostUSDTicks:    resp.Summary.CostUSDTicks - chatStats.CostUSDTicks,
			CostUnknownRuns: resp.Summary.CostUnknownRuns,
			DurationMS:      resp.Summary.AverageExecutionDurationMS,
		},
		{
			Key:              "chat",
			Name:             "对话助手",
			Runs:             chatStats.AssistantMessages,
			Tasks:            chatStats.Sessions,
			Failed:           chatStats.FailedMessages,
			Tokens:           chatStats.Tokens,
			InputTokens:      chatStats.InputTokens,
			OutputTokens:     chatStats.OutputTokens,
			CacheReadTokens:  chatStats.CacheReadTokens,
			CacheWriteTokens: chatStats.CacheWriteTokens,
			CostUSDTicks:     chatStats.CostUSDTicks,
			CostUnknownRuns:  chatStats.CostUnknownMessages,
			DurationMS:       chatStats.AverageDurationMS,
		},
	}
	// The SOP channel needs aggregate token component fields too; derive them by subtraction after chat totals.
	resp.Channels[0].InputTokens = resp.Summary.InputTokens - chatStats.InputTokens
	resp.Channels[0].OutputTokens = resp.Summary.OutputTokens - chatStats.OutputTokens
	resp.Channels[0].CacheReadTokens = resp.Summary.CacheReadTokens - chatStats.CacheReadTokens
	resp.Channels[0].CacheWriteTokens = resp.Summary.CacheWriteTokens - chatStats.CacheWriteTokens

	failures := make([]domain.AnalyticsFailureGroup, 0, len(failureAccs))
	for _, acc := range failureAccs {
		nodes := make([]string, 0, len(acc.nodes))
		for node := range acc.nodes {
			nodes = append(nodes, node)
		}
		sort.Strings(nodes)
		failures = append(failures, domain.AnalyticsFailureGroup{Code: acc.code, NodeKeys: nodes, Count: acc.count, LatestAt: acc.latest})
	}
	sort.Slice(failures, func(i, j int) bool {
		if failures[i].Count != failures[j].Count {
			return failures[i].Count > failures[j].Count
		}
		return failures[i].LatestAt.After(failures[j].LatestAt)
	})
	resp.Failures = failures

	sort.Slice(resp.RunTraces, func(i, j int) bool { return resp.RunTraces[i].CreatedAt.After(resp.RunTraces[j].CreatedAt) })

	delivery := &resp.Delivery
	delivery.TotalTasks = len(delivery.Items)
	for _, item := range delivery.Items {
		if item.RunCount > 0 {
			delivery.TasksWithRuns++
		}
		if item.ReceiptCount > 0 {
			delivery.TasksWithReceipts++
		}
		if item.DecisionCount > 0 {
			delivery.TasksWithDecisions++
		}
		if item.Accepted {
			delivery.AcceptedTasks++
		}
		if item.ReadyForAcceptAt != nil || item.Status == string(domain.TaskStatusAccept) {
			delivery.ReadyForAcceptTasks++
		}
		if item.Status == string(domain.TaskStatusRejected) || item.LastDecisionOutcome == string(domain.AcceptanceOutcomeRejected) {
			delivery.RejectedTasks++
		}
		if analyticsIsActiveTask(domain.TaskStatus(item.Status)) {
			delivery.ActiveTasks++
		}
	}
	delivery.AverageEndToEndMS = averageInt64(endToEndDurations)
	delivery.P50EndToEndMS = percentileInt64(endToEndDurations, 0.50)
	delivery.P95EndToEndMS = percentileInt64(endToEndDurations, 0.95)
	delivery.AverageExecutionMS = averageInt64(deliveryExecDurations)
	delivery.P50ExecutionMS = percentileInt64(deliveryExecDurations, 0.50)
	delivery.P95ExecutionMS = percentileInt64(deliveryExecDurations, 0.95)
	sort.Slice(delivery.Items, func(i, j int) bool { return delivery.Items[i].UpdatedAt.After(delivery.Items[j].UpdatedAt) })

	return resp, nil
}
