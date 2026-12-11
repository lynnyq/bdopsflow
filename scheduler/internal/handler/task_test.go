package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lynnyq/bdopsflow/scheduler/internal/model"
	rqlite "github.com/rqlite/gorqlite"
)

type mockTaskService struct {
	createTaskFunc                func(ctx context.Context, query string, args ...interface{}) (*model.Task, error)
	getTaskByIDFunc               func(ctx context.Context, id int64) (*model.Task, error)
	listTasksFunc                 func(ctx context.Context, domainID int64, role string, page, pageSize int, createdBy ...int64) ([]*model.Task, int, error)
	listTasksWithFilterFunc       func(ctx context.Context, filter model.TaskListFilter) ([]*model.Task, int, error)
	updateTaskFunc                func(ctx context.Context, id int64, task *model.Task) error
	deleteTaskFunc                func(ctx context.Context, id int64) error
	triggerTaskFunc               func(ctx context.Context, taskID int64) (string, error)
	getTaskExecsFunc              func(ctx context.Context, taskID int64) ([]*model.TaskExecution, error)
	getExecutionByExecutionIDFunc func(ctx context.Context, executionID string) (*model.TaskExecution, error)
	getTaskLogsFunc               func(ctx context.Context, executionID string) ([]*model.TaskLog, error)
	listExecutorsByDomainFunc     func(ctx context.Context, domainID int64) ([]*model.Executor, error)
	getDomainNameFunc             func(ctx context.Context, domainID int64) string
	isLeaderFunc                  func() bool
	forwardToLeaderFunc           func(ctx context.Context, method, path string, body io.Reader) ([]byte, int, error)

	lastQuery string
	lastArgs  []interface{}
}

func (m *mockTaskService) CreateTask(ctx context.Context, query string, args ...interface{}) (*model.Task, error) {
	m.lastQuery = query
	m.lastArgs = args
	if m.createTaskFunc != nil {
		return m.createTaskFunc(ctx, query, args...)
	}
	return &model.Task{ID: 1, Name: "test", Type: "http", Status: "pending"}, nil
}

func (m *mockTaskService) GetTaskByID(ctx context.Context, id int64) (*model.Task, error) {
	if m.getTaskByIDFunc != nil {
		return m.getTaskByIDFunc(ctx, id)
	}
	return &model.Task{ID: id, Name: "test", Type: "http", Status: "pending"}, nil
}

func (m *mockTaskService) ListTasks(ctx context.Context, domainID int64, role string, page, pageSize int, createdBy ...int64) ([]*model.Task, int, error) {
	if m.listTasksFunc != nil {
		return m.listTasksFunc(ctx, domainID, role, page, pageSize, createdBy...)
	}
	return []*model.Task{}, 0, nil
}

func (m *mockTaskService) ListTasksWithFilter(ctx context.Context, filter model.TaskListFilter) ([]*model.Task, int, error) {
	if m.listTasksWithFilterFunc != nil {
		return m.listTasksWithFilterFunc(ctx, filter)
	}
	return []*model.Task{}, 0, nil
}

func (m *mockTaskService) UpdateTask(ctx context.Context, id int64, task *model.Task) error {
	if m.updateTaskFunc != nil {
		return m.updateTaskFunc(ctx, id, task)
	}
	return nil
}

func (m *mockTaskService) DeleteTask(ctx context.Context, id int64) error {
	if m.deleteTaskFunc != nil {
		return m.deleteTaskFunc(ctx, id)
	}
	return nil
}

func (m *mockTaskService) TriggerTask(ctx context.Context, taskID int64) (string, error) {
	if m.triggerTaskFunc != nil {
		return m.triggerTaskFunc(ctx, taskID)
	}
	return fmt.Sprintf("exec-%d-123456", taskID), nil
}

func (m *mockTaskService) GetTaskExecutions(ctx context.Context, taskID int64) ([]*model.TaskExecution, error) {
	if m.getTaskExecsFunc != nil {
		return m.getTaskExecsFunc(ctx, taskID)
	}
	return []*model.TaskExecution{}, nil
}

func (m *mockTaskService) GetExecutionByExecutionID(ctx context.Context, executionID string) (*model.TaskExecution, error) {
	if m.getExecutionByExecutionIDFunc != nil {
		return m.getExecutionByExecutionIDFunc(ctx, executionID)
	}
	return nil, nil
}

