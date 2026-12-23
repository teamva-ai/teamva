package toolservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/store"
)

const personalConfirmTTL = 15 * time.Minute

// ModelSetup abstracts local model provider inspection and configuration for
// the Personal Assistant without coupling toolservice to dispatch or runtime.
type ModelSetup interface {
	ModelProviderSettings(context.Context, string) (nodeprotocol.ModelProviderSettings, error)
	SaveModelProvider(context.Context, string, nodeprotocol.ModelProviderInput) (nodeprotocol.ModelProviderView, error)
}

type pendingConfirmation struct {
	sessionID   string
	issuedRunID string
	tool        string
	targetID    string
	expiresAt   time.Time
}

// PersonalRepository is the extended control-plane contract required by
// Personal Assistant cross-project tools. *store.SQLite implements it directly.
type PersonalRepository interface {
	Repository
	PersonalWorkspaceOverview(context.Context, string) (store.PersonalWorkspaceOverview, error)
	ListPersonalIssues(context.Context, string, string, string, string, int) ([]store.PersonalWorkspaceIssueSummary, error)
	ListPersonalRuns(context.Context, string, string, string, string, int) ([]store.PersonalWorkspaceRunSummary, error)
	ListProjects(context.Context, string, string) ([]domain.Project, error)
	GetProject(context.Context, string, string) (domain.Project, error)
	CreateProject(context.Context, string, domain.Project) (domain.Project, error)
	UpdateProject(context.Context, string, string, int64, func(*domain.Project)) (domain.Project, error)
	DeleteProject(context.Context, string, string, int64) error
	CreateIssue(context.Context, string, domain.Issue) (domain.Issue, error)
	UpdateIssue(context.Context, string, string, int64, func(*domain.Issue)) (domain.Issue, error)
	ListIssueComments(context.Context, string, string) ([]domain.IssueComment, error)
	CreateIssueComment(context.Context, string, domain.IssueComment, []string) (domain.IssueComment, error)
	ListRunsByIssue(context.Context, string, string, int) ([]domain.Run, error)
	StopRun(context.Context, string, string, string) (domain.Run, error)
	ListAgentServices(context.Context, string, string) ([]domain.AgentService, error)
	GetAgent(context.Context, string, string) (domain.Agent, error)
	CreateConfiguredAgent(context.Context, string, domain.Agent, string, []string) (domain.Agent, error)
	UpdateConfiguredAgent(context.Context, string, string, int64, store.AgentConfigurationPatch) (domain.Agent, error)
	DeleteAgent(context.Context, string, string, int64) error
	ListScheduledTasks(context.Context, string, string) ([]domain.ScheduledTask, error)
	GetScheduledTask(context.Context, string, string) (domain.ScheduledTask, error)
	CreateScheduledTask(context.Context, string, domain.ScheduledTask) (domain.ScheduledTask, error)
	UpdateScheduledTask(context.Context, string, string, int64, func(*domain.ScheduledTask)) (domain.ScheduledTask, error)
	DeleteScheduledTask(context.Context, string, string, int64) error
	TriggerScheduledTask(context.Context, string, string, time.Time) (domain.ScheduledTaskRun, bool, error)
	ListResources(context.Context, string, string) ([]domain.ProjectResource, error)
	GetProjectResource(context.Context, string, string) (domain.ProjectResource, error)
	CreateResource(context.Context, string, domain.ProjectResource) (domain.ProjectResource, error)
	DeleteResource(context.Context, string, string, int64) error
	ListMemories(context.Context, string, string) ([]domain.ProjectMemoryEntry, error)
	ListArchivedMemories(context.Context, string, string) ([]domain.ProjectMemoryEntry, error)
	GetMemory(context.Context, string, string, string) (domain.ProjectMemoryEntry, error)
	CreateMemory(context.Context, string, domain.ProjectMemoryEntry, string) (domain.ProjectMemoryEntry, error)
	UpdateMemory(context.Context, string, string, string, int64, string, string, string, ...bool) (domain.ProjectMemoryEntry, error)
	ArchiveMemory(context.Context, string, string, string, int64) error
	RestoreMemory(context.Context, string, string, string, int64) (domain.ProjectMemoryEntry, error)
	CreateInspiration(context.Context, string, string, domain.Inspiration) (domain.Inspiration, error)
	GetInspiration(context.Context, string, string) (domain.Inspiration, error)
	UpdateInspiration(context.Context, string, string, int64, domain.InspirationPatch) (domain.Inspiration, error)
	DeleteInspiration(context.Context, string, string, int64) error
	ClearWorkRecords(context.Context, string, domain.WorkQuery) (int64, error)
	ListApprovals(context.Context, string, string) ([]domain.Approval, error)
	GetApproval(context.Context, string, string) (domain.Approval, error)
	DecideApproval(context.Context, string, string, int64, string, string, string) (domain.Approval, error)
	GetUserPreferences(context.Context, string) (domain.UserPreferences, error)
	UpdateUserPreferences(context.Context, string, int64, string, string, bool, bool, *domain.Appearance, ...string) (domain.UserPreferences, error)
}

func (s *Service) currentModelSetup() ModelSetup {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modelSetup
}

