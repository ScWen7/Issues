package domain

import "time"

// UserRole represents platform-level privilege for a team member.
type UserRole string

const (
	UserRoleAdmin  UserRole = "admin"
	UserRoleMember UserRole = "member"
)

// User represents a platform account for authentication, task assignment, and audit attribution.
type User struct {
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"displayName"`
	Email        string    `json:"email,omitempty"`
	Role         UserRole  `json:"role"`
	Title        string    `json:"title,omitempty"` // e.g. 产品 / 后端 / 前端 / 测试 / 负责人
	Disabled     bool      `json:"disabled,omitempty"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Label returns a human-friendly display label for the user.
func (u User) Label() string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

// UserSession represents an authenticated browser/client session keyed by SHA-256 hash of the session token.
type UserSession struct {
	TokenHash  string    `json:"-"`
	UserID     string    `json:"userId"`
	ExpiresAt  time.Time `json:"expiresAt"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

// AssignmentReason explains why a task was assigned or handed off to a user.
type AssignmentReason string

const (
	AssignReasonTaskCreated      AssignmentReason = "task_created"
	AssignReasonManual           AssignmentReason = "manual"
	AssignReasonClarifyFreeze    AssignmentReason = "clarify_freeze"
	AssignReasonPlanApprove      AssignmentReason = "plan_approve"
	AssignReasonReadyForAccept   AssignmentReason = "ready_for_accept"
	AssignReasonAcceptanceReject AssignmentReason = "acceptance_reject"
	AssignReasonStageRework      AssignmentReason = "stage_rework"
)

// TaskAssignmentEvent records an auditable human assignment or stage handoff on a Task.
type TaskAssignmentEvent struct {
	ID             string           `json:"id"`
	TaskID         string           `json:"taskId"`
	ProjectID      string           `json:"projectId"`
	StageKey       StageKey         `json:"stageKey,omitempty"`
	FromAssigneeID string           `json:"fromAssigneeId,omitempty"`
	ToAssigneeID   string           `json:"toAssigneeId,omitempty"`
	AssignedByID   string           `json:"assignedById,omitempty"`
	Reason         AssignmentReason `json:"reason"`
	Note           string           `json:"note,omitempty"`
	CreatedAt      time.Time        `json:"createdAt"`
}

// NotificationKind classifies an in-app collaboration notification.
type NotificationKind string

const (
	NotificationTaskAssigned       NotificationKind = "task_assigned"
	NotificationStageHandoff       NotificationKind = "stage_handoff"
	NotificationReadyForAccept     NotificationKind = "ready_for_accept"
	NotificationAcceptanceRejected NotificationKind = "acceptance_rejected"
)

// Notification represents an in-app todo/handoff alert delivered to a specific User.
type Notification struct {
	ID        string           `json:"id"`
	UserID    string           `json:"userId"`
	TaskID    string           `json:"taskId,omitempty"`
	ProjectID string           `json:"projectId,omitempty"`
	Kind      NotificationKind `json:"kind"`
	Title     string           `json:"title"`
	Body      string           `json:"body,omitempty"`
	ActorID   string           `json:"actorId,omitempty"`
	ReadAt    *time.Time       `json:"readAt,omitempty"`
	CreatedAt time.Time        `json:"createdAt"`
}