func (m *mockTaskService) GetTaskLogs(ctx context.Context, executionID string) ([]*model.TaskLog, error) {
	if m.getTaskLogsFunc != nil {
		return m.getTaskLogsFunc(ctx, executionID)
	}
	return []*model.TaskLog{}, nil
}

func (m *mockTaskService) ListExecutorsByDomain(ctx context.Context, domainID int64) ([]*model.Executor, error) {
	if m.listExecutorsByDomainFunc != nil {
		return m.listExecutorsByDomainFunc(ctx, domainID)
	}
	return []*model.Executor{}, nil
}

func (m *mockTaskService) GetDomainName(ctx context.Context, domainID int64) string {
	if m.getDomainNameFunc != nil {
		return m.getDomainNameFunc(ctx, domainID)
	}
	return fmt.Sprintf("领域 %d", domainID)
}

func (m *mockTaskService) IsLeader() bool {
	if m.isLeaderFunc != nil {
		return m.isLeaderFunc()
	}
	return true
}

func (m *mockTaskService) ForwardToLeader(ctx context.Context, method, path string, body io.Reader) ([]byte, int, error) {
	if m.forwardToLeaderFunc != nil {
		return m.forwardToLeaderFunc(ctx, method, path, body)
	}
	return nil, 503, fmt.Errorf("not implemented")
}

func (m *mockTaskService) CancelExecution(ctx context.Context, executionID string, cancelledBy string) error {
	return nil
}

func setupTestRouter(handler *TaskHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/bdopsflow_tasks", handler.Create)
	r.GET("/api/bdopsflow_tasks", handler.List)
	r.GET("/api/bdopsflow_tasks/:id", handler.Get)
	r.PUT("/api/bdopsflow_tasks/:id", handler.Update)
	r.DELETE("/api/bdopsflow_tasks/:id", handler.Delete)
	r.POST("/api/bdopsflow_tasks/:id/trigger", handler.Trigger)
	r.GET("/api/bdopsflow_tasks/:id/executions", handler.Executions)
	return r
}

func TestCreateTask_BasicFields(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":            "测试HTTP任务",
		"type":            "http",
		"config":          `{"url":"http://example.com","method":"GET"}`,
		"cron_expression": "",
		"timeout_seconds": 300,
		"retry_count":     3,
		"retry_interval":  5,
		"domain_id":       1,
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d, body: %s", w.Code, w.Body.String())
	}
	var createResp Response
	json.Unmarshal(w.Body.Bytes(), &createResp)
	if createResp.Code != CodeSuccess {
		t.Errorf("expected code 0, got %d, body: %s", createResp.Code, w.Body.String())
	}

	t.Logf("SQL: %s", mock.lastQuery)
	t.Logf("Args: %v", mock.lastArgs)
}

func TestCreateTask_ServiceError(t *testing.T) {
	mock := &mockTaskService{
		createTaskFunc: func(ctx context.Context, query string, args ...interface{}) (*model.Task, error) {
			return nil, fmt.Errorf("database connection refused")
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":   "test",
		"type":   "http",
		"config": "{}",
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeInternalError {
		t.Errorf("expected code 500 for service error, got %d", resp.Code)
	}

	var respMap map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &respMap)
	if !strings.Contains(respMap["message"].(string), "database connection refused") {
		t.Errorf("expected error message about database, got: %s", respMap["message"])
	}
}

func TestCreateTask_InvalidJSON(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer([]byte("not json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for invalid JSON, got %d", resp.Code)
	}
}

func TestCreateTask_DefaultValues(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":   "minimal task",
		"type":   "http",
		"config": "{}",
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d, body: %s", w.Code, w.Body.String())
	}
	var createResp Response
	json.Unmarshal(w.Body.Bytes(), &createResp)
	if createResp.Code != CodeSuccess {
		t.Errorf("expected code 0, got %d, body: %s", createResp.Code, w.Body.String())
	}

	var defaultTimeoutFound, defaultRetryFound, defaultDomainFound bool
	for _, arg := range mock.lastArgs {
		switch v := arg.(type) {
		case int64:
			if v == 0 {
				defaultTimeoutFound = true
				defaultRetryFound = true
			}
			if v == 1 {
				defaultDomainFound = true
			}
		}
	}

	if !defaultTimeoutFound {
		t.Errorf("timeout_seconds default 0 not applied, args: %v", mock.lastArgs)
	}
	if !defaultRetryFound {
		t.Errorf("retry_count default 0 not applied, args: %v", mock.lastArgs)
	}
	if !defaultDomainFound {
		t.Errorf("domain_id default 1 not applied, args: %v", mock.lastArgs)
	}
}