func (s *Service) executePersonalTool(ctx context.Context, scope store.RunScope, request nodeprotocol.NodeRequest) Execution {
	fail := func(code, message string) Execution {
		return toolFailure(request.RequestID, code, message)
	}
	failErr := func(fallbackCode, fallbackMsg string, err error) Execution {
		var domainErr *domain.Error
		if errors.As(err, &domainErr) {
			return fail(domainErr.Code, domainErr.Message)
		}
		return fail(fallbackCode, fallbackMsg)
	}
	success := func(data map[string]any) Execution {
		return Execution{Result: nodeprotocol.NodeRequestResult{
			RequestID: request.RequestID, OK: true, Data: data,
		}}
	}

	payload := request.Payload
	if payload == nil {
		payload = map[string]any{}
	}

	// Delegate shared work-history / inspiration read tools directly.
	switch request.Tool {
	case "inspirations_list", "inspiration_list", "inspiration_get",
		"work_records_query", "work_records_list", "work_record_get", "work_history_read":
		data, err := s.repository.ExecuteWorkReadTool(ctx, scope.UserID, request.Tool, payload, scope.AssistantSessionID)
		if err != nil {
			return failErr("personal_read_failed", "读取工作台数据失败", err)
		}
		return success(data)
	}

	repo, ok := s.repository.(PersonalRepository)
	if !ok {
		return fail("capability_unsupported", "当前存储不支持个人助理工具")
	}

	switch request.Tool {
	// --- Read tools ---
	case "workspace_overview":
		overview, err := repo.PersonalWorkspaceOverview(ctx, scope.UserID)
		if err != nil {
			return failErr("overview_failed", "读取工作台总览失败", err)
		}
		return success(map[string]any{"overview": overview})

	case "projects_list":
		projects, err := repo.ListProjects(ctx, scope.UserID, scope.ComputerID)
		if err != nil {
			return failErr("projects_failed", "读取项目列表失败", err)
		}
		return success(map[string]any{"items": projects, "total": len(projects)})

	case "issues_list":
		projectID := payloadString(payload, "project_id")
		status := payloadString(payload, "status")
		search := payloadString(payload, "search")
		limit := payloadInt(payload, "limit", 50)
		items, err := repo.ListPersonalIssues(ctx, scope.UserID, projectID, status, search, limit)
		if err != nil {
			return failErr("issues_failed", "读取任务列表失败", err)
		}
		return success(map[string]any{"items": items, "total": len(items)})

	case "issue_detail":
		issueID := payloadString(payload, "issue_id")
		if issueID == "" {
			return fail("invalid_argument", "缺少 issue_id")
		}
		issue, err := repo.GetIssue(ctx, scope.UserID, issueID)
		if err != nil {
			return failErr("issue_not_found", "任务不存在", err)
		}
		comments, err := repo.ListIssueComments(ctx, scope.UserID, issueID)
		if err != nil {
			return failErr("issue_comments_failed", "读取任务评论失败", err)
		}
		instances, err := repo.ListIssueAgentInstances(ctx, scope.UserID, issueID)
		if err != nil {
			return failErr("issue_instances_failed", "读取任务 Agent 实例失败", err)
		}
		runs, err := repo.ListRunsByIssue(ctx, scope.UserID, issueID, 20)
		if err != nil {
			return failErr("issue_runs_failed", "读取任务运行记录失败", err)
		}
		return success(map[string]any{
			"issue":     issue,
			"comments":  comments,
			"instances": instances,
			"runs":      runs,
			"url":       "/issues?project=" + issue.ProjectID + "&issue=" + issue.ID,
		})

	case "runs_list":
		projectID := payloadString(payload, "project_id")
		issueID := payloadString(payload, "issue_id")
		status := payloadString(payload, "status")
		limit := payloadInt(payload, "limit", 30)
		items, err := repo.ListPersonalRuns(ctx, scope.UserID, projectID, issueID, status, limit)
		if err != nil {
			return failErr("runs_failed", "读取运行列表失败", err)
		}
		return success(map[string]any{"items": items, "total": len(items)})

	case "run_events_read":
		runID := payloadString(payload, "run_id")
		if runID == "" {
			return fail("invalid_argument", "缺少 run_id")
		}
		afterSeq := int64(payloadInt(payload, "after_seq", 0))
		limit := payloadInt(payload, "limit", 50)
		if limit < 1 || limit > 200 {
			limit = 50
		}
		page, err := repo.ListRunEventPage(ctx, scope.UserID, runID, afterSeq, limit, 256<<10)
		if err != nil {
			return failErr("run_events_failed", "读取运行事件失败", err)
		}
		return success(map[string]any{
			"items":       page.Items,
			"next_cursor": page.NextCursor,
			"truncated":   page.Truncated,
		})

	case "agents_list":
		agents, err := repo.ListAgents(ctx, scope.UserID, scope.ComputerID)
		if err != nil {
			return failErr("agents_failed", "读取 Agent 列表失败", err)
		}
		return success(map[string]any{"items": agents, "total": len(agents)})

	case "providers_list":
		services, err := repo.ListAgentServices(ctx, scope.UserID, scope.ComputerID)
		if err != nil {
			return failErr("providers_failed", "读取编程 CLI 服务列表失败", err)
		}
		result := map[string]any{"services": services}
		if setup := s.currentModelSetup(); setup != nil {
			settingsByProvider := make(map[string]nodeprotocol.ModelProviderSettings, len(services))
			for _, svc := range services {
				if svc.Provider == "" {
					continue
				}
				if _, seen := settingsByProvider[svc.Provider]; seen {
					continue
				}
				if settings, sErr := setup.ModelProviderSettings(ctx, svc.Provider); sErr == nil {
					settingsByProvider[svc.Provider] = settings
				}
			}
			result["model_providers"] = settingsByProvider
		}
		return success(result)

	case "schedules_list":
		projectID := payloadString(payload, "project_id")
		var all []domain.ScheduledTask
		if projectID != "" {
			items, err := repo.ListScheduledTasks(ctx, scope.UserID, projectID)
			if err != nil {
				return failErr("schedules_failed", "读取定时任务列表失败", err)
			}
			all = items
		} else {
			projects, err := repo.ListProjects(ctx, scope.UserID, scope.ComputerID)
			if err != nil {
				return failErr("projects_failed", "读取项目列表失败", err)
			}
			for _, proj := range projects {
				items, err := repo.ListScheduledTasks(ctx, scope.UserID, proj.ID)
				if err != nil {
					return failErr("schedules_failed", "读取定时任务列表失败", err)
				}
				all = append(all, items...)
			}
		}
		if all == nil {
			all = []domain.ScheduledTask{}
		}
		return success(map[string]any{"items": all, "total": len(all)})

	case "resources_list":
		projectID := payloadString(payload, "project_id")
		var all []domain.ProjectResource
		if projectID != "" {
			items, err := repo.ListResources(ctx, scope.UserID, projectID)
			if err != nil {
				return failErr("resources_failed", "读取资源列表失败", err)
			}
			all = items
		} else {
			projects, err := repo.ListProjects(ctx, scope.UserID, scope.ComputerID)
			if err != nil {
				return failErr("projects_failed", "读取项目列表失败", err)
			}
			for _, proj := range projects {
				items, err := repo.ListResources(ctx, scope.UserID, proj.ID)
				if err != nil {
					return failErr("resources_failed", "读取资源列表失败", err)
				}
				all = append(all, items...)
			}
		}
		if all == nil {
			all = []domain.ProjectResource{}
		}
		return success(map[string]any{"items": all, "total": len(all)})

	case "memories_list":
		projectID := payloadString(payload, "project_id")
		includeArchived, _ := payload["include_archived"].(bool)
		var projectIDs []string
		if projectID != "" {
			projectIDs = []string{projectID}
		} else {
			projects, err := repo.ListProjects(ctx, scope.UserID, scope.ComputerID)
			if err != nil {
				return failErr("projects_failed", "读取项目列表失败", err)
			}
			for _, proj := range projects {
				projectIDs = append(projectIDs, proj.ID)
			}
		}
		all := []domain.ProjectMemoryEntry{}
		for _, pid := range projectIDs {
			items, err := repo.ListMemories(ctx, scope.UserID, pid)
			if err != nil {
				return failErr("memories_failed", "读取项目记忆失败", err)
			}
			all = append(all, items...)
			if includeArchived {
				archived, err := repo.ListArchivedMemories(ctx, scope.UserID, pid)
				if err != nil {
					return failErr("memories_failed", "读取已归档记忆失败", err)
				}
				all = append(all, archived...)
			}
		}
		return success(map[string]any{"items": all, "total": len(all)})

	case "approvals_list":
		status := payloadString(payload, "status")
		items, err := repo.ListApprovals(ctx, scope.UserID, status)
		if err != nil {
			return failErr("approvals_failed", "读取审批列表失败", err)
		}
		return success(map[string]any{"items": items, "total": len(items)})

	case "preferences_get":
		prefs, err := repo.GetUserPreferences(ctx, scope.UserID)
		if err != nil {
			return failErr("preferences_failed", "读取用户偏好失败", err)
		}
		return success(map[string]any{"preferences": prefs})

	// --- Write / Orchestration tools ---
	case "project_create":
		name := payloadString(payload, "name")
		if name == "" {
			return fail("invalid_argument", "项目名称不能为空")
		}
		project, err := repo.CreateProject(ctx, scope.UserID, domain.Project{
			ComputerID:  scope.ComputerID,
			Name:        name,
			Description: payloadString(payload, "description"),
		})
		if err != nil {
			return failErr("project_create_failed", "创建项目失败", err)
		}
		return success(map[string]any{"project": project, "url": "/issues?project=" + project.ID})

	case "project_update":
		projectID := payloadString(payload, "project_id")
		if projectID == "" {
			return fail("invalid_argument", "缺少 project_id")
		}
		current, err := repo.GetProject(ctx, scope.UserID, projectID)
		if err != nil {
			return failErr("project_not_found", "项目不存在", err)
		}
		updated, err := repo.UpdateProject(ctx, scope.UserID, projectID, current.Version, func(p *domain.Project) {
			if name, ok := payloadOptionalString(payload, "name"); ok {
				p.Name = name
			}
			if desc, ok := payloadOptionalString(payload, "description"); ok {
				p.Description = desc
			}
		})
		if err != nil {
			return failErr("project_update_failed", "更新项目失败", err)
		}
		return success(map[string]any{"project": updated, "url": "/issues?project=" + updated.ID})

	case "issue_create":
		title := payloadString(payload, "title")
		if title == "" {
			return fail("invalid_argument", "任务标题不能为空")
		}
		projectID := payloadString(payload, "project_id")
		if projectID == "" {
			projectID = domain.DefaultProjectID(scope.ComputerID)
		}
		worktreeHint, _ := payload["worktree_hint"].(bool)
		var mentioned []string
		if rawMentioned, supplied := payload["mentioned_agent_ids"]; supplied && rawMentioned != nil {
			var valid bool
			mentioned, valid = strictStringSlice(rawMentioned)
			if !valid {
				return fail("invalid_argument", "mentioned_agent_ids 必须是字符串数组")
			}
		}
		description := payloadString(payload, "description")
		issue, err := repo.CreateIssue(ctx, scope.UserID, domain.Issue{
			ProjectID:       projectID,
			Title:           title,
			TitleEdited:     true,
			Description:     description,
			WorktreeHint:    worktreeHint,
			CreatedByUserID: scope.UserID,
		})
		if err != nil {
			return failErr("issue_create_failed", "创建任务失败", err)
		}
		data := map[string]any{
			"issue": issue,
			"url":   "/issues?project=" + issue.ProjectID + "&issue=" + issue.ID,
		}
		exec := success(data)
		if len(mentioned) > 0 {
			commentBody := description
			if commentBody == "" {
				commentBody = title
			}
			comment, cErr := repo.CreateIssueComment(ctx, scope.UserID, domain.IssueComment{
				IssueID:      issue.ID,
				AuthorKind:   domain.IssueCommentAuthorUser,
				AuthorUserID: scope.UserID,
				Body:         commentBody,
			}, mentioned)
			if cErr != nil {
				return failErr("issue_comment_failed", "任务已创建，但派发 Agent 评论失败", cErr)
			}
			data["comment"] = comment
			exec.ActivationIssueID = issue.ID
		}
		return exec

	case "issue_update":
		issueID := payloadString(payload, "issue_id")
		if issueID == "" {
			return fail("invalid_argument", "缺少 issue_id")
		}
		current, err := repo.GetIssue(ctx, scope.UserID, issueID)
		if err != nil {
			return failErr("issue_not_found", "任务不存在", err)
		}
		updated, err := repo.UpdateIssue(ctx, scope.UserID, issueID, current.Version, func(i *domain.Issue) {
			if title, ok := payloadOptionalString(payload, "title"); ok {
				i.Title = title
				i.TitleEdited = true
			}
			if desc, ok := payloadOptionalString(payload, "description"); ok {
				i.Description = desc
			}
			if status, ok := payloadOptionalString(payload, "status"); ok {
				i.Status = status
			}
			if wt, ok := payload["worktree_hint"].(bool); ok {
				i.WorktreeHint = wt
			}
		})
		if err != nil {
			return failErr("issue_update_failed", "更新任务失败", err)
		}
		return success(map[string]any{
			"issue": updated,
			"url":   "/issues?project=" + updated.ProjectID + "&issue=" + updated.ID,
		})

	case "issue_comment_post":
		issueID := payloadString(payload, "issue_id")
		body := payloadString(payload, "body")
		if issueID == "" || body == "" {
			return fail("invalid_argument", "issue_id 和 body 不能为空")
		}
		var mentioned []string
		if rawMentioned, supplied := payload["mentioned_agent_ids"]; supplied && rawMentioned != nil {
			var valid bool
			mentioned, valid = strictStringSlice(rawMentioned)
			if !valid {
				return fail("invalid_argument", "mentioned_agent_ids 必须是字符串数组")
			}
		}
		issue, err := repo.GetIssue(ctx, scope.UserID, issueID)
		if err != nil {
			return failErr("issue_not_found", "任务不存在", err)
		}
		comment, err := repo.CreateIssueComment(ctx, scope.UserID, domain.IssueComment{
			IssueID:      issueID,
			AuthorKind:   domain.IssueCommentAuthorUser,
			AuthorUserID: scope.UserID,
			Body:         body,
		}, mentioned)
		if err != nil {
			return failErr("comment_failed", "发布任务评论失败", err)
		}
		exec := success(map[string]any{
			"comment": comment,
			"url":     "/issues?project=" + issue.ProjectID + "&issue=" + issue.ID + "&comment=" + comment.ID,
		})
		if len(mentioned) > 0 {
			exec.ActivationIssueID = issue.ID
		}
		return exec

	case "agent_create":
		name := payloadString(payload, "name")
		serviceID := payloadString(payload, "agent_service_id")
		if name == "" || serviceID == "" {
			return fail("invalid_argument", "name 和 agent_service_id 不能为空")
		}
		var skillIDs []string
		if rawSkills, supplied := payload["skill_version_ids"]; supplied && rawSkills != nil {
			var valid bool
			skillIDs, valid = strictStringSlice(rawSkills)
			if !valid {
				return fail("invalid_argument", "skill_version_ids 必须是字符串数组")
			}
		}
		agent, err := repo.CreateConfiguredAgent(ctx, scope.UserID, domain.Agent{
			ComputerID:     scope.ComputerID,
			AgentServiceID: serviceID,
			Model:          payloadString(payload, "model"),
			Name:           name,
			Note:           payloadString(payload, "note"),
			Status:         domain.AgentActive,
		}, payloadString(payload, "system_prompt"), skillIDs)
		if err != nil {
			return failErr("agent_create_failed", "创建 Agent 失败", err)
		}
		return success(map[string]any{"agent": agent, "url": "/agents?agent=" + agent.ID})

	case "agent_update":
		agentID := payloadString(payload, "agent_id")
		if agentID == "" {
			return fail("invalid_argument", "缺少 agent_id")
		}
		current, err := repo.GetAgent(ctx, scope.UserID, agentID)
		if err != nil {
			return failErr("agent_not_found", "Agent 不存在", err)
		}
		var patch store.AgentConfigurationPatch
		if v, ok := payloadOptionalString(payload, "name"); ok {
			patch.Name = &v
		}
		if v, ok := payloadOptionalString(payload, "note"); ok {
			patch.Note = &v
		}
		if v, ok := payloadOptionalString(payload, "status"); ok {
			patch.Status = &v
		}
		if v, ok := payloadOptionalString(payload, "model"); ok {
			patch.Model = &v
		}
		if v, ok := payloadOptionalString(payload, "system_prompt"); ok {
			patch.SystemPrompt = &v
		}
		if v, ok := payloadOptionalString(payload, "agent_service_id"); ok {
			patch.AgentServiceID = &v
		}
		if rawSkills, supplied := payload["skill_version_ids"]; supplied && rawSkills != nil {
			skills, valid := strictStringSlice(rawSkills)
			if !valid {
				return fail("invalid_argument", "skill_version_ids 必须是字符串数组")
			}
			patch.SkillVersionIDs = skills
		}
		updated, err := repo.UpdateConfiguredAgent(ctx, scope.UserID, agentID, current.Version, patch)
		if err != nil {
			return failErr("agent_update_failed", "更新 Agent 失败", err)
		}
		return success(map[string]any{"agent": updated, "url": "/agents?agent=" + updated.ID})

	case "schedule_create":
		projectID := payloadString(payload, "project_id")
		if projectID == "" {
			projectID = domain.DefaultProjectID(scope.ComputerID)
		}
		name := payloadString(payload, "name")
		agentID := payloadString(payload, "agent_id")
		promptText := payloadString(payload, "prompt")
		scheduleKind := payloadString(payload, "schedule_kind")
		if name == "" || agentID == "" || promptText == "" || scheduleKind == "" {
			return fail("invalid_argument", "name、agent_id、prompt 和 schedule_kind 不能为空")
		}
		times, validTimes := optionalStringSlice(payload, "times")
		if !validTimes {
			return fail("invalid_argument", "times 必须是字符串数组")
		}
		weekdays, validDays := optionalIntSlice(payload, "weekdays")
		if !validDays {
			return fail("invalid_argument", "weekdays 必须是整数数组")
		}
		timezone := payloadString(payload, "timezone")
		if timezone == "" {
			timezone = "UTC"
		}
		issueMode := payloadString(payload, "issue_mode")
		if issueMode == "" {
			issueMode = "new"
		}
		concurrency := payloadString(payload, "concurrency_policy")
		if concurrency == "" {
			concurrency = "forbid"
		}
		misfire := payloadString(payload, "misfire_policy")
		if misfire == "" {
			misfire = "skip"
		}
		enabled := true
		if rawEnabled, exists := payload["enabled"]; exists {
			if b, ok := rawEnabled.(bool); ok {
				enabled = b
			}
		}
		task := domain.ScheduledTask{
			ProjectID:          projectID,
			Name:               name,
			TitleEdited:        true,
			Enabled:            enabled,
			ScheduleKind:       scheduleKind,
			ScheduleExpression: payloadString(payload, "schedule_expression"),
			Times:              times,
			Weekdays:           weekdays,
			IssueMode:          issueMode,
			IssueID:            payloadString(payload, "issue_id"),
			Timezone:           timezone,
			Prompt:             []domain.ContentBlock{{Type: "text", Text: promptText}},
			AgentID:            agentID,
			ConcurrencyPolicy:  concurrency,
			MisfirePolicy:      misfire,
		}
		created, err := repo.CreateScheduledTask(ctx, scope.UserID, task)
		if err != nil {
			return failErr("schedule_create_failed", "创建定时任务失败", err)
		}
		return success(map[string]any{"schedule": created, "url": "/schedules?project=" + created.ProjectID})

	case "schedule_update":
		scheduleID := payloadString(payload, "schedule_id")
		if scheduleID == "" {
			return fail("invalid_argument", "缺少 schedule_id")
		}
		current, err := repo.GetScheduledTask(ctx, scope.UserID, scheduleID)
		if err != nil {
			return failErr("schedule_not_found", "定时任务不存在", err)
		}
		times, validTimes := optionalStringSlice(payload, "times")
		if !validTimes {
			return fail("invalid_argument", "times 必须是字符串数组")
		}
		weekdays, validDays := optionalIntSlice(payload, "weekdays")
		if !validDays {
			return fail("invalid_argument", "weekdays 必须是整数数组")
		}
		updated, err := repo.UpdateScheduledTask(ctx, scope.UserID, scheduleID, current.Version, func(t *domain.ScheduledTask) {
			if v, ok := payloadOptionalString(payload, "name"); ok {
				t.Name = v
				t.TitleEdited = true
			}
			if v, ok := payloadOptionalString(payload, "agent_id"); ok {
				t.AgentID = v
			}
			if v, ok := payloadOptionalString(payload, "prompt"); ok {
				t.Prompt = []domain.ContentBlock{{Type: "text", Text: v}}
			}
			if v, ok := payloadOptionalString(payload, "schedule_kind"); ok {
				t.ScheduleKind = v
			}
			if v, ok := payloadOptionalString(payload, "schedule_expression"); ok {
				t.ScheduleExpression = v
			}
			if _, exists := payload["times"]; exists {
				t.Times = times
			}
			if _, exists := payload["weekdays"]; exists {
				t.Weekdays = weekdays
			}
			if v, ok := payloadOptionalString(payload, "timezone"); ok {
				t.Timezone = v
			}
			if v, ok := payloadOptionalString(payload, "issue_mode"); ok {
				t.IssueMode = v
			}
			if v, ok := payloadOptionalString(payload, "issue_id"); ok {
				t.IssueID = v
			}
			if rawEnabled, exists := payload["enabled"]; exists {
				if b, ok := rawEnabled.(bool); ok {
					t.Enabled = b
				}
			}
		})
		if err != nil {
			return failErr("schedule_update_failed", "更新定时任务失败", err)
		}
		return success(map[string]any{"schedule": updated, "url": "/schedules?project=" + updated.ProjectID})

	case "schedule_toggle":
		scheduleID := payloadString(payload, "schedule_id")
		enabled, hasEnabled := payload["enabled"].(bool)
		if scheduleID == "" || !hasEnabled {
			return fail("invalid_argument", "schedule_id 和 enabled 必填")
		}
		current, err := repo.GetScheduledTask(ctx, scope.UserID, scheduleID)
		if err != nil {
			return failErr("schedule_not_found", "定时任务不存在", err)
		}
		updated, err := repo.UpdateScheduledTask(ctx, scope.UserID, scheduleID, current.Version, func(t *domain.ScheduledTask) {
			t.Enabled = enabled
		})
		if err != nil {
			return failErr("schedule_toggle_failed", "切换定时任务状态失败", err)
		}
		return success(map[string]any{"schedule": updated, "url": "/schedules?project=" + updated.ProjectID})

	case "schedule_run_now":
		scheduleID := payloadString(payload, "schedule_id")
		if scheduleID == "" {
			return fail("invalid_argument", "缺少 schedule_id")
		}
		task, err := repo.GetScheduledTask(ctx, scope.UserID, scheduleID)
		if err != nil {
			return failErr("schedule_not_found", "定时任务不存在", err)
		}
		now := time.Now().UTC()
		triggerKey := "manual:personal:" + request.RequestID
		taskRun, _, err := repo.TriggerScheduledTask(ctx, task.ID, triggerKey, now)
		if err != nil {
			return failErr("schedule_run_failed", "立即触发定时任务失败", err)
		}
		return Execution{
			Result: nodeprotocol.NodeRequestResult{
				RequestID: request.RequestID,
				OK:        true,
				Data: map[string]any{
					"scheduled_task_run": taskRun,
					"url":                "/schedules?project=" + task.ProjectID,
				},
			},
			ActivationIssueID: taskRun.IssueID,
			WakeDispatcher:    true,
		}

	case "resource_add":
		projectID := payloadString(payload, "project_id")
		kind := payloadString(payload, "kind")
		name := payloadString(payload, "name")
		if projectID == "" || kind == "" || name == "" {
			return fail("invalid_argument", "project_id、kind 和 name 不能为空")
		}
		created, err := repo.CreateResource(ctx, scope.UserID, domain.ProjectResource{
			ProjectID: projectID,
			Kind:      kind,
			Name:      name,
			Path:      payloadString(payload, "path"),
			URL:       payloadString(payload, "url"),
		})
		if err != nil {
			return failErr("resource_add_failed", "添加项目资源失败", err)
		}
		return success(map[string]any{"resource": created, "url": "/resources?project=" + created.ProjectID})

	case "memory_create":
		projectID := payloadString(payload, "project_id")
		key := payloadString(payload, "key")
		kind := payloadString(payload, "kind")
		title := payloadString(payload, "title")
		content := payloadString(payload, "content")
		if projectID == "" || key == "" || kind == "" || title == "" || content == "" {
			return fail("invalid_argument", "project_id、key、kind、title 和 content 不能为空")
		}
		entry, err := repo.CreateMemory(ctx, scope.UserID, domain.ProjectMemoryEntry{
			ProjectID:  projectID,
			Key:        key,
			Kind:       kind,
			Title:      title,
			Content:    content,
			SourceType: "assistant",
			SourceRef:  scope.AssistantSessionID,
		}, scope.AssistantSessionID)
		if err != nil {
			return failErr("memory_create_failed", "创建项目记忆失败", err)
		}
		return success(map[string]any{"memory": entry, "url": "/memories?project=" + entry.ProjectID})

	case "memory_update":
		projectID := payloadString(payload, "project_id")
		memoryID := payloadString(payload, "memory_id")
		title := payloadString(payload, "title")
		content := payloadString(payload, "content")
		if projectID == "" || memoryID == "" || title == "" || content == "" {
			return fail("invalid_argument", "project_id、memory_id、title 和 content 不能为空")
		}
		current, err := repo.GetMemory(ctx, scope.UserID, projectID, memoryID)
		if err != nil {
			return failErr("memory_not_found", "项目记忆不存在", err)
		}
		updated, err := repo.UpdateMemory(ctx, scope.UserID, projectID, memoryID, current.Version, title, content, scope.AssistantSessionID)
		if err != nil {
			return failErr("memory_update_failed", "更新项目记忆失败", err)
		}
		return success(map[string]any{"memory": updated, "url": "/memories?project=" + updated.ProjectID})

	case "memory_archive":
		projectID := payloadString(payload, "project_id")
		memoryID := payloadString(payload, "memory_id")
		if projectID == "" || memoryID == "" {
			return fail("invalid_argument", "project_id 和 memory_id 不能为空")
		}
		current, err := repo.GetMemory(ctx, scope.UserID, projectID, memoryID)
		if err != nil {
			return failErr("memory_not_found", "项目记忆不存在", err)
		}
		if err := repo.ArchiveMemory(ctx, scope.UserID, projectID, memoryID, current.Version); err != nil {
			return failErr("memory_archive_failed", "归档项目记忆失败", err)
		}
		return success(map[string]any{"archived": true, "memory_id": memoryID, "url": "/memories?project=" + projectID})

	case "memory_restore":
		projectID := payloadString(payload, "project_id")
		memoryID := payloadString(payload, "memory_id")
		if projectID == "" || memoryID == "" {
			return fail("invalid_argument", "project_id 和 memory_id 不能为空")
		}
		archived, err := repo.ListArchivedMemories(ctx, scope.UserID, projectID)
		if err != nil {
			return failErr("memories_failed", "读取已归档记忆失败", err)
		}
		var targetVersion int64
		found := false
		for _, item := range archived {
			if item.ID == memoryID {
				targetVersion = item.Version
				found = true
				break
			}
		}
		if !found {
			return fail("not_found", "未找到对应的已归档项目记忆")
		}
		restored, err := repo.RestoreMemory(ctx, scope.UserID, projectID, memoryID, targetVersion)
		if err != nil {
			return failErr("memory_restore_failed", "恢复项目记忆失败", err)
		}
		return success(map[string]any{"memory": restored, "url": "/memories?project=" + restored.ProjectID})

	case "inspiration_create":
		title := payloadString(payload, "title")
		markdown := payloadString(payload, "markdown")
		if title == "" {
			return fail("invalid_argument", "灵感标题不能为空")
		}
		completed, _ := payload["completed"].(bool)
		note, err := repo.CreateInspiration(ctx, scope.UserID, commentRequestKey(request), domain.Inspiration{
			ProjectID: payloadString(payload, "project_id"),
			Title:     title,
			Markdown:  markdown,
			Completed: completed,
		})
		if err != nil {
			return failErr("inspiration_create_failed", "创建灵感失败", err)
		}
		return success(map[string]any{"inspiration": note, "url": "/inspirations?note=" + note.ID})

	case "inspiration_update":
		inspirationID := payloadString(payload, "inspiration_id")
		if inspirationID == "" {
			return fail("invalid_argument", "缺少 inspiration_id")
		}
		current, err := repo.GetInspiration(ctx, scope.UserID, inspirationID)
		if err != nil {
			return failErr("inspiration_not_found", "灵感不存在", err)
		}
		var patch domain.InspirationPatch
		if v, ok := payloadOptionalString(payload, "project_id"); ok {
			patch.ProjectID = &v
		}
		if v, ok := payloadOptionalString(payload, "title"); ok {
			patch.Title = &v
		}
		if v, ok := payloadOptionalString(payload, "markdown"); ok {
			patch.Markdown = &v
		}
		if rawCompleted, exists := payload["completed"]; exists {
			if b, ok := rawCompleted.(bool); ok {
				patch.Completed = &b
			}
		}
		updated, err := repo.UpdateInspiration(ctx, scope.UserID, inspirationID, current.Version, patch)
		if err != nil {
			return failErr("inspiration_update_failed", "更新灵感失败", err)
		}
		return success(map[string]any{"inspiration": updated, "url": "/inspirations?note=" + updated.ID})

	case "preferences_update":
		current, err := repo.GetUserPreferences(ctx, scope.UserID)
		if err != nil {
			return failErr("preferences_failed", "读取当前用户偏好失败", err)
		}
		locale := current.Locale
		localeExplicit := current.LocaleExplicit
		if v, ok := payloadOptionalString(payload, "locale"); ok && v != "" {
			canonical, valid := domain.NormalizeLocale(v)
			if !valid {
				return fail("invalid_argument", "不支持的语言设置")
			}
			locale = canonical
			localeExplicit = true
		}
		theme := current.Theme
		if v, ok := payloadOptionalString(payload, "theme"); ok && v != "" {
			if !domain.IsSupportedTheme(v) {
				return fail("invalid_argument", "theme 必须为 system、light 或 dark")
			}
			theme = v
		}
		allowWrite := current.AllowWrite
		if rawAllow, exists := payload["allow_write"]; exists {
			if b, ok := rawAllow.(bool); ok {
				allowWrite = b
			}
		}
		approvalMode := current.ApprovalMode
		if v, ok := payloadOptionalString(payload, "approval_mode"); ok && v != "" {
			if !domain.IsSupportedApprovalMode(v) {
				return fail("invalid_argument", "approval_mode 必须为 full_access、auto_edits 或 supervised")
			}
			approvalMode = v
		}
		var appearance *domain.Appearance
		if rawApp, exists := payload["appearance"]; exists && rawApp != nil {
			encoded, mErr := json.Marshal(rawApp)
			if mErr != nil {
				return fail("invalid_argument", "appearance 参数无效")
			}
			var parsed domain.Appearance
			if uErr := json.Unmarshal(encoded, &parsed); uErr != nil {
				return failErr("invalid_argument", "appearance 参数无效", uErr)
			}
			appearance = &parsed
		}
		updated, err := repo.UpdateUserPreferences(ctx, scope.UserID, current.Version, locale, theme, allowWrite, localeExplicit, appearance, approvalMode)
		if err != nil {
			return failErr("preferences_update_failed", "更新用户偏好失败", err)
		}
		return success(map[string]any{"preferences": updated})

	case "provider_configure":
		setup := s.currentModelSetup()
		if setup == nil {
			return fail("capability_unsupported", "本机 Runtime 不支持模型供应商配置")
		}
		provider := payloadString(payload, "provider")
		presetID := payloadString(payload, "preset_id")
		model := payloadString(payload, "model")
		baseURL := payloadString(payload, "base_url")
		apiKey := payloadString(payload, "api_key")
		if provider == "" || presetID == "" || model == "" {
			return fail("invalid_argument", "provider、preset_id 和 model 不能为空")
		}
		saveCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
		defer cancel()
		view, err := setup.SaveModelProvider(saveCtx, provider, nodeprotocol.ModelProviderInput{
			PresetID: presetID,
			BaseURL:  baseURL,
			Model:    model,
			APIKey:   apiKey,
		})
		if err != nil {
			// Never echo raw provider errors or submitted API keys.
			return fail("model_provider_failed", "配置模型供应商失败，请检查配置后重试")
		}
		return success(map[string]any{
			"provider":           provider,
			"model_provider":     view,
			"api_key_configured": view.KeyConfigured,
		})

	case "approval_decide":
		approvalID := payloadString(payload, "approval_id")
		decision := payloadString(payload, "decision")
		decisionScope := payloadString(payload, "scope")
		if approvalID == "" || (decision != "approved" && decision != "denied") {
			return fail("invalid_argument", "approval_id 必填，decision 必须为 approved 或 denied")
		}
		current, err := repo.GetApproval(ctx, scope.UserID, approvalID)
		if err != nil {
			return failErr("approval_not_found", "审批请求不存在", err)
		}
		updated, err := repo.DecideApproval(ctx, scope.UserID, approvalID, current.Version, current.ActionDigest, decision, decisionScope)
		if err != nil {
			return failErr("approval_decide_failed", "处理审批失败", err)
		}
		return Execution{
			Result: nodeprotocol.NodeRequestResult{
				RequestID: request.RequestID,
				OK:        true,
				Data:      map[string]any{"approval": updated},
			},
			WakeDispatcher: true,
		}

	// --- High-Risk Irreversible tools (2-step cross-turn confirmation) ---
	case "project_delete":
		projectID := payloadString(payload, "project_id")
		if projectID == "" {
			return fail("invalid_argument", "缺少 project_id")
		}
		current, err := repo.GetProject(ctx, scope.UserID, projectID)
		if err != nil {
			return failErr("project_not_found", "项目不存在", err)
		}
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, projectID, payload,
			"删除项目「"+current.Name+"」及其关联视图为高风险不可逆操作。请向用户确认并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		if err := repo.DeleteProject(ctx, scope.UserID, projectID, current.Version); err != nil {
			return failErr("project_delete_failed", "删除项目失败", err)
		}
		return success(map[string]any{"deleted": true, "project_id": projectID})

	case "agent_delete":
		agentID := payloadString(payload, "agent_id")
		if agentID == "" {
			return fail("invalid_argument", "缺少 agent_id")
		}
		current, err := repo.GetAgent(ctx, scope.UserID, agentID)
		if err != nil {
			return failErr("agent_not_found", "Agent 不存在", err)
		}
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, agentID, payload,
			"删除 Agent「"+current.Name+"」为高风险不可逆操作。请向用户确认并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		if err := repo.DeleteAgent(ctx, scope.UserID, agentID, current.Version); err != nil {
			return failErr("agent_delete_failed", "删除 Agent 失败", err)
		}
		return success(map[string]any{"deleted": true, "agent_id": agentID})

	case "resource_delete":
		resourceID := payloadString(payload, "resource_id")
		if resourceID == "" {
			return fail("invalid_argument", "缺少 resource_id")
		}
		current, err := repo.GetProjectResource(ctx, scope.UserID, resourceID)
		if err != nil {
			return failErr("resource_not_found", "资源不存在", err)
		}
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, resourceID, payload,
			"从项目移除资源「"+current.Name+"」为高风险操作。请向用户确认并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		if err := repo.DeleteResource(ctx, scope.UserID, resourceID, current.Version); err != nil {
			return failErr("resource_delete_failed", "删除资源失败", err)
		}
		return success(map[string]any{"deleted": true, "resource_id": resourceID})

	case "schedule_delete":
		scheduleID := payloadString(payload, "schedule_id")
		if scheduleID == "" {
			return fail("invalid_argument", "缺少 schedule_id")
		}
		current, err := repo.GetScheduledTask(ctx, scope.UserID, scheduleID)
		if err != nil {
			return failErr("schedule_not_found", "定时任务不存在", err)
		}
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, scheduleID, payload,
			"删除定时任务「"+current.Name+"」为高风险不可逆操作。请向用户确认并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		if err := repo.DeleteScheduledTask(ctx, scope.UserID, scheduleID, current.Version); err != nil {
			return failErr("schedule_delete_failed", "删除定时任务失败", err)
		}
		return success(map[string]any{"deleted": true, "schedule_id": scheduleID})

	case "inspiration_delete":
		inspirationID := payloadString(payload, "inspiration_id")
		if inspirationID == "" {
			return fail("invalid_argument", "缺少 inspiration_id")
		}
		current, err := repo.GetInspiration(ctx, scope.UserID, inspirationID)
		if err != nil {
			return failErr("inspiration_not_found", "灵感不存在", err)
		}
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, inspirationID, payload,
			"删除灵感「"+current.Title+"」为高风险不可逆操作。请向用户确认并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		if err := repo.DeleteInspiration(ctx, scope.UserID, inspirationID, current.Version); err != nil {
			return failErr("inspiration_delete_failed", "删除灵感失败", err)
		}
		return success(map[string]any{"deleted": true, "inspiration_id": inspirationID})

	case "work_records_clear":
		query := domain.WorkQuery{
			Search: payloadString(payload, "search"),
			From:   payloadString(payload, "from"),
			Until:  payloadString(payload, "until"),
		}
		if rawFilter, exists := payload["filter"]; exists && rawFilter != nil {
			encoded, mErr := json.Marshal(rawFilter)
			if mErr != nil {
				return fail("invalid_argument", "filter 参数无效")
			}
			var parsed domain.WorkCondition
			if uErr := json.Unmarshal(encoded, &parsed); uErr != nil {
				return fail("invalid_argument", "filter 参数无效")
			}
			query.Filter = &parsed
		}
		targetKeyBytes, _ := json.Marshal(query)
		targetID := string(targetKeyBytes)
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, targetID, payload,
			"清理符合条件的工作记录为高风险不可逆操作。请向用户确认清理范围并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		cleared, err := repo.ClearWorkRecords(ctx, scope.UserID, query)
		if err != nil {
			return failErr("work_records_clear_failed", "清理工作记录失败", err)
		}
		return success(map[string]any{"cleared_count": cleared})

	case "run_stop":
		runID := payloadString(payload, "run_id")
		if runID == "" {
			return fail("invalid_argument", "缺少 run_id")
		}
		if _, err := repo.GetRun(ctx, scope.UserID, runID); err != nil {
			return failErr("run_not_found", "运行不存在", err)
		}
		if challenge, ok := s.requireConfirmation(scope.AssistantSessionID, request.RunID, request.Tool, runID, payload,
			"停止正在执行的 Run ("+runID+") 会中断 Agent 当前工作。请向用户确认并在下一轮回复后重试。"); !ok {
			return success(challenge)
		}
		mode := payloadString(payload, "mode")
		stopped, err := repo.StopRun(ctx, scope.UserID, runID, mode)
		if err != nil {
			return failErr("run_stop_failed", "停止运行失败", err)
		}
		return Execution{
			Result: nodeprotocol.NodeRequestResult{
				RequestID: request.RequestID,
				OK:        true,
				Data:      map[string]any{"run": stopped},
			},
			WakeDispatcher: true,
		}

	default:
		return fail("unknown_tool", "未知个人助理工具: "+request.Tool)
	}
}

