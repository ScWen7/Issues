package domain

import "time"

// AnalyticsResponse is the read-only statistics projection consumed by the web dashboard.
// Costs stay in provider-reported USD ticks; zero means "not reported", never a fabricated free cost.
type AnalyticsResponse struct {
	ProjectID   string                  `json:"projectId"`
	Grain       string                  `json:"grain"`
	GeneratedAt time.Time               `json:"generatedAt"`
	Summary     AnalyticsSummary        `json:"summary"`
	Trend       []AnalyticsTrendPoint   `json:"trend"`
	Workflows   []AnalyticsBreakdown    `json:"workflows"`
	Models      []AnalyticsBreakdown    `json:"models"`
	Nodes       []AnalyticsBreakdown    `json:"nodes"`
	Channels    []AnalyticsBreakdown    `json:"channels"`
	Failures    []AnalyticsFailureGroup `json:"failures"`
	RunTraces   []AnalyticsRunTrace     `json:"runTraces"`
	Chat        AnalyticsChatStats      `json:"chat"`
	Delivery    AnalyticsDeliveryStats  `json:"delivery"`
	Coverage    AnalyticsCoverage       `json:"coverage"`
}

type AnalyticsSummary struct {
	TotalRuns        int   `json:"totalRuns"`
	ActiveRuns       int   `json:"activeRuns"`
	WaitingRuns      int   `json:"waitingRuns"`
	CompletedRuns    int   `json:"completedRuns"`
	FailedRuns       int   `json:"failedRuns"`
	CancelledRuns    int   `json:"cancelledRuns"`
	UniqueTasks      int   `json:"uniqueTasks"`
	ReworkedRuns     int   `json:"reworkedRuns"`
	TotalTokens      int64 `json:"totalTokens"`
	SopTokens        int64 `json:"sopTokens"`
	ChatTokens       int64 `json:"chatTokens"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	CostUSDTicks     int64 `json:"costUsdTicks"`
	CostUnknownRuns  int   `json:"costUnknownRuns"`

	RunsPerTask                float64 `json:"runsPerTask"`
	AverageTokensPerRun        float64 `json:"averageTokensPerRun"`
	ToolCallsObserved          int     `json:"toolCallsObserved"`
	ToolCallsSucceeded         int     `json:"toolCallsSucceeded"`
	ToolCallsFailed            int     `json:"toolCallsFailed"`
	ToolSuccessRate            float64 `json:"toolSuccessRate"`
	HumanInterventions         int     `json:"humanInterventions"`
	CoveredRuns                int     `json:"coveredRuns"`
	CoveredSucceededRuns       int     `json:"coveredSucceededRuns"`
	AutomatedSucceededRuns     int     `json:"automatedSucceededRuns"`
	AverageHumanInterventions  float64 `json:"averageHumanInterventions"`
	AutomationRate             float64 `json:"automationRate"`
	AverageExecutionDurationMS int64   `json:"averageExecutionDurationMs"`
	P50ExecutionDurationMS     int64   `json:"p50ExecutionDurationMs"`
	P95ExecutionDurationMS     int64   `json:"p95ExecutionDurationMs"`
}

type AnalyticsTrendPoint struct {
	Date             string `json:"date"`
	Runs             int    `json:"runs"`
	Tasks            int    `json:"tasks"`
	Succeeded        int    `json:"succeeded"`
	Failed           int    `json:"failed"`
	Cancelled        int    `json:"cancelled"`
	Tokens           int64  `json:"tokens"`
	SopTokens        int64  `json:"sopTokens"`
	ChatTokens       int64  `json:"chatTokens"`
	InputTokens      int64  `json:"inputTokens"`
	OutputTokens     int64  `json:"outputTokens"`
	CacheReadTokens  int64  `json:"cacheReadTokens"`
	CacheWriteTokens int64  `json:"cacheWriteTokens"`
	CostUSDTicks     int64  `json:"costUsdTicks"`
	CostUnknownRuns  int    `json:"costUnknownRuns"`
	ChatSessions     int    `json:"chatSessions"`
	ChatMessages     int    `json:"chatMessages"`
}

type AnalyticsBreakdown struct {
	Key              string `json:"key"`
	Name             string `json:"name"`
	Runs             int    `json:"runs"`
	Tasks            int    `json:"tasks"`
	Succeeded        int    `json:"succeeded"`
	Failed           int    `json:"failed"`
	Tokens           int64  `json:"tokens"`
	InputTokens      int64  `json:"inputTokens"`
	OutputTokens     int64  `json:"outputTokens"`
	CacheReadTokens  int64  `json:"cacheReadTokens"`
	CacheWriteTokens int64  `json:"cacheWriteTokens"`
	CostUSDTicks     int64  `json:"costUsdTicks"`
	CostUnknownRuns  int    `json:"costUnknownRuns"`
	DurationMS       int64  `json:"durationMs"`
}

type AnalyticsFailureGroup struct {
	Code     string    `json:"code"`
	NodeKeys []string  `json:"nodeKeys"`
	Count    int       `json:"count"`
	LatestAt time.Time `json:"latestAt"`
}

type AnalyticsRunTrace struct {
	RunID               string     `json:"runId"`
	TaskID              string     `json:"taskId"`
	TaskTitle           string     `json:"taskTitle"`
	WorkflowTemplateID  string     `json:"workflowTemplateId"`
	WorkflowName        string     `json:"workflowName"`
	Status              string     `json:"status"`
	CreatedAt           time.Time  `json:"createdAt"`
	CompletedAt         *time.Time `json:"completedAt,omitempty"`
	DurationMS          int64      `json:"durationMs"`
	ExecutionDurationMS int64      `json:"executionDurationMs"`
	Tokens              int64      `json:"tokens"`
	InputTokens         int64      `json:"inputTokens"`
	OutputTokens        int64      `json:"outputTokens"`
	CacheReadTokens     int64      `json:"cacheReadTokens"`
	CacheWriteTokens    int64      `json:"cacheWriteTokens"`
	CostUSDTicks        int64      `json:"costUsdTicks"`
	CostKnown           bool       `json:"costKnown"`
	AttemptCount        int        `json:"attemptCount"`
	StaleAttempts       int        `json:"staleAttempts"`
	ReworkCount         int        `json:"reworkCount"`
	HumanInterventions  int        `json:"humanInterventions"`
	ToolCallsSucceeded  int        `json:"toolCallsSucceeded"`
	ToolCallsFailed     int        `json:"toolCallsFailed"`
	ErrorNodeKey        string     `json:"errorNodeKey,omitempty"`
	ErrorMessage        string     `json:"errorMessage,omitempty"`
}

type AnalyticsChatStats struct {
	Sessions            int                  `json:"sessions"`
	PromotedTasks       int                  `json:"promotedTasks"`
	Messages            int                  `json:"messages"`
	AssistantMessages   int                  `json:"assistantMessages"`
	FailedMessages      int                  `json:"failedMessages"`
	Tokens              int64                `json:"tokens"`
	InputTokens         int64                `json:"inputTokens"`
	OutputTokens        int64                `json:"outputTokens"`
	CacheReadTokens     int64                `json:"cacheReadTokens"`
	CacheWriteTokens    int64                `json:"cacheWriteTokens"`
	CostUSDTicks        int64                `json:"costUsdTicks"`
	CostUnknownMessages int                  `json:"costUnknownMessages"`
	AverageDurationMS   int64                `json:"averageDurationMs"`
	Models              []AnalyticsBreakdown `json:"models"`
	Recent              []AnalyticsChatTrace `json:"recent"`
}

type AnalyticsChatTrace struct {
	SessionID        string    `json:"sessionId"`
	SessionTitle     string    `json:"sessionTitle"`
	MessageID        string    `json:"messageId"`
	PromotedTaskID   string    `json:"promotedTaskId,omitempty"`
	Provider         string    `json:"provider,omitempty"`
	Model            string    `json:"model,omitempty"`
	Status           string    `json:"status"`
	CreatedAt        time.Time `json:"createdAt"`
	DurationMS       int64     `json:"durationMs"`
	Tokens           int64     `json:"tokens"`
	InputTokens      int64     `json:"inputTokens"`
	OutputTokens     int64     `json:"outputTokens"`
	CacheReadTokens  int64     `json:"cacheReadTokens"`
	CacheWriteTokens int64     `json:"cacheWriteTokens"`
	CostUSDTicks     int64     `json:"costUsdTicks"`
	CostKnown        bool      `json:"costKnown"`
	ErrorMessage     string    `json:"errorMessage,omitempty"`
}

type AnalyticsDeliveryStats struct {
	AvgTimeToReadyForAcceptMS int64                  `json:"avgTimeToReadyForAcceptMs,omitempty"`
	P50TimeToReadyForAcceptMS int64                  `json:"p50TimeToReadyForAcceptMs,omitempty"`
	P95TimeToReadyForAcceptMS int64                  `json:"p95TimeToReadyForAcceptMs,omitempty"`
	AvgAcceptanceWaitMS       int64                  `json:"avgAcceptanceWaitMs,omitempty"`
	P50AcceptanceWaitMS       int64                  `json:"p50AcceptanceWaitMs,omitempty"`
	P95AcceptanceWaitMS       int64                  `json:"p95AcceptanceWaitMs,omitempty"`
	BreakpointBreakdown       map[BreakpointKind]int `json:"breakpointBreakdown,omitempty"`
	BreakpointCount           int                    `json:"breakpointCount,omitempty"`
	WaiverCount               int                    `json:"waiverCount,omitempty"`
	TakeoverCount             int                    `json:"takeoverCount,omitempty"`

	TotalTasks          int                     `json:"totalTasks"`
	TasksWithRuns       int                     `json:"tasksWithRuns"`
	TasksWithReceipts   int                     `json:"tasksWithReceipts"`
	TasksWithDecisions  int                     `json:"tasksWithDecisions"`
	AcceptedTasks       int                     `json:"acceptedTasks"`
	ReadyForAcceptTasks int                     `json:"readyForAcceptTasks"`
	RejectedTasks       int                     `json:"rejectedTasks"`
	ActiveTasks         int                     `json:"activeTasks"`
	Receipts            int                     `json:"receipts"`
	StaleReceipts       int                     `json:"staleReceipts"`
	AcceptanceDecisions int                     `json:"acceptanceDecisions"`
	AcceptedDecisions   int                     `json:"acceptedDecisions"`
	RejectedDecisions   int                     `json:"rejectedDecisions"`
	AverageEndToEndMS   int64                   `json:"averageEndToEndMs"`
	P50EndToEndMS       int64                   `json:"p50EndToEndMs"`
	P95EndToEndMS       int64                   `json:"p95EndToEndMs"`
	AverageExecutionMS  int64                   `json:"averageExecutionMs"`
	P50ExecutionMS      int64                   `json:"p50ExecutionMs"`
	P95ExecutionMS      int64                   `json:"p95ExecutionMs"`
	Items               []AnalyticsDeliveryItem `json:"items"`
}

type AnalyticsDeliveryItem struct {
	TimeToReadyForAcceptMS int64 `json:"timeToReadyForAcceptMs,omitempty"`
	AcceptanceWaitMS       int64 `json:"acceptanceWaitMs,omitempty"`

	TaskID              string     `json:"taskId"`
	Title               string     `json:"title"`
	Status              string     `json:"status"`
	CreatedAt           time.Time  `json:"createdAt"`
	UpdatedAt           time.Time  `json:"updatedAt"`
	ReadyForAcceptAt    *time.Time `json:"readyForAcceptAt,omitempty"`
	AcceptedAt          *time.Time `json:"acceptedAt,omitempty"`
	RunCount            int        `json:"runCount"`
	LatestRunID         string     `json:"latestRunId,omitempty"`
	LatestRunStatus     string     `json:"latestRunStatus,omitempty"`
	WorkflowName        string     `json:"workflowName,omitempty"`
	Tokens              int64      `json:"tokens"`
	CostUSDTicks        int64      `json:"costUsdTicks"`
	CostKnown           bool       `json:"costKnown"`
	EndToEndMS          int64      `json:"endToEndMs"`
	ExecutionDurationMS int64      `json:"executionDurationMs"`
	ReworkCount         int        `json:"reworkCount"`
	ReceiptCount        int        `json:"receiptCount"`
	StaleReceiptCount   int        `json:"staleReceiptCount"`
	DecisionCount       int        `json:"decisionCount"`
	LastDecisionOutcome string     `json:"lastDecisionOutcome,omitempty"`
	LastDecisionAt      *time.Time `json:"lastDecisionAt,omitempty"`
	LastDecisionReason  string     `json:"lastDecisionReason,omitempty"`
	Accepted            bool       `json:"accepted"`
}

type AnalyticsCoverage struct {
	RunsTotal                int `json:"runsTotal"`
	RunsWithUsage            int `json:"runsWithUsage"`
	RunsMissingUsage         int `json:"runsMissingUsage"`
	AttemptsTotal            int `json:"attemptsTotal"`
	AttemptsWithUsage        int `json:"attemptsWithUsage"`
	ChatAssistantMessages    int `json:"chatAssistantMessages"`
	ChatMessagesWithUsage    int `json:"chatMessagesWithUsage"`
	ChatMessagesMissingUsage int `json:"chatMessagesMissingUsage"`
	ToolResultEvents         int `json:"toolResultEvents"`
	HumanGates               int `json:"humanGates"`
	CostReportedRuns         int `json:"costReportedRuns"`
}