func TestListTasks(t *testing.T) {
	mock := &mockTaskService{
		listTasksWithFilterFunc: func(ctx context.Context, filter model.TaskListFilter) ([]*model.Task, int, error) {
			return []*model.Task{
				{ID: 1, Name: "task1", Type: "http", Status: "pending"},
				{ID: 2, Name: "task2", Type: "shell", Status: "success"},
			}, 2, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp struct {
		Code    int    `json:"code"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    struct {
			Items []model.Task `json:"items"`
		} `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Data.Items) != 2 {
		t.Errorf("expected 2 bdopsflow_tasks, got %d", len(resp.Data.Items))
	}
}

// TestListTasks_PageSizeBoundary 验证 page_size 参数的边界处理：
// - 1~100 范围内原样透传
// - 超过 100 或小于 1 重置为默认值 20
func TestListTasks_PageSizeBoundary(t *testing.T) {
	tests := []struct {
		name         string
		query        string
		wantPageSize int
	}{
		{"page_size=50 allowed", "?page_size=50", 50},
		{"page_size=100 allowed", "?page_size=100", 100},
		{"page_size=101 reset to default", "?page_size=101", 20},
		{"page_size=0 reset to default", "?page_size=0", 20},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedPageSize int
			mock := &mockTaskService{
				listTasksWithFilterFunc: func(ctx context.Context, filter model.TaskListFilter) ([]*model.Task, int, error) {
					capturedPageSize = filter.PageSize
					return []*model.Task{}, 0, nil
				},
			}
			handler := newTaskHandlerWithSvc(mock)
			router := setupTestRouter(handler)

			req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks"+tt.query, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != 200 {
				t.Errorf("expected status 200, got %d", w.Code)
			}
			if capturedPageSize != tt.wantPageSize {
				t.Errorf("pageSize = %d, want %d", capturedPageSize, tt.wantPageSize)
			}
		})
	}
}

// TestListTasks_FilterParams 验证搜索/类型/状态/创建者过滤参数被正确传递到 service 层
func TestListTasks_FilterParams(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantName   string
		wantType   string
		wantEnable *bool
		wantCreate int64
	}{
		{"search passed", "?search=backup", "backup", "", nil, 0},
		{"type passed", "?type=shell", "", "shell", nil, 0},
		{"is_enabled=true", "?is_enabled=true", "", "", boolPtr(true), 0},
		{"is_enabled=false", "?is_enabled=false", "", "", boolPtr(false), 0},
		{"is_enabled=invalid ignored", "?is_enabled=xxx", "", "", nil, 0},
		{"created_by passed", "?created_by=42", "", "", nil, 42},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var captured model.TaskListFilter
			mock := &mockTaskService{
				listTasksWithFilterFunc: func(ctx context.Context, filter model.TaskListFilter) ([]*model.Task, int, error) {
					captured = filter
					return []*model.Task{}, 0, nil
				},
			}
			handler := newTaskHandlerWithSvc(mock)
			router := setupTestRouter(handler)

			req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks"+tt.query, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != 200 {
				t.Errorf("expected status 200, got %d", w.Code)
			}
			if captured.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", captured.Name, tt.wantName)
			}
			if captured.Type != tt.wantType {
				t.Errorf("Type = %q, want %q", captured.Type, tt.wantType)
			}
			if (captured.IsEnabled == nil) != (tt.wantEnable == nil) {
				t.Errorf("IsEnabled nil mismatch: got %v, want %v", captured.IsEnabled, tt.wantEnable)
			} else if captured.IsEnabled != nil && *captured.IsEnabled != *tt.wantEnable {
				t.Errorf("IsEnabled = %v, want %v", *captured.IsEnabled, *tt.wantEnable)
			}
			if captured.CreatedBy != tt.wantCreate {
				t.Errorf("CreatedBy = %d, want %d", captured.CreatedBy, tt.wantCreate)
			}
		})
	}
}

