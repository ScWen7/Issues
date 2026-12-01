package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

type collabMember struct {
	user   domain.User
	cookie *http.Cookie
}

type collabFixture struct {
	server *httptest.Server
	admin  collabMember
	b      collabMember
	c      collabMember
	proj   domain.Project
}

func collabRequest(t *testing.T, server *httptest.Server, member collabMember, method, path string, body any, status int, out any) []*http.Cookie {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if member.cookie != nil {
		req.AddCookie(member.cookie)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, resp.StatusCode, status, raw)
	}
	if out != nil {
		reflect.ValueOf(out).Elem().SetZero()
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
	return resp.Cookies()
}

func collabSessionCookie(t *testing.T, cookies []*http.Cookie) *http.Cookie {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name == "ap_session" && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatal("authenticated response missing ap_session cookie")
	return nil
}

func newCollabFixture(t *testing.T) collabFixture {
	t.Helper()
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	f := collabFixture{server: httptest.NewServer(httpapi.NewServer(store, engine, kSvc, nil))}
	t.Cleanup(f.server.Close)
	var response struct {
		User domain.User `json:"user"`
	}
	cookies := collabRequest(t, f.server, collabMember{}, http.MethodPost, "/api/auth/setup", map[string]any{
		"username": "product_a", "displayName": "产品 A", "password": "test-password-a",
	}, http.StatusCreated, &response)
	f.admin = collabMember{user: response.User, cookie: collabSessionCookie(t, cookies)}
	for _, entry := range []struct {
		username, name string
		member         *collabMember
	}{
		{"developer_b", "研发 B", &f.b},
		{"developer_c", "研发 C", &f.c},
	} {
		collabRequest(t, f.server, f.admin, http.MethodPost, "/api/users", map[string]any{
			"username": entry.username, "displayName": entry.name, "role": "member", "password": "test-password-member",
		}, http.StatusCreated, &response)
		entry.member.user = response.User
		cookies = collabRequest(t, f.server, collabMember{}, http.MethodPost, "/api/auth/login", map[string]any{
			"username": entry.username, "password": "test-password-member",
		}, http.StatusOK, &response)
		entry.member.cookie = collabSessionCookie(t, cookies)
	}
	var flow domain.WorkflowTemplate
	collabRequest(t, f.server, f.admin, http.MethodPost, "/api/workflows", map[string]any{
		"name": "协作交接测试流程",
		"nodes": []map[string]any{
			{"key": "clarify", "name": "需求澄清", "kind": "clarify"},
			{"key": "plan", "name": "技术方案", "kind": "plan"},
			{"key": "implement", "name": "编码", "kind": "implement", "modelAlias": "implementer"},
			{"key": "check", "name": "确定性检查", "kind": "check", "commands": []string{"echo ok"}},
			{"key": "accept", "name": "人工验收", "kind": "accept"},
		},
	}, http.StatusCreated, &flow)
	collabRequest(t, f.server, f.admin, http.MethodPost, "/api/projects", map[string]any{
		"name": "协作项目", "repoPath": initSmokeGitRepo(t), "defaultWorkflowId": flow.ID,
	}, http.StatusCreated, &f.proj)
	collabRequest(t, f.server, f.admin, http.MethodPatch, "/api/projects/"+f.proj.ID, map[string]any{
		"defaultStageOwners": map[string]string{"plan": f.b.user.ID, "implement": f.b.user.ID},
	}, http.StatusOK, &f.proj)
	if f.proj.DefaultStageOwners[domain.StagePlan] != f.b.user.ID {
		t.Fatalf("project stage owner did not persist: %+v", f.proj.DefaultStageOwners)
	}
	return f
}

type collabTaskDetail struct {
	Task                domain.Task                  `json:"task"`
	AssignmentEvents    []domain.TaskAssignmentEvent `json:"assignmentEvents"`
	DeliveryReceipts    []domain.DeliveryReceipt     `json:"deliveryReceipts"`
	AcceptanceDecisions []domain.AcceptanceDecision  `json:"acceptanceDecisions"`
}

