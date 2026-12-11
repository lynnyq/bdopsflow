package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lynnyq/bdopsflow/scheduler/internal/metrics"
	"github.com/lynnyq/bdopsflow/scheduler/internal/model"
	"github.com/lynnyq/bdopsflow/scheduler/internal/service"
)

const (
	TimeResponseFormat       = time.RFC3339Nano
	ExecutorHeartbeatTimeout = 30 // 心跳超时时间（秒）
)

// isExecutorOnline 检查执行器是否真正在线（考虑心跳超时）
func isExecutorOnline(exec *model.Executor) bool {
	if exec.Status != "online" {
		return false
	}
	if !exec.LastHeartbeat.Valid {
		return false
	}
	localTime := service.ConvertToLocalTime(exec.LastHeartbeat.Time)
	return time.Since(localTime) <= time.Duration(ExecutorHeartbeatTimeout)*time.Second
}

func safeString(s string) string {
	if s == "" {
		return ""
	}
	return strings.TrimSpace(s)
}

func safeTimePtr(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.Format(TimeResponseFormat)
	return &s
}

type TaskHandler struct {
	svc TaskServicer
}

func NewTaskHandler(svc *service.SchedulerService) *TaskHandler {
	return &TaskHandler{svc: svc}
}

func newTaskHandlerWithSvc(svc TaskServicer) *TaskHandler {
	return &TaskHandler{svc: svc}
}

func (h *TaskHandler) List(c *gin.Context) {
	ctx := c.Request.Context()

	defer func() {
		if r := recover(); r != nil {
			slog.Error("TaskHandler.List: panic recovered", "panic", r)
			Fail(c, CodeInternalError, "internal server error")
		}
	}()

	slog.Debug("TaskHandler.List: handling request")

	domainID, _ := c.Get("current_domain_id")
	userRole, _ := c.Get("role")

	var dID int64
	var role string
	if v, ok := domainID.(int64); ok {
		dID = v
	}
	if v, ok := userRole.(string); ok {
		role = v
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	// 构造过滤参数
	filter := model.TaskListFilter{
		DomainID: dID,
		Role:     role,
		Page:     page,
		PageSize: pageSize,
		Name:     safeString(c.Query("search")),
		Type:     safeString(c.Query("type")),
	}
	if cbStr := c.Query("created_by"); cbStr != "" {
		if createdBy, parseErr := strconv.ParseInt(cbStr, 10, 64); parseErr == nil {
			filter.CreatedBy = createdBy
		}
	}
	// is_enabled: "true"→true, "false"→false, 其他/空→不过滤
	if enStr := c.Query("is_enabled"); enStr != "" {
		if enStr == "true" {
			t := true
			filter.IsEnabled = &t
		} else if enStr == "false" {
			f := false
			filter.IsEnabled = &f
		}
	}

	bdopsflow_tasks, total, err := h.svc.ListTasksWithFilter(ctx, filter)
	if err != nil {
		slog.Error("TaskHandler.List: failed to list bdopsflow_tasks", "error", err)
		FailFromError(c, err)
		return
	}

	Success(c, gin.H{"items": bdopsflow_tasks, "total": total})
}

func (h *TaskHandler) Get(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		slog.Warn("TaskHandler.Get: invalid id", "id_str", idStr, "error", err)
		BadRequest(c, "invalid id")
		return
	}

	if id <= 0 {
		slog.Warn("TaskHandler.Get: id must be positive", "id", id)
		BadRequest(c, "id must be positive")
		return
	}

	ctx := c.Request.Context()
	task, err := h.svc.GetTaskByID(ctx, id)
	if err != nil {
		slog.Error("TaskHandler.Get: failed to get task", "id", id, "error", err)
		NotFound(c, "task not found")
		return
	}
	// 按当前领域隔离：非当前领域的任务不可见
	if d := currentDomainID(c); d > 0 && task.DomainID != d {
		NotFound(c, "task not found")
		return
	}
	Success(c, task)
}