// boolPtr 返回 bool 值的指针，用于测试辅助
func boolPtr(b bool) *bool {
	return &b
}

func TestGetTask_NotFound(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return nil, fmt.Errorf("task not found")
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks/999", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeNotFound {
		t.Errorf("expected code 404, got %d", resp.Code)
	}
}

func TestDeleteTask(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("DELETE", "/api/bdopsflow_tasks/1", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Errorf("expected status 200, got %d", w.Code)
	}
}

func TestTriggerTask(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/1/trigger", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	// 新的统一响应格式：data 字段包含实际数据
	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Errorf("expected data field in response, got: %v", resp)
		return
	}
	if data["message"] != "triggered" {
		t.Errorf("expected message 'triggered', got %v", data["message"])
	}
	execID, ok := data["execution_id"].(string)
	if !ok || execID == "" {
		t.Errorf("expected execution_id in response, got %v", data["execution_id"])
	}
}

func TestTaskHandler_Update(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":   "updated task",
		"type":   "shell",
		"config": `{"script":"echo updated"}`,
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("PUT", "/api/bdopsflow_tasks/1", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d, body: %s", w.Code, w.Body.String())
	}
}

func TestTaskHandler_Update_InvalidID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("PUT", "/api/bdopsflow_tasks/invalid", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for invalid ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for invalid ID, got %d", resp.Code)
	}
}

// newToggleMock 构造用于测试启用/停用切换的 mock 服务：
// 返回一个已配置 Webhook 和指派执行器的任务，并捕获提交更新的任务对象
func newToggleMock(t *testing.T) (*mockTaskService, **model.Task) {
	webhookID := int64(42)
	var captured *model.Task
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return &model.Task{
				ID:                 id,
				Name:               "existing task",
				Type:               "http",
				Config:             `{"url":"http://example.com"}`,
				IsEnabled:          true,
				Status:             "success",
				DomainID:           1,
				WebhookID:          &webhookID,
				WebhookEvents:      `["on_success"]`,
				AssignedExecutorID: 7,
			}, nil
		},
		updateTaskFunc: func(ctx context.Context, id int64, task *model.Task) error {
			captured = task
			return nil
		},
		listExecutorsByDomainFunc: func(ctx context.Context, domainID int64) ([]*model.Executor, error) {
			return []*model.Executor{
				{
					ID:            7,
					Name:          "executor-7",
					Status:        "online",
					LastHeartbeat: rqlite.NullTime{Time: time.Now().Add(-5 * time.Second), Valid: true},
					Capacity:      10,
					CurrentLoad:   1,
				},
			}, nil
		},
	}
	return mock, &captured
}

// TestTaskHandler_Update_TogglePreservesWebhookAndExecutor 验证启用/停用切换
// （只传 is_enabled）时，已保存的 Webhook 和指派执行器不被清空
func TestTaskHandler_Update_TogglePreservesWebhookAndExecutor(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		mock, captured := newToggleMock(t)
		handler := newTaskHandlerWithSvc(mock)
		router := setupTestRouter(handler)

		body := map[string]interface{}{"is_enabled": enabled}
		jsonBody, _ := json.Marshal(body)
		req, _ := http.NewRequest("PUT", "/api/bdopsflow_tasks/1", bytes.NewBuffer(jsonBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected HTTP 200 (is_enabled=%v), got %d, body: %s", enabled, w.Code, w.Body.String())
		}
		var resp Response
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.Code != CodeSuccess {
			t.Fatalf("expected code 0 (is_enabled=%v), got %d, body: %s", enabled, resp.Code, w.Body.String())
		}

		if *captured == nil {
			t.Fatalf("expected UpdateTask to be called (is_enabled=%v)", enabled)
		}
		if (*captured).WebhookID == nil || *(*captured).WebhookID != 42 {
			t.Errorf("is_enabled=%v: expected webhook_id preserved as 42, got %v", enabled, (*captured).WebhookID)
		}
		if (*captured).WebhookEvents != `["on_success"]` {
			t.Errorf("is_enabled=%v: expected webhook_events preserved, got %q", enabled, (*captured).WebhookEvents)
		}
		if (*captured).AssignedExecutorID != 7 {
			t.Errorf("is_enabled=%v: expected assigned_executor_id preserved as 7, got %d", enabled, (*captured).AssignedExecutorID)
		}
		if (*captured).IsEnabled != enabled {
			t.Errorf("is_enabled=%v: expected task.IsEnabled updated, got %v", enabled, (*captured).IsEnabled)
		}
	}
}