func (f collabFixture) detail(t *testing.T, taskID string) collabTaskDetail {
	t.Helper()
	var detail collabTaskDetail
	collabRequest(t, f.server, f.admin, http.MethodGet, "/api/tasks/"+taskID, nil, http.StatusOK, &detail)
	return detail
}

func collabRequireAssignment(t *testing.T, events []domain.TaskAssignmentEvent, reason domain.AssignmentReason, stage domain.StageKey, from, to, actor string) {
	t.Helper()
	for _, event := range events {
		if event.Reason == reason && event.StageKey == stage && event.FromAssigneeID == from && event.ToAssigneeID == to && event.AssignedByID == actor {
			return
		}
	}
	t.Fatalf("missing assignment reason=%s stage=%s from=%s to=%s actor=%s: %+v", reason, stage, from, to, actor, events)
}

type collabNotifications struct {
	Notifications []domain.Notification `json:"notifications"`
	UnreadCount   int                   `json:"unreadCount"`
}

func (f collabFixture) notifications(t *testing.T, member collabMember) collabNotifications {
	t.Helper()
	var out collabNotifications
	collabRequest(t, f.server, member, http.MethodGet, "/api/notifications?unreadOnly=true&limit=30", nil, http.StatusOK, &out)
	return out
}

func collabRequireNotification(t *testing.T, list collabNotifications, kind domain.NotificationKind, userID, taskID string) domain.Notification {
	t.Helper()
	for _, n := range list.Notifications {
		if n.Kind == kind && n.TaskID == taskID && n.UserID == userID {
			if n.ReadAt != nil || list.UnreadCount < 1 {
				t.Fatalf("expected unread notification: %+v, count=%d", n, list.UnreadCount)
			}
			return n
		}
	}
	t.Fatalf("missing %s notification for user=%s task=%s: %+v", kind, userID, taskID, list)
	return domain.Notification{}
}

type collabSSEEvent struct {
	kind string
	data json.RawMessage
}

func collabSubscribe(t *testing.T, server *httptest.Server, member collabMember) <-chan collabSSEEvent {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(member.cookie)
	resp, err := server.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		resp.Body.Close()
		t.Fatalf("SSE status=%d", resp.StatusCode)
	}
	t.Cleanup(func() {
		cancel()
		resp.Body.Close()
	})
	events := make(chan collabSSEEvent, 256)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(resp.Body)
		var event collabSSEEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				event.kind = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				event.data = json.RawMessage(strings.TrimPrefix(line, "data: "))
			case line == "" && event.kind != "":
				select {
				case events <- event:
				case <-ctx.Done():
					return
				}
				event = collabSSEEvent{}
			}
		}
	}()
	collabWaitSSE(t, events, func(event collabSSEEvent) bool { return event.kind == "ready" })
	return events
}

func collabWaitSSE(t *testing.T, events <-chan collabSSEEvent, matches func(collabSSEEvent) bool) collabSSEEvent {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("SSE connection ended before expected event")
			}
			if matches(event) {
				return event
			}
		case <-timer.C:
			t.Fatal("timed out waiting for SSE event")
		}
	}
}