func (h *TaskHandler) Create(c *gin.Context) {
	var req struct {
		Name               string      `json:"name"`
		Type               string      `json:"type"`
		Config             interface{} `json:"config"`
		CronExpression     string      `json:"cron_expression"`
		TimeoutSeconds     int32       `json:"timeout_seconds"`
		RetryMax           int32       `json:"retry_max"`
		RetryDelaySeconds  int32       `json:"retry_delay_seconds"`
		RetryCount         int32       `json:"retry_count"`
		RetryInterval      int32       `json:"retry_interval"`
		IsEnabled          bool        `json:"is_enabled"`
		DomainID           int64       `json:"domain_id"`
		WebhookID          *int64      `json:"webhook_id"`
		WebhookEvents      string      `json:"webhook_events"`
		AssignedExecutorID int64       `json:"assigned_executor_id"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		slog.Warn("TaskHandler.Create: invalid request body", "error", err)
		BadRequest(c, err.Error())
		return
	}

	if safeString(req.Name) == "" {
		slog.Warn("TaskHandler.Create: name is required")
		BadRequest(c, "name is required")
		return
	}
	if safeString(req.Type) == "" {
		slog.Warn("TaskHandler.Create: type is required")
		BadRequest(c, "type is required")
		return
	}

	validTypes := map[string]bool{"http": true, "shell": true}
	if !validTypes[req.Type] {
		slog.Warn("TaskHandler.Create: invalid task type", "type", req.Type)
		BadRequest(c, "无效的任务类型，支持的类型：http、shell")
		return
	}

	// 处理 Config，支持对象和字符串
	configStr := ""
	if req.Config != nil {
		if str, ok := req.Config.(string); ok {
			configStr = str
		} else {
			configBytes, _ := json.Marshal(req.Config)
			configStr = string(configBytes)
		}
	}

	// 兼容新旧字段名
	retryCount := req.RetryCount
	if retryCount < 0 {
		retryCount = req.RetryMax
	}
	if retryCount < 0 {
		retryCount = 0
	}
	if retryCount > 10 {
		retryCount = 10
	}

	retryInterval := req.RetryInterval
	if retryInterval < 0 {
		retryInterval = req.RetryDelaySeconds
	}
	if retryInterval <= 0 && retryCount > 0 {
		retryInterval = 5
	}
	if retryInterval > 3600 {
		retryInterval = 3600
	}

	timeoutSeconds := req.TimeoutSeconds
	if timeoutSeconds < 0 {
		timeoutSeconds = 0
	}
	if timeoutSeconds > 86400 {
		timeoutSeconds = 86400
	}

	// 领域隔离：任务必须归属当前领域，禁止创建到其他领域
	domainID := currentDomainID(c)
	if domainID > 0 && req.DomainID > 0 && req.DomainID != domainID {
		Forbidden(c, "cannot create task in another domain")
		return
	}
	if domainID <= 0 {
		// 无领域上下文时（如内部调用）沿用请求中的领域，缺省为 1
		domainID = req.DomainID
	}
	if domainID <= 0 {
		domainID = 1
	}

	// 处理 AssignedExecutorID，如果为 0 或未指定则设置为 NULL
	var assignedExecutorID interface{}
	if req.AssignedExecutorID > 0 {
		assignedExecutorID = req.AssignedExecutorID
	} else {
		assignedExecutorID = nil
	}

	ctx := c.Request.Context()

	// 检查是否有可用的执行器
	hasAvailableExecutors := true
	executors, err := h.svc.ListExecutorsByDomain(ctx, domainID)
	if err != nil {
		slog.Warn("TaskHandler.Create: failed to list executors", "error", err)
		hasAvailableExecutors = false
	} else {
		availableExecutors := 0
		for _, exec := range executors {
			if isExecutorOnline(exec) && exec.CurrentLoad < exec.Capacity {
				availableExecutors++
			}
		}
		hasAvailableExecutors = availableExecutors > 0
	}

	var query string
	var args []interface{}
	now := time.Now().Format(service.DateTimeFormat)
	ts := int64(timeoutSeconds)
	rc := int64(retryCount)
	ri := int64(retryInterval)

	isEnabled := int64(0)
	if req.IsEnabled && hasAvailableExecutors {
		isEnabled = 1
	}

	// 获取当前用户ID
	userID, _ := c.Get("user_id")
	var createdBy int64 = 1 // 默认值
	if uid, ok := userID.(int64); ok {
		createdBy = uid
	}

	query = `
		INSERT INTO bdopsflow_tasks (name, type, config, cron_expression, timeout_seconds,
		                  retry_count, retry_interval, is_enabled, status, domain_id, webhook_id, webhook_events,
		                  assigned_executor_id, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?, ?, ?, ?)
	`
	args = []interface{}{
		safeString(req.Name), safeString(req.Type), safeString(configStr),
		safeString(req.CronExpression), ts, rc, ri, isEnabled, domainID, req.WebhookID, req.WebhookEvents,
		assignedExecutorID, createdBy, now, now,
	}

	task, err := h.svc.CreateTask(ctx, query, args...)
	if err != nil {
		slog.Error("TaskHandler.Create: failed to create task", "name", req.Name, "error", err)
		FailFromError(c, err)
		return
	}

	slog.Info("TaskHandler.Create: task created", "task_id", task.ID, "name", task.Name)

	// 返回任务和是否有可用执行器的信息
	Created(c, gin.H{
		"task":                    task,
		"has_available_executors": hasAvailableExecutors,
	})
}

func (h *TaskHandler) Update(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		slog.Warn("TaskHandler.Update: invalid id", "id_str", idStr, "error", err)
		BadRequest(c, "invalid id")
		return
	}

	if id <= 0 {
		slog.Warn("TaskHandler.Update: id must be positive", "id", id)
		BadRequest(c, "id must be positive")
		return
	}

	ctx := c.Request.Context()
	// 先获取当前任务
	currentTask, err := h.svc.GetTaskByID(ctx, id)
	if err != nil {
		slog.Error("TaskHandler.Update: task not found", "id", id, "error", err)
		NotFound(c, "task not found")
		return
	}
	// 按当前领域隔离：不能跨领域修改任务
	if d := currentDomainID(c); d > 0 && currentTask.DomainID != d {
		NotFound(c, "task not found")
		return
	}

	// 先读取原始请求体，用于检测字段是否显式携带（区分"未提供"与"显式清空"）
	var bodyBytes []byte
	if c.Request.Body != nil {
		bodyBytes, err = io.ReadAll(c.Request.Body)
		if err != nil {
			slog.Warn("TaskHandler.Update: failed to read request body", "error", err)
			BadRequest(c, "failed to read request body")
			return
		}
	}

	var req struct {
		Name               string      `json:"name"`
		Type               string      `json:"type"`
		Config             interface{} `json:"config"`
		CronExpression     string      `json:"cron_expression"`
		TimeoutSeconds     int32       `json:"timeout_seconds"`
		RetryMax           int32       `json:"retry_max"`
		RetryDelaySeconds  int32       `json:"retry_delay_seconds"`
		RetryCount         int32       `json:"retry_count"`
		RetryInterval      int32       `json:"retry_interval"`
		IsEnabled          *bool       `json:"is_enabled"`
		DomainID           int64       `json:"domain_id"`
		WebhookID          *int64      `json:"webhook_id"`
		WebhookEvents      string      `json:"webhook_events"`
		AssignedExecutorID int64       `json:"assigned_executor_id"`
	}

	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		slog.Warn("TaskHandler.Update: invalid request body", "error", err)
		BadRequest(c, err.Error())
		return
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &fields); err != nil {
		slog.Warn("TaskHandler.Update: invalid request body", "error", err)
		BadRequest(c, err.Error())
		return
	}

	// 更新字段
	if req.Name != "" {
		currentTask.Name = req.Name
	}
	if req.Type != "" {
		validTypes := map[string]bool{"http": true, "shell": true}
		if !validTypes[req.Type] {
			slog.Warn("TaskHandler.Update: invalid task type", "type", req.Type)
			BadRequest(c, "无效的任务类型，支持的类型：http、shell")
			return
		}
		currentTask.Type = req.Type
	}

	// 处理 Config，支持对象和字符串
	if req.Config != nil {
		if str, ok := req.Config.(string); ok {
			currentTask.Config = str
		} else {
			configBytes, _ := json.Marshal(req.Config)
			currentTask.Config = string(configBytes)
		}
	}

	if req.CronExpression != "" || (req.CronExpression == "" && req.Config != nil) { // 允许清空
		currentTask.CronExpression = req.CronExpression
	}
	if req.TimeoutSeconds >= 0 {
		currentTask.TimeoutSeconds = req.TimeoutSeconds
		if currentTask.TimeoutSeconds > 86400 {
			currentTask.TimeoutSeconds = 86400
		}
	}

	if req.RetryCount >= 0 {
		currentTask.RetryCount = req.RetryCount
		if currentTask.RetryCount > 10 {
			currentTask.RetryCount = 10
		}
	} else if req.RetryMax >= 0 {
		currentTask.RetryCount = req.RetryMax
		if currentTask.RetryCount > 10 {
			currentTask.RetryCount = 10
		}
	}

	if req.RetryInterval >= 0 {
		currentTask.RetryInterval = req.RetryInterval
		if currentTask.RetryInterval > 3600 {
			currentTask.RetryInterval = 3600
		}
	} else if req.RetryDelaySeconds >= 0 {
		currentTask.RetryInterval = req.RetryDelaySeconds
		if currentTask.RetryInterval > 3600 {
			currentTask.RetryInterval = 3600
		}
	}
	if currentTask.RetryCount > 0 && currentTask.RetryInterval <= 0 {
		currentTask.RetryInterval = 5
	}

	// 布尔值总是更新（如果提供）
	hasAvailableExecutors := true
	if req.IsEnabled != nil && *req.IsEnabled {
		// 检查是否有可用的执行器
		domainID := currentTask.DomainID
		if req.DomainID > 0 {
			domainID = req.DomainID
		}
		executors, err := h.svc.ListExecutorsByDomain(ctx, domainID)
		if err != nil {
			slog.Warn("TaskHandler.Update: failed to list executors", "error", err)
			hasAvailableExecutors = false
		} else {
			availableExecutors := 0
			for _, exec := range executors {
				if isExecutorOnline(exec) && exec.CurrentLoad < exec.Capacity {
					availableExecutors++
				}
			}
			hasAvailableExecutors = availableExecutors > 0
		}
		if hasAvailableExecutors {
			currentTask.IsEnabled = true
		} else {
			currentTask.IsEnabled = false
		}
	} else if req.IsEnabled != nil {
		currentTask.IsEnabled = *req.IsEnabled
	}

	// 领域隔离：任务只能归属当前领域，禁止通过更新请求迁移到其他领域
	if req.DomainID > 0 && req.DomainID != currentDomainID(c) {
		Forbidden(c, "cannot move task to another domain")
		return
	}
	if req.DomainID > 0 {
		currentTask.DomainID = req.DomainID
	}
	// WebhookID/WebhookEvents/AssignedExecutorID：仅当请求中显式携带该字段时才更新，
	// 避免启用/停用等部分更新请求（只传 is_enabled）误清空已保存的执行器和 Webhook 配置。
	// 显式传 null / "" / 0 仍可清空（与编辑表单行为兼容）。
	if _, ok := fields["webhook_id"]; ok {
		currentTask.WebhookID = req.WebhookID
	}
	if _, ok := fields["webhook_events"]; ok {
		currentTask.WebhookEvents = req.WebhookEvents
	}
	if _, ok := fields["assigned_executor_id"]; ok {
		currentTask.AssignedExecutorID = req.AssignedExecutorID
	}

	slog.Info("TaskHandler.Update: updating task",
		"id", id,
		"is_enabled", currentTask.IsEnabled,
		"cron_expression", currentTask.CronExpression)

	err = h.svc.UpdateTask(ctx, id, currentTask)
	if err != nil {
		slog.Error("TaskHandler.Update: failed to update task", "id", id, "error", err)
		FailFromError(c, err)
		return
	}

	// 返回更新后的任务
	updatedTask, err := h.svc.GetTaskByID(ctx, id)
	if err != nil {
		slog.Error("TaskHandler.Update: failed to get updated task", "id", id, "error", err)
	} else {
		Success(c, gin.H{
			"task":                    updatedTask,
			"has_available_executors": hasAvailableExecutors,
		})
		return
	}

	slog.Info("TaskHandler.Update: task updated", "id", id)
	Success(c, gin.H{
		"task":                    currentTask,
		"has_available_executors": hasAvailableExecutors,
	})
}

func (h *TaskHandler) Delete(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		slog.Warn("TaskHandler.Delete: invalid id", "id_str", idStr, "error", err)
		BadRequest(c, "invalid id")
		return
	}

	if id <= 0 {
		slog.Warn("TaskHandler.Delete: id must be positive", "id", id)
		BadRequest(c, "id must be positive")
		return
	}

	ctx := c.Request.Context()
	// 按当前领域隔离：不能跨领域删除任务
	task, getErr := h.svc.GetTaskByID(ctx, id)
	if d := currentDomainID(c); getErr != nil || (d > 0 && task.DomainID != d) {
		NotFound(c, "task not found")
		return
	}
	err = h.svc.DeleteTask(ctx, id)
	if err != nil {
		slog.Error("TaskHandler.Delete: failed to delete task", "id", id, "error", err)
		FailFromError(c, err)
		return
	}

	slog.Info("TaskHandler.Delete: task deleted", "id", id)
	SuccessWithMessage(c, "deleted", nil)
}

func (h *TaskHandler) Trigger(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		slog.Warn("TaskHandler.Trigger: invalid id", "id_str", idStr, "error", err)
		BadRequest(c, "invalid id")
		return
	}

	if id <= 0 {
		slog.Warn("TaskHandler.Trigger: id must be positive", "id", id)
		BadRequest(c, "id must be positive")
		return
	}

	if !h.svc.IsLeader() {
		if c.GetHeader("X-Forwarded-By") != "" {
			slog.Error("TaskHandler.Trigger: detected forwarding loop, aborting",
				"task_id", id,
				"path", c.Request.URL.Path,
			)
			ServiceUnavailable(c, "检测到请求转发循环，请检查集群节点配置")
			return
		}
		h.forwardToLeader(c, c.Request.Method, c.Request.URL.Path, c.Request.Body)
		return
	}

	task, getErr := h.svc.GetTaskByID(c.Request.Context(), id)
	if getErr != nil {
		slog.Warn("TaskHandler.Trigger: task not found", "task_id", id, "error", getErr)
		BadRequest(c, "task not found")
		return
	}

	domainID := currentDomainID(c)
	// 按当前领域隔离：所有角色（含系统管理员）只能触发当前领域的任务
	if task.DomainID != domainID {
		slog.Warn("TaskHandler.Trigger: permission denied",
			"task_id", id,
			"task_domain_id", task.DomainID,
			"user_domain_id", domainID,
		)
		Forbidden(c, "permission denied")
		return
	}

	executionID, err := h.svc.TriggerTask(c.Request.Context(), id)
	if err != nil {
		errMsg := err.Error()
		slog.Error("TaskHandler.Trigger: failed to trigger task", "task_id", id, "error", errMsg)

		if strings.Contains(errMsg, "already running") || strings.Contains(errMsg, "already being executed") {
			Fail(c, CodeTaskRunning, "任务正在运行中，请等待当前执行完成")
			return
		}

		domainName := h.svc.GetDomainName(c.Request.Context(), task.DomainID)
		if strings.Contains(errMsg, "no available executor") {
			Fail(c, CodeNoAvailableExecutor, fmt.Sprintf("%s 没有可用的执行器，请联系管理员为 %s 分配执行器", domainName, domainName))
			return
		}

		if strings.Contains(errMsg, "not online") {
			Fail(c, CodeExecutorOffline, "执行器不在线，请检查执行器状态")
			return
		}

		if strings.Contains(errMsg, "no capacity") {
			Fail(c, CodeExecutorNoCapacity, "执行器容量已满，请稍后重试或联系管理员扩容")
			return
		}

		if strings.Contains(errMsg, "dispatch failed") {
			Fail(c, CodeDispatchFailed, "任务分发失败，请检查执行器连接状态")
			return
		}

		Fail(c, CodeInternalError, errMsg)
		return
	}

	slog.Info("TaskHandler.Trigger: task triggered", "task_id", id, "execution_id", executionID)
	metrics.TasksTriggered.WithLabelValues("manual").Inc()
	Success(c, gin.H{"message": "triggered", "execution_id": executionID})
}

func (h *TaskHandler) forwardToLeader(c *gin.Context, method, path string, body io.Reader) {
	ctx := context.WithValue(c.Request.Context(), "authorization", c.GetHeader("Authorization"))
	ctx = context.WithValue(ctx, "content_type", c.GetHeader("Content-Type"))

	// 保持完整的 URL，包括 query 参数
	fullPath := c.Request.URL.RequestURI()

	respBody, statusCode, err := h.svc.ForwardToLeader(ctx, method, fullPath, body)
	if err != nil {
		slog.Error("TaskHandler: failed to forward request to leader",
			"method", method,
			"path", path,
			"error", err,
		)
		ServiceUnavailable(c, fmt.Sprintf("当前节点非主节点，转发请求到主节点失败: %v", err))
		return
	}

	c.Data(statusCode, "application/json", respBody)
}

func (h *TaskHandler) Executions(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		slog.Warn("TaskHandler.Executions: invalid id", "id_str", idStr, "error", err)
		BadRequest(c, "invalid id")
		return
	}

	if id <= 0 {
		slog.Warn("TaskHandler.Executions: id must be positive", "id", id)
		BadRequest(c, "id must be positive")
		return
	}

	ctx := c.Request.Context()
	// 按当前领域隔离：只能查看当前领域任务的执行记录
	task, taskErr := h.svc.GetTaskByID(ctx, id)
	if d := currentDomainID(c); taskErr != nil || (d > 0 && task.DomainID != d) {
		NotFound(c, "task not found")
		return
	}
	executions, err := h.svc.GetTaskExecutions(ctx, id)
	if err != nil {
		slog.Error("TaskHandler.Executions: failed to get executions", "task_id", id, "error", err)
		FailFromError(c, err)
		return
	}

	var response []*TaskExecutionResponse
	for _, exec := range executions {
		response = append(response, toTaskExecutionResponse(exec))
	}

	Success(c, response)
}

func (h *TaskHandler) StreamLogs(c *gin.Context) {
	executionID := c.Query("execution_id")
	if safeString(executionID) == "" {
		slog.Warn("TaskHandler.StreamLogs: execution_id required")
		BadRequest(c, "execution_id required")
		return
	}

	// 按当前领域隔离：不能跨领域查看执行日志
	if d := currentDomainID(c); d > 0 && !h.executionInDomain(c, executionID, d) {
		NotFound(c, "execution not found")
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Access-Control-Allow-Origin", "*")

	slog.Info("TaskHandler.StreamLogs: starting stream",
		"execution_id", executionID, "is_leader", h.svc.IsLeader())

	ctx := c.Request.Context()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	var lastLogID int64
	var lastOutputHash uint64
	var lastErrorHash uint64

	for {
		select {
		case <-ctx.Done():
			slog.Debug("TaskHandler.StreamLogs: context cancelled", "execution_id", executionID)
			return
		case <-ticker.C:
			logs, err := h.svc.GetTaskLogs(ctx, executionID)
			if err != nil {
				slog.Warn("TaskHandler.StreamLogs: failed to get logs", "execution_id", executionID, "error", err)
			} else {
				for _, log := range logs {
					if log.ID > lastLogID {
						lastLogID = log.ID
						data := fmt.Sprintf(`{"id":%d,"execution_id":"%s","task_id":%d,"node_id":"%s","log_level":"%s","message":"%s","log_time":"%s"}`,
							log.ID, log.ExecutionID, log.TaskID, log.NodeID, log.LogLevel,
							escapeJSON(log.Message), log.LogTime.Format(TimeResponseFormat))
						c.Writer.Write([]byte("data: " + data + "\n\n"))
						c.Writer.Flush()
					}
				}
			}

			// 每次轮询都通过 executionID 直接查询执行状态
			// 无论是否有日志（包括任务刚触发还没有日志的场景），都需要检测终态
			// 多调度器部署：非主节点通过 rqlite 读取数据（rqlite 集群同步），无需转发到主节点
			exec, execErr := h.svc.GetExecutionByExecutionID(ctx, executionID)
			if execErr != nil {
				slog.Warn("TaskHandler.StreamLogs: failed to get execution", "execution_id", executionID, "error", execErr)
			} else if exec != nil {
				outputHash := fnvHash(exec.Output)
				errorHash := fnvHash(exec.Error)

				if outputHash != lastOutputHash || errorHash != lastErrorHash {
					lastOutputHash = outputHash
					lastErrorHash = errorHash

					data, _ := json.Marshal(map[string]interface{}{
						"type":       "execution_update",
						"status":     exec.Status,
						"output":     safeString(exec.Output),
						"error":      safeString(exec.Error),
						"start_time": safeTimePtr(exec.StartTime.Time),
						"end_time":   safeTimePtr(exec.EndTime.Time),
					})
					c.Writer.Write([]byte("data: " + string(data) + "\n\n"))
					c.Writer.Flush()
				}

				// 任务进入终态，发送 done 事件并关闭 SSE 连接
				if exec.Status == "success" || exec.Status == "failed" {
					doneData, _ := json.Marshal(map[string]interface{}{
						"status": exec.Status,
					})
					c.Writer.Write([]byte("event: done\ndata: " + string(doneData) + "\n\n"))
					c.Writer.Flush()
					slog.Info("TaskHandler.StreamLogs: task reached terminal state, closing stream",
						"execution_id", executionID, "status", exec.Status)
					return
				}
			}

			c.Writer.Write([]byte(": heartbeat\n\n"))
			c.Writer.Flush()
		}
	}
}

func fnvHash(s string) uint64 {
	const offset64 = 14695981039346656037
	const prime64 = 1099511628211
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	return h
}

type TaskExecutionResponse struct {
	ID           int64   `json:"id"`
	TaskID       int64   `json:"task_id"`
	ExecutionID  string  `json:"execution_id"`
	ExecutorID   int64   `json:"executor_id"`
	ExecutorName *string `json:"executor_name,omitempty"`
	TaskName     *string `json:"task_name,omitempty"`
	TaskType     *string `json:"task_type,omitempty"`
	Status       string  `json:"status"`
	StartTime    *string `json:"start_time,omitempty"`
	EndTime      *string `json:"end_time,omitempty"`
	Output       string  `json:"output,omitempty"`
	Error        string  `json:"error,omitempty"`
	RetryTimes   int32   `json:"retry_times"`
	CreatedAt    string  `json:"created_at"`
}

func toTaskExecutionResponse(exec *model.TaskExecution) *TaskExecutionResponse {
	resp := &TaskExecutionResponse{
		ID:          exec.ID,
		TaskID:      exec.TaskID,
		ExecutionID: exec.ExecutionID,
		ExecutorID:  exec.ExecutorID,
		Status:      exec.Status,
		Output:      exec.Output,
		Error:       exec.Error,
		RetryTimes:  exec.RetryTimes,
		CreatedAt:   exec.CreatedAt.Format(TimeResponseFormat),
	}

	if exec.StartTime.Valid {
		resp.StartTime = safeTimePtr(exec.StartTime.Time)
	}
	if exec.EndTime.Valid {
		resp.EndTime = safeTimePtr(exec.EndTime.Time)
	}

	return resp
}

type TaskLogResponse struct {
	ID          int64  `json:"id"`
	ExecutionID string `json:"execution_id"`
	TaskID      int64  `json:"task_id"`
	ExecutorID  int64  `json:"executor_id,omitempty"`
	NodeID      string `json:"node_id,omitempty"`
	LogLevel    string `json:"log_level,omitempty"`
	Message     string `json:"message,omitempty"`
	LogTime     string `json:"log_time"`
}

func toTaskLogResponse(tl *model.TaskLog) *TaskLogResponse {
	return &TaskLogResponse{
		ID:          tl.ID,
		ExecutionID: tl.ExecutionID,
		TaskID:      tl.TaskID,
		ExecutorID:  tl.ExecutorID,
		NodeID:      tl.NodeID,
		LogLevel:    tl.LogLevel,
		Message:     tl.Message,
		LogTime:     tl.LogTime.Format(TimeResponseFormat),
	}
}

func (h *TaskHandler) CancelExecution(c *gin.Context) {
	executionID := c.Param("execution_id")
	if safeString(executionID) == "" {
		slog.Warn("TaskHandler.CancelExecution: execution_id required")
		BadRequest(c, "execution_id required")
		return
	}

	// 获取操作者信息
	username, _ := c.Get("username")
	cancelledBy := "unknown"
	if u, ok := username.(string); ok && u != "" {
		cancelledBy = u
	}

	ctx := c.Request.Context()
	// 按当前领域隔离：不能取消其他领域的执行
	if d := currentDomainID(c); d > 0 && !h.executionInDomain(c, executionID, d) {
		NotFound(c, "execution not found")
		return
	}
	err := h.svc.CancelExecution(ctx, executionID, cancelledBy)
	if err != nil {
		slog.Error("TaskHandler.CancelExecution: failed to cancel execution", "execution_id", executionID, "error", err)
		if strings.Contains(err.Error(), "not found") {
			NotFound(c, "execution not found")
		} else if strings.Contains(err.Error(), "not running") {
			BadRequest(c, err.Error())
		} else {
			FailFromError(c, err)
		}
		return
	}

	slog.Info("TaskHandler.CancelExecution: execution cancelled", "execution_id", executionID, "cancelled_by", cancelledBy)
	Success(c, gin.H{"message": "execution cancelled", "execution_id": executionID})
}

func (h *TaskHandler) ExecutionLogs(c *gin.Context) {
	executionID := c.Param("execution_id")
	if safeString(executionID) == "" {
		slog.Warn("TaskHandler.ExecutionLogs: executionId required")
		BadRequest(c, "executionId required")
		return
	}

	ctx := c.Request.Context()
	// 按当前领域隔离：不能跨领域查看执行日志
	if d := currentDomainID(c); d > 0 && !h.executionInDomain(c, executionID, d) {
		NotFound(c, "execution not found")
		return
	}
	logs, err := h.svc.GetTaskLogs(ctx, executionID)
	if err != nil {
		slog.Error("TaskHandler.ExecutionLogs: failed to get logs", "execution_id", executionID, "error", err)
		FailFromError(c, err)
		return
	}

	var response []*TaskLogResponse
	for _, log := range logs {
		response = append(response, toTaskLogResponse(log))
	}

	Success(c, response)
}

// executionInDomain 校验执行记录所属任务的领域是否与当前领域一致。
func (h *TaskHandler) executionInDomain(c *gin.Context, executionID string, domainID int64) bool {
	ctx := c.Request.Context()
	exec, err := h.svc.GetExecutionByExecutionID(ctx, executionID)
	if err != nil || exec == nil {
		return false
	}
	task, err := h.svc.GetTaskByID(ctx, exec.TaskID)
	if err != nil || task == nil {
		return false
	}
	return task.DomainID == domainID
}

func escapeJSON(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\r`)
	s = strings.ReplaceAll(s, "\t", `\t`)
	return s
}