// TestTaskHandler_Update_ExplicitClearWebhookAndExecutor 验证显式携带字段时
// 仍可清空 Webhook 和指派执行器（编辑表单清空功能不回归）
func TestTaskHandler_Update_ExplicitClearWebhookAndExecutor(t *testing.T) {
	mock, captured := newToggleMock(t)
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"is_enabled":           true,
		"webhook_id":           nil,
		"webhook_events":       "[]",
		"assigned_executor_id": 0,
	}
	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("PUT", "/api/bdopsflow_tasks/1", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d, body: %s", w.Code, w.Body.String())
	}

	if *captured == nil {
		t.Fatal("expected UpdateTask to be called")
	}
	if (*captured).WebhookID != nil {
		t.Errorf("expected webhook_id cleared to nil, got %v", (*captured).WebhookID)
	}
	if (*captured).WebhookEvents != "[]" {
		t.Errorf("expected webhook_events cleared to \"[]\", got %q", (*captured).WebhookEvents)
	}
	if (*captured).AssignedExecutorID != 0 {
		t.Errorf("expected assigned_executor_id cleared to 0, got %d", (*captured).AssignedExecutorID)
	}
}

func TestTaskHandler_Executions(t *testing.T) {
	mock := &mockTaskService{
		getTaskExecsFunc: func(ctx context.Context, taskID int64) ([]*model.TaskExecution, error) {
			return []*model.TaskExecution{
				{ID: 1, TaskID: taskID, ExecutionID: "exec-1", Status: "success"},
				{ID: 2, TaskID: taskID, ExecutionID: "exec-2", Status: "failed"},
			}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks/1/executions", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}
}

func TestTaskHandler_Executions_InvalidID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks/invalid/executions", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for invalid ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for invalid ID, got %d", resp.Code)
	}
}

func TestTaskHandler_Delete_InvalidID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("DELETE", "/api/bdopsflow_tasks/invalid", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for invalid ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for invalid ID, got %d", resp.Code)
	}
}

func TestTaskHandler_Delete_NegativeID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("DELETE", "/api/bdopsflow_tasks/-1", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for negative ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for negative ID, got %d", resp.Code)
	}
}

func TestTaskHandler_Trigger_InvalidID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/invalid/trigger", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for invalid ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for invalid ID, got %d", resp.Code)
	}
}

func TestTaskHandler_Get_InvalidID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks/invalid", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for invalid ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for invalid ID, got %d", resp.Code)
	}
}

func TestTaskHandler_Get_NegativeID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("GET", "/api/bdopsflow_tasks/-1", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for negative ID, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for negative ID, got %d", resp.Code)
	}
}

func TestTaskHandler_Create_MissingName(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"type":   "http",
		"config": "{}",
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for missing name, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for missing name, got %d", resp.Code)
	}
}

func TestTaskHandler_Create_MissingType(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":   "test",
		"config": "{}",
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200 for missing type, got %d", w.Code)
	}
	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code 400 for missing type, got %d", resp.Code)
	}
}