// requireConfirmation enforces 2-step cross-turn confirmation for high-risk
// irreversible actions. A token issued in run R cannot be redeemed in run R,
// preventing same-turn LLM self-confirmation.
func (s *Service) requireConfirmation(
	sessionID, currentRunID, tool, targetID string,
	payload map[string]any,
	warning string,
) (map[string]any, bool) {
	now := time.Now().UTC()
	confirmed, _ := payload["confirmed"].(bool)
	token := payloadString(payload, "confirm_token")

	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()

	if s.pendingConfirmations == nil {
		s.pendingConfirmations = make(map[string]pendingConfirmation)
	}
	for k, entry := range s.pendingConfirmations {
		if !entry.expiresAt.After(now) {
			delete(s.pendingConfirmations, k)
		}
	}

	if confirmed && token != "" {
		if entry, exists := s.pendingConfirmations[token]; exists &&
			entry.expiresAt.After(now) &&
			entry.sessionID == sessionID &&
			entry.tool == tool &&
			entry.targetID == targetID &&
			entry.issuedRunID != currentRunID {
			delete(s.pendingConfirmations, token)
			return nil, true
		}
	}

	newToken := newConfirmToken()
	s.pendingConfirmations[newToken] = pendingConfirmation{
		sessionID:   sessionID,
		issuedRunID: currentRunID,
		tool:        tool,
		targetID:    targetID,
		expiresAt:   now.Add(personalConfirmTTL),
	}
	return map[string]any{
		"requires_confirmation": true,
		"confirm_token":         newToken,
		"action":                tool,
		"target_id":             targetID,
		"warning":               warning,
	}, false
}