func TestCollaborationUninitializedTaskList(t *testing.T) {
	store := pgtest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if err := store.CreateProject(ctx, domain.Project{ID: "old-project", Name: "旧项目", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	// A task that predates member authentication receives the migration defaults.
	_, err := store.Pool().Exec(ctx, `INSERT INTO tasks (id, project_id, title, created_at, updated_at)
		VALUES ('old-task', 'old-project', '旧任务', $1, $1)`, now)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(httpapi.NewServer(store, nil, nil, nil))
	t.Cleanup(server.Close)
	var list struct {
		Tasks []map[string]json.RawMessage `json:"tasks"`
	}
	collabRequest(t, server, collabMember{}, http.MethodGet, "/api/tasks", nil, http.StatusOK, &list)
	if len(list.Tasks) != 1 {
		t.Fatalf("got %d tasks", len(list.Tasks))
	}
	for field, want := range map[string]string{"createdBy": `""`, "currentAssigneeId": `""`, "stageOwners": "{}", "handoffNote": `""`} {
		if got := string(list.Tasks[0][field]); got != want {
			t.Errorf("legacy task %s = %q, want %q", field, got, want)
		}
	}
	var inbox collabNotifications
	collabRequest(t, server, collabMember{}, http.MethodGet, "/api/notifications", nil, http.StatusOK, &inbox)
	if inbox.Notifications == nil || len(inbox.Notifications) != 0 || inbox.UnreadCount != 0 {
		t.Fatalf("initial inbox = %+v", inbox)
	}
}

func TestCollaborationStageHandoffsEndToEnd(t *testing.T) {
	f := newCollabFixture(t)
	var created workflow.CreateTaskResult
	collabRequest(t, f.server, f.admin, http.MethodPost, "/api/tasks", map[string]any{
		"projectId": f.proj.ID, "title": "修复分页", "businessSymptom": "分页查询遗漏条件", "autoStart": false,
	}, http.StatusCreated, &created)
	if created.Task.CreatedBy != f.admin.user.ID || created.Task.CurrentAssigneeID != f.admin.user.ID || created.Task.StageOwners[domain.StageClarify] != f.admin.user.ID || created.Task.StageOwners[domain.StageAccept] != f.admin.user.ID || created.Task.StageOwners[domain.StageImplement] != f.b.user.ID {
		t.Fatalf("initial owners: %+v", created.Task)
	}
	var listed struct {
		Tasks []domain.Task `json:"tasks"`
	}
	collabRequest(t, f.server, f.admin, http.MethodGet, "/api/tasks?projectId="+f.proj.ID, nil, http.StatusOK, &listed)
	if len(listed.Tasks) != 1 || listed.Tasks[0].CreatedBy != f.admin.user.ID || listed.Tasks[0].CurrentAssigneeID != f.admin.user.ID || listed.Tasks[0].StageOwners[domain.StagePlan] != f.b.user.ID {
		t.Fatalf("task list omitted collaboration data: %+v", listed.Tasks)
	}
	runPath, taskPath := "/api/runs/"+created.Run.ID, "/api/tasks/"+created.Task.ID
	collabRequest(t, f.server, f.admin, http.MethodPost, runPath+"/advance", map[string]any{}, http.StatusOK, nil)
	aEvents := collabSubscribe(t, f.server, f.admin)
	bEvents := collabSubscribe(t, f.server, f.b)
	cEvents := collabSubscribe(t, f.server, f.c)
	freezeNote := "验收场景已确认，请补充技术方案"
	collabRequest(t, f.server, f.admin, http.MethodPost, runPath+"/nodes/clarify/confirm", map[string]any{
		"autoAdvance": true, "nextAssigneeId": f.b.user.ID, "handoffNote": freezeNote, "actorUserId": f.c.user.ID,
	}, http.StatusOK, nil)
	detail := f.detail(t, created.Task.ID)
	if detail.Task.CurrentAssigneeID != f.b.user.ID || detail.Task.HandoffNote != freezeNote || detail.Task.StageOwners[domain.StagePlan] != f.b.user.ID {
		t.Fatalf("clarify handoff: %+v", detail.Task)
	}
	collabRequireAssignment(t, detail.AssignmentEvents, domain.AssignReasonClarifyFreeze, domain.StagePlan, f.admin.user.ID, f.b.user.ID, f.admin.user.ID)
	stageNotification := collabRequireNotification(t, f.notifications(t, f.b), domain.NotificationStageHandoff, f.b.user.ID, created.Task.ID)
	if stageNotification.ActorID != f.admin.user.ID || !strings.Contains(stageNotification.Body, freezeNote) {
		t.Fatalf("clarify notification attribution/body: %+v", stageNotification)
	}
	streamed := collabWaitSSE(t, bEvents, func(event collabSSEEvent) bool { return event.kind == "notification.created" })
	var live domain.Notification
	if err := json.Unmarshal(streamed.data, &live); err != nil {
		t.Fatal(err)
	}
	if live.ID != stageNotification.ID || live.UserID != f.b.user.ID {
		t.Fatalf("live notification mismatch: %+v", live)
	}
	// The task broadcast follows the notification in the same subscriber queue.
	// Reaching it on another user's connection proves the targeted event stayed private.
	for _, stream := range []<-chan collabSSEEvent{aEvents, cEvents} {
		collabWaitSSE(t, stream, func(event collabSSEEvent) bool {
			if event.kind == "notification.created" {
				t.Fatalf("another user received B's private notification: %s", event.data)
			}
			var changed httpapi.AppEntityEvent
			_ = json.Unmarshal(event.data, &changed)
			return event.kind == "entity.changed" && changed.EntityType == "task" && changed.ID == created.Task.ID
		})
	}
	var assigned collabTaskDetail
	collabRequest(t, f.server, f.b, http.MethodPost, taskPath+"/assign", map[string]any{
		"assigneeId": f.c.user.ID, "note": "请协助核对技术方案", "assignedById": f.admin.user.ID,
	}, http.StatusOK, &assigned)
	if assigned.Task.CurrentAssigneeID != f.c.user.ID {
		t.Fatalf("manual handoff: %+v", assigned.Task)
	}
	collabRequireAssignment(t, assigned.AssignmentEvents, domain.AssignReasonManual, "", f.b.user.ID, f.c.user.ID, f.b.user.ID)
	cNotification := collabRequireNotification(t, f.notifications(t, f.c), domain.NotificationTaskAssigned, f.c.user.ID, created.Task.ID)
	if cNotification.ActorID != f.b.user.ID {
		t.Fatalf("manual notification actor: %+v", cNotification)
	}
	collabWaitSSE(t, cEvents, func(event collabSSEEvent) bool {
		var n domain.Notification
		_ = json.Unmarshal(event.data, &n)
		return event.kind == "notification.created" && n.ID == cNotification.ID
	})
	collabRequest(t, f.server, f.b, http.MethodPost, "/api/notifications/"+cNotification.ID+"/read", map[string]any{}, http.StatusNotFound, nil)
	if f.notifications(t, f.c).UnreadCount != 1 {
		t.Fatal("another member changed C's unread state")
	}
	var read struct {
		OK          bool `json:"ok"`
		UnreadCount int  `json:"unreadCount"`
	}
	collabRequest(t, f.server, f.c, http.MethodPost, "/api/notifications/"+cNotification.ID+"/read", map[string]any{}, http.StatusOK, &read)
	if !read.OK || read.UnreadCount != 0 || len(f.notifications(t, f.c).Notifications) != 0 {
		t.Fatalf("mark read: %+v", read)
	}
	collabRequest(t, f.server, f.c, http.MethodPost, runPath+"/nodes/plan/confirm", map[string]any{
		"autoAdvance": true, "handoffNote": "按批准方案实施",
	}, http.StatusOK, nil)
	detail = f.detail(t, created.Task.ID)
	if detail.Task.Status != domain.TaskStatusAccept || detail.Task.CurrentAssigneeID != f.admin.user.ID {
		t.Fatalf("delivery must return to acceptance owner: %+v", detail.Task)
	}
	collabRequireAssignment(t, detail.AssignmentEvents, domain.AssignReasonPlanApprove, domain.StageImplement, f.c.user.ID, f.b.user.ID, f.c.user.ID)
	collabRequireAssignment(t, detail.AssignmentEvents, domain.AssignReasonReadyForAccept, domain.StageAccept, f.b.user.ID, f.admin.user.ID, "")
	collabRequireNotification(t, f.notifications(t, f.admin), domain.NotificationReadyForAccept, f.admin.user.ID, created.Task.ID)
	if len(detail.DeliveryReceipts) != 1 || !detail.DeliveryReceipts[0].CheckerPassed {
		t.Fatalf("missing real checker-backed receipt: %+v", detail.DeliveryReceipts)
	}
	var decision domain.AcceptanceDecision
	rejection := "分页切换后必须保留查询条件"
	collabRequest(t, f.server, f.admin, http.MethodPost, taskPath+"/accept", map[string]any{
		"deliveryReceiptId": detail.DeliveryReceipts[0].ID, "outcome": "rejected", "reason": rejection, "targetReworkNode": "implement",
	}, http.StatusOK, &decision)
	if decision.DecidedBy != f.admin.user.Label() {
		t.Fatalf("acceptance actor label: %+v", decision)
	}
	detail = f.detail(t, created.Task.ID)
	if detail.Task.CurrentAssigneeID != f.b.user.ID || !strings.Contains(detail.Task.HandoffNote, rejection) {
		t.Fatalf("acceptance rejection handoff: %+v", detail.Task)
	}
	collabRequireAssignment(t, detail.AssignmentEvents, domain.AssignReasonAcceptanceReject, domain.StageImplement, f.admin.user.ID, f.b.user.ID, f.admin.user.ID)
	collabRequireNotification(t, f.notifications(t, f.b), domain.NotificationAcceptanceRejected, f.b.user.ID, created.Task.ID)
	collabRequest(t, f.server, f.b, http.MethodPost, runPath+"/advance", map[string]any{}, http.StatusOK, nil)
	detail = f.detail(t, created.Task.ID)
	var fresh domain.DeliveryReceipt
	for _, receipt := range detail.DeliveryReceipts {
		if !receipt.Stale {
			fresh = receipt
			break
		}
	}
	if fresh.ID == "" || !fresh.CheckerPassed || detail.Task.CurrentAssigneeID != f.admin.user.ID {
		t.Fatalf("rework must produce a fresh receipt for A: %+v", detail)
	}
	collabRequest(t, f.server, f.admin, http.MethodPost, taskPath+"/accept", map[string]any{
		"deliveryReceiptId": fresh.ID, "outcome": "accepted", "confirmAllAcs": true,
	}, http.StatusOK, &decision)
	detail = f.detail(t, created.Task.ID)
	if detail.Task.Status != domain.TaskStatusAccepted || detail.Task.CurrentAssigneeID != "" || detail.Task.HandoffNote != "" {
		t.Fatalf("acceptance must clear current assignment: %+v", detail.Task)
	}
	if len(detail.AcceptanceDecisions) != 2 {
		t.Fatalf("expected rejection and acceptance decisions: %+v", detail.AcceptanceDecisions)
	}
	collabRequest(t, f.server, f.b, http.MethodPost, "/api/notifications/read-all", map[string]any{}, http.StatusOK, &read)
	if !read.OK || read.UnreadCount != 0 || f.notifications(t, f.b).UnreadCount != 0 {
		t.Fatalf("mark all read: %+v", read)
	}
}

func TestCollaborationAssignmentEditsAndValidation(t *testing.T) {
	f := newCollabFixture(t)
	var created workflow.CreateTaskResult
	collabRequest(t, f.server, f.admin, http.MethodPost, "/api/tasks", map[string]any{
		"projectId": f.proj.ID, "title": "成员派发", "assigneeId": f.b.user.ID,
	}, http.StatusCreated, &created)
	detail := f.detail(t, created.Task.ID)
	collabRequireAssignment(t, detail.AssignmentEvents, domain.AssignReasonTaskCreated, "", "", f.b.user.ID, f.admin.user.ID)
	collabRequireNotification(t, f.notifications(t, f.b), domain.NotificationTaskAssigned, f.b.user.ID, created.Task.ID)
	path := "/api/tasks/" + created.Task.ID + "/assign"
	var assigned collabTaskDetail
	collabRequest(t, f.server, f.admin, http.MethodPost, path, map[string]any{
		"stageOwners": map[string]string{"plan": f.c.user.ID}, "note": "仅更新下一阶段负责人",
	}, http.StatusOK, &assigned)
	if assigned.Task.CurrentAssigneeID != f.b.user.ID || assigned.Task.StageOwners[domain.StagePlan] != f.c.user.ID || assigned.Task.HandoffNote != "" || len(assigned.AssignmentEvents) != len(detail.AssignmentEvents) {
		t.Fatalf("owner-only edit changed current handoff: %+v", assigned)
	}
	collabRequest(t, f.server, f.admin, http.MethodPost, path, map[string]string{"note": "补充现有说明"}, http.StatusOK, &assigned)
	if assigned.Task.HandoffNote != "补充现有说明" || assigned.Task.CurrentAssigneeID != f.b.user.ID || len(assigned.AssignmentEvents) != len(detail.AssignmentEvents) {
		t.Fatalf("note edit changed assignment history or owner: %+v", assigned)
	}
	for _, body := range []map[string]any{
		{"assigneeId": "unknown-user"},
		{"stageOwners": map[string]string{"plan": "unknown-user"}},
		{"stageOwners": map[string]string{"unknown-stage": f.c.user.ID}},
	} {
		collabRequest(t, f.server, f.admin, http.MethodPost, path, body, http.StatusBadRequest, nil)
	}
	collabRequest(t, f.server, f.admin, http.MethodPatch, "/api/users/"+f.c.user.ID, map[string]any{"disabled": true}, http.StatusOK, nil)
	collabRequest(t, f.server, f.admin, http.MethodPost, path, map[string]any{"assigneeId": f.c.user.ID}, http.StatusBadRequest, nil)
	collabRequest(t, f.server, f.admin, http.MethodPost, path, map[string]any{"setAssignee": true, "assigneeId": "", "note": "等待重新安排"}, http.StatusOK, &assigned)
	if assigned.Task.CurrentAssigneeID != "" || assigned.Task.HandoffNote != "等待重新安排" {
		t.Fatalf("explicit clear did not persist: %+v", assigned.Task)
	}
	collabRequireAssignment(t, assigned.AssignmentEvents, domain.AssignReasonManual, "", f.b.user.ID, "", f.admin.user.ID)
	before := len(assigned.AssignmentEvents)
	collabRequest(t, f.server, f.admin, http.MethodPost, path, map[string]any{"assigneeId": f.b.user.ID}, http.StatusOK, &assigned)
	collabRequest(t, f.server, f.admin, http.MethodPost, path, map[string]any{"assigneeId": f.b.user.ID, "note": "补充交接事项"}, http.StatusOK, &assigned)
	if len(assigned.AssignmentEvents) != before+2 || assigned.Task.HandoffNote != "补充交接事项" {
		t.Fatalf("explicit same-owner handoff must be auditable: %+v", assigned)
	}
	unreadBefore := f.notifications(t, f.b).UnreadCount
	collabRequest(t, f.server, f.b, http.MethodPost, path, map[string]any{"assigneeId": f.b.user.ID, "note": "本人接手继续处理"}, http.StatusOK, &assigned)
	if f.notifications(t, f.b).UnreadCount != unreadBefore {
		t.Fatal("self-assignment created a notification for its actor")
	}
	collabRequireAssignment(t, assigned.AssignmentEvents, domain.AssignReasonManual, "", f.b.user.ID, f.b.user.ID, f.b.user.ID)
	// Deleting the task also removes notifications whose task_id is not a foreign key.
	collabRequest(t, f.server, f.admin, http.MethodDelete, "/api/tasks/"+created.Task.ID, nil, http.StatusOK, nil)
	if got := f.notifications(t, f.b); len(got.Notifications) != 0 || got.UnreadCount != 0 {
		t.Fatalf("deleted task left notifications: %+v", got)
	}
}