func TestSafeString(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"empty string", "", ""},
		{"whitespace", "   ", ""},
		{"normal string", "  hello  ", "hello"},
		{"already trimmed", "hello", "hello"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := safeString(tt.input)
			if result != tt.expected {
				t.Errorf("safeString(%q) = %q, expected %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestEscapeJSON(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"normal string", "hello", "hello"},
		{"string with quotes", `hello "world"`, `hello \"world\"`},
		{"string with backslash", `hello\world`, `hello\\world`},
		{"string with newline", "hello\nworld", `hello\nworld`},
		{"string with tab", "hello\tworld", `hello\tworld`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := escapeJSON(tt.input)
			if result != tt.expected {
				t.Errorf("escapeJSON(%q) = %q, expected %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestIsExecutorOnline(t *testing.T) {
	now := time.Now()
	justNow := now.Add(-10 * time.Second)
	halfMinuteAgo := now.Add(-15 * time.Second)
	oneMinuteAgo := now.Add(-30 * time.Second)

	nullTime := rqlite.NullTime{Valid: false}

	tests := []struct {
		name     string
		exec     *model.Executor
		expected bool
	}{
		{
			name:     "status offline should return false",
			exec:     &model.Executor{Status: "offline", LastHeartbeat: rqlite.NullTime{Time: now, Valid: true}},
			expected: false,
		},
		{
			name:     "status online but no heartbeat should return false",
			exec:     &model.Executor{Status: "online", LastHeartbeat: nullTime},
			expected: false,
		},
		{
			name:     "status online with recent heartbeat should return true",
			exec:     &model.Executor{Status: "online", LastHeartbeat: rqlite.NullTime{Time: justNow, Valid: true}},
			expected: true,
		},
		{
			name:     "status online with heartbeat within timeout should return true",
			exec:     &model.Executor{Status: "online", LastHeartbeat: rqlite.NullTime{Time: halfMinuteAgo, Valid: true}},
			expected: true,
		},
		{
			name:     "status online with heartbeat beyond timeout should return false",
			exec:     &model.Executor{Status: "online", LastHeartbeat: rqlite.NullTime{Time: oneMinuteAgo, Valid: true}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isExecutorOnline(tt.exec)
			if result != tt.expected {
				t.Errorf("isExecutorOnline() = %v, expected %v", result, tt.expected)
			}
		})
	}
}

func TestCreateTask_NoAvailableExecutors(t *testing.T) {
	mock := &mockTaskService{
		listExecutorsByDomainFunc: func(ctx context.Context, domainID int64) ([]*model.Executor, error) {
			return []*model.Executor{}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":      "任务无执行器",
		"type":      "http",
		"config":    `{"url":"http://example.com","method":"GET"}`,
		"domain_id": 1,
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d, body: %s", w.Code, w.Body.String())
	}
	var createResp Response
	json.Unmarshal(w.Body.Bytes(), &createResp)
	if createResp.Code != CodeSuccess {
		t.Errorf("expected code 0, got %d, body: %s", createResp.Code, w.Body.String())
	}

	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)

	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Errorf("expected data field in response, got: %v", resp)
		return
	}

	if data["has_available_executors"] != false {
		t.Errorf("expected has_available_executors to be false, got %v", data["has_available_executors"])
	}
}

func TestCreateTask_WithAvailableExecutor(t *testing.T) {
	now := time.Now()
	mock := &mockTaskService{
		listExecutorsByDomainFunc: func(ctx context.Context, domainID int64) ([]*model.Executor, error) {
			return []*model.Executor{
				{
					ID:            1,
					Name:          "executor-1",
					Status:        "online",
					LastHeartbeat: rqlite.NullTime{Time: now.Add(-10 * time.Second), Valid: true},
					Capacity:      10,
					CurrentLoad:   5,
				},
			}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":      "任务有执行器",
		"type":      "http",
		"config":    `{"url":"http://example.com","method":"GET"}`,
		"domain_id": 1,
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d, body: %s", w.Code, w.Body.String())
	}
	var createResp Response
	json.Unmarshal(w.Body.Bytes(), &createResp)
	if createResp.Code != CodeSuccess {
		t.Errorf("expected code 0, got %d, body: %s", createResp.Code, w.Body.String())
	}

	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)

	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Errorf("expected data field in response, got: %v", resp)
		return
	}

	if data["has_available_executors"] != true {
		t.Errorf("expected has_available_executors to be true, got %v", data["has_available_executors"])
	}
}

func TestCreateTask_ExecutorAtCapacity(t *testing.T) {
	now := time.Now()
	mock := &mockTaskService{
		listExecutorsByDomainFunc: func(ctx context.Context, domainID int64) ([]*model.Executor, error) {
			return []*model.Executor{
				{
					ID:            1,
					Name:          "executor-1",
					Status:        "online",
					LastHeartbeat: rqlite.NullTime{Time: now.Add(-10 * time.Second), Valid: true},
					Capacity:      10,
					CurrentLoad:   10,
				},
			}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	body := map[string]interface{}{
		"name":      "任务执行器满载",
		"type":      "http",
		"config":    `{"url":"http://example.com","method":"GET"}`,
		"domain_id": 1,
	}

	jsonBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks", bytes.NewBuffer(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected HTTP 200, got %d, body: %s", w.Code, w.Body.String())
	}
	var createResp Response
	json.Unmarshal(w.Body.Bytes(), &createResp)
	if createResp.Code != CodeSuccess {
		t.Errorf("expected code 0, got %d, body: %s", createResp.Code, w.Body.String())
	}

	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)

	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Errorf("expected data field in response, got: %v", resp)
		return
	}

	if data["has_available_executors"] != false {
		t.Errorf("expected has_available_executors to be false when executor at capacity, got %v", data["has_available_executors"])
	}
}

func TestTrigger_PermissionDenied_DifferentDomain(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return &model.Task{ID: id, Name: "test", DomainID: 2}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := gin.New()
	gin.SetMode(gin.TestMode)

	router.POST("/api/bdopsflow_tasks/:id/trigger", func(c *gin.Context) {
		c.Set("current_domain_id", int64(1))
		c.Set("role", "user")
		handler.Trigger(c)
	})

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/1/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeForbidden {
		t.Errorf("expected code %d for cross-domain access, got %d", CodeForbidden, resp.Code)
	}
}

func TestTrigger_PermissionAllowed_SameDomain(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return &model.Task{ID: id, Name: "test", DomainID: 1}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := gin.New()
	gin.SetMode(gin.TestMode)

	router.POST("/api/bdopsflow_tasks/:id/trigger", func(c *gin.Context) {
		c.Set("current_domain_id", int64(1))
		c.Set("role", "user")
		handler.Trigger(c)
	})

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/1/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeSuccess {
		t.Errorf("expected code %d for same-domain access, got %d, body: %s", CodeSuccess, resp.Code, w.Body.String())
	}
}

func TestTrigger_CrossDomainDenied_SystemAdmin(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return &model.Task{ID: id, Name: "test", DomainID: 99}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := gin.New()
	gin.SetMode(gin.TestMode)

	router.POST("/api/bdopsflow_tasks/:id/trigger", func(c *gin.Context) {
		c.Set("current_domain_id", int64(1))
		c.Set("role", "system_admin")
		handler.Trigger(c)
	})

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/1/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeForbidden {
		t.Errorf("expected code %d for system_admin cross-domain access, got %d", CodeForbidden, resp.Code)
	}
}

func TestTrigger_CrossDomainDenied_AdminRole(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return &model.Task{ID: id, Name: "test", DomainID: 99}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := gin.New()
	gin.SetMode(gin.TestMode)

	router.POST("/api/bdopsflow_tasks/:id/trigger", func(c *gin.Context) {
		c.Set("current_domain_id", int64(1))
		c.Set("role", "admin")
		handler.Trigger(c)
	})

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/1/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeForbidden {
		t.Errorf("expected code %d for admin cross-domain access, got %d", CodeForbidden, resp.Code)
	}
}

func TestTrigger_TaskNotFound(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return nil, fmt.Errorf("task not found")
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := gin.New()
	gin.SetMode(gin.TestMode)

	router.POST("/api/bdopsflow_tasks/:id/trigger", func(c *gin.Context) {
		c.Set("current_domain_id", int64(1))
		c.Set("role", "user")
		handler.Trigger(c)
	})

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/999/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code %d for task not found, got %d", CodeBadRequest, resp.Code)
	}
}

func TestTrigger_NegativeID(t *testing.T) {
	mock := &mockTaskService{}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/-1/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code != CodeBadRequest {
		t.Errorf("expected code %d for negative ID, got %d", CodeBadRequest, resp.Code)
	}
}

func TestTrigger_NoAuthContext(t *testing.T) {
	mock := &mockTaskService{
		getTaskByIDFunc: func(ctx context.Context, id int64) (*model.Task, error) {
			return &model.Task{ID: id, Name: "test", DomainID: 0}, nil
		},
	}
	handler := newTaskHandlerWithSvc(mock)
	router := setupTestRouter(handler)

	req, _ := http.NewRequest("POST", "/api/bdopsflow_tasks/1/trigger", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp Response
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Code == CodeForbidden {
		t.Errorf("should not be forbidden when no auth context (domain_id defaults to 0, task domain_id is 0)")
	}
}