func newConfirmToken() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	return "cfm_" + hex.EncodeToString(raw)
}

func payloadString(payload map[string]any, key string) string {
	value, _ := payload[key].(string)
	return strings.TrimSpace(value)
}

func payloadOptionalString(payload map[string]any, key string) (string, bool) {
	raw, exists := payload[key]
	if !exists || raw == nil {
		return "", false
	}
	value, ok := raw.(string)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(value), true
}

func payloadInt(payload map[string]any, key string, fallback int) int {
	raw, exists := payload[key]
	if !exists || raw == nil {
		return fallback
	}
	value, err := int64FromAny(raw)
	if err != nil {
		return fallback
	}
	return int(value)
}

func optionalStringSlice(payload map[string]any, key string) ([]string, bool) {
	raw, exists := payload[key]
	if !exists || raw == nil {
		return nil, true
	}
	return strictStringSlice(raw)
}

func optionalIntSlice(payload map[string]any, key string) ([]int, bool) {
	raw, exists := payload[key]
	if !exists || raw == nil {
		return nil, true
	}
	switch typed := raw.(type) {
	case []int:
		return append([]int(nil), typed...), true
	case []any:
		out := make([]int, 0, len(typed))
		for _, item := range typed {
			n, err := int64FromAny(item)
			if err != nil {
				return nil, false
			}
			out = append(out, int(n))
		}
		return out, true
	default:
		return nil, false
	}
}
