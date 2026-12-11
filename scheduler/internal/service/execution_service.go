package service

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/lynnyq/bdopsflow/scheduler/internal/metrics"
	"github.com/lynnyq/bdopsflow/scheduler/internal/model"
	sysconfig "github.com/lynnyq/bdopsflow/scheduler/internal/system_config"
	rqlite "github.com/rqlite/gorqlite"
)

type TaskExecutionWithNames struct {
	model.TaskExecution
	TaskName     string
	TaskType     string
	ExecutorName string
}

// UpdateExecutionResult 更新任务执行结果。
// startUnix/endUnix 可选（Unix 秒）：由 executor 上报时传入真实执行时间；
// <=0 或未传时回退为 time.Now()（用于调度层失败等无 executor 时间戳的场景）。
func (s *SchedulerService) UpdateExecutionResult(ctx context.Context, executionID, status, output, errorMsg string, timeRange ...int64) error {
	startTime := time.Now()
	endTime := time.Now()
	// executor 上报了合法的起止时间（end > start）时使用；否则回退为 time.Now()
	if len(timeRange) >= 2 && timeRange[0] > 0 && timeRange[1] > 0 && timeRange[1] >= timeRange[0] {
		startTime = time.Unix(timeRange[0], 0)
		endTime = time.Unix(timeRange[1], 0)
	}

	query := `
		UPDATE bdopsflow_task_executions
		SET status = ?, output = ?, error = ?,
		    end_time = CASE WHEN ? IN ('success', 'failed', 'timeout') THEN ? ELSE end_time END,
		    start_time = CASE WHEN start_time IS NULL OR start_time = '' THEN ? ELSE start_time END
		WHERE execution_id = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{status, output, errorMsg, status, endTime.Format(DateTimeFormat), startTime.Format(DateTimeFormat), executionID},
	}

	result, err := s.DB.WriteOneParameterized(stmt)
	if err != nil {
		return err
	}

	if result.Err != nil {
		return result.Err
	}

	lockKey := fmt.Sprintf("task:lock:%s", executionID)
	renewKey := fmt.Sprintf("task:renew:%s", executionID)
	failCountKey := fmt.Sprintf("task:renew:fail:count:%s", executionID)
	s.redis.Del(ctx, lockKey, renewKey, failCountKey)

	slog.Info("task execution finished",
		"execution_id", executionID,
		"status", status,
	)

	// 记录 Prometheus 指标
	switch status {
	case "success":
		metrics.TasksCompleted.Inc()
	case "failed":
		metrics.TasksFailed.WithLabelValues("failed").Inc()
	case "timeout":
		metrics.TasksFailed.WithLabelValues("timeout").Inc()
	}

	return nil
}

func (s *SchedulerService) UpdateTaskProgress(ctx context.Context, executionID string, progress int32, progressMsg string) error {
	query := `
		UPDATE bdopsflow_task_executions
		SET progress = ?, progress_msg = ?, updated_at = ?
		WHERE execution_id = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{progress, progressMsg, time.Now().Format(DateTimeFormat), executionID},
	}

	result, err := s.DB.WriteOneParameterized(stmt)
	if err != nil {
		return err
	}
	if result.Err != nil {
		return result.Err
	}

	slog.Debug("task progress updated",
		"execution_id", executionID,
		"progress", progress,
		"message", progressMsg,
	)

	return nil
}

func (s *SchedulerService) GetTaskExecutions(ctx context.Context, taskID int64) ([]*model.TaskExecution, error) {
	query := `
		SELECT id, task_id, execution_id, executor_id, status, start_time, end_time,
		       output, error, retry_times, created_at, progress, progress_msg, updated_at
		FROM bdopsflow_task_executions
		WHERE task_id = ?
		ORDER BY created_at DESC
		LIMIT 100
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{taskID},
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var executions []*model.TaskExecution
	for qr.Next() {
		exec := &model.TaskExecution{}
		if err := scanExecutionResult(&qr, exec); err != nil {
			return nil, err
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

func (s *SchedulerService) GetAllExecutions(ctx context.Context, domainID int64, userID int64, role string, filter map[string]string, page int, pageSize int) ([]*TaskExecutionWithNames, int, error) {
	whereClause := " WHERE 1=1"
	var args []interface{}

	// 所有角色（含系统管理员）都只能查看当前领域的任务执行记录
	_ = role
	whereClause += " AND t.domain_id = ?"
	args = append(args, domainID)

	if filter["id"] != "" {
		if id, err := strconv.ParseInt(filter["id"], 10, 64); err == nil {
			whereClause += " AND te.id = ?"
			args = append(args, id)
		}
	}
	if filter["execution_id"] != "" {
		whereClause += " AND te.execution_id LIKE ?"
		args = append(args, "%"+filter["execution_id"]+"%")
	}
	if filter["executor_name"] != "" {
		whereClause += " AND e.name LIKE ?"
		args = append(args, "%"+filter["executor_name"]+"%")
	}
	if filter["task_name"] != "" {
		whereClause += " AND t.name LIKE ?"
		args = append(args, "%"+filter["task_name"]+"%")
	}
	if filter["status"] != "" {
		whereClause += " AND te.status = ?"
		args = append(args, filter["status"])
	}
	if filter["start_time_from"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["start_time_from"]); err == nil {
			whereClause += " AND te.start_time >= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["start_time_to"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["start_time_to"]); err == nil {
			whereClause += " AND te.start_time <= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["end_time_from"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["end_time_from"]); err == nil {
			whereClause += " AND te.end_time >= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["end_time_to"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["end_time_to"]); err == nil {
			whereClause += " AND te.end_time <= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["duration_min"] != "" || filter["duration_max"] != "" {
		whereClause += " AND te.end_time IS NOT NULL"
		if filter["duration_min"] != "" {
			if duration, err := strconv.ParseFloat(filter["duration_min"], 64); err == nil {
				durationSecs := int64(duration)
				whereClause += " AND (STRFTIME('%s', te.end_time) - STRFTIME('%s', te.start_time)) >= ?"
				args = append(args, durationSecs)
			}
		}
		if filter["duration_max"] != "" {
			if duration, err := strconv.ParseFloat(filter["duration_max"], 64); err == nil {
				durationSecs := int64(duration)
				whereClause += " AND (STRFTIME('%s', te.end_time) - STRFTIME('%s', te.start_time)) <= ?"
				args = append(args, durationSecs)
			}
		}
	}

	joinClause := `
		FROM bdopsflow_task_executions te
		LEFT JOIN bdopsflow_tasks t ON te.task_id = t.id
		LEFT JOIN bdopsflow_executors e ON te.executor_id = e.id
	`

	countQuery := "SELECT COUNT(*) " + joinClause + whereClause
	var countQr rqlite.QueryResult
	var err error

	if len(args) > 0 {
		countStmt := rqlite.ParameterizedStatement{
			Query:     countQuery,
			Arguments: args,
		}
		countQr, err = s.DB.QueryOneParameterized(countStmt)
	} else {
		countQr, err = s.DB.QueryOne(countQuery)
	}

	if err != nil {
		slog.Error("GetAllExecutions: count query failed", "error", err)
		return nil, 0, err
	}
	if countQr.Err != nil {
		slog.Error("GetAllExecutions: count query returned error", "error", countQr.Err)
		return nil, 0, countQr.Err
	}

	var total int
	if countQr.Next() {
		row, err := countQr.Slice()
		if err == nil {
			total = int(rowInt64(row[0]))
		}
	}

	offset := (page - 1) * pageSize
	dataQuery := `
		SELECT te.id, te.task_id, te.execution_id, te.executor_id, te.status, te.start_time, te.end_time,
		       te.output, te.error, te.retry_times, te.created_at,
		       t.name, t.type, e.name
	` + joinClause + whereClause + " ORDER BY te.created_at DESC LIMIT ? OFFSET ?"

	dataArgs := make([]interface{}, len(args))
	copy(dataArgs, args)
	dataArgs = append(dataArgs, pageSize, offset)

	slog.Debug("GetAllExecutions: fetching records", "page", page, "pageSize", pageSize)

	var dataQr rqlite.QueryResult
	if len(dataArgs) > 0 {
		dataStmt := rqlite.ParameterizedStatement{
			Query:     dataQuery,
			Arguments: dataArgs,
		}
		dataQr, err = s.DB.QueryOneParameterized(dataStmt)
	} else {
		dataQr, err = s.DB.QueryOne(dataQuery)
	}

	if err != nil {
		slog.Error("GetAllExecutions: data query failed", "error", err)
		return nil, 0, err
	}
	if dataQr.Err != nil {
		slog.Error("GetAllExecutions: data query returned error", "error", dataQr.Err)
		return nil, 0, dataQr.Err
	}

	var executions []*TaskExecutionWithNames
	for dataQr.Next() {
		exec := &TaskExecutionWithNames{}
		row, err := dataQr.Slice()
		if err != nil {
			slog.Error("GetAllExecutions: slice failed", "error", err)
			return nil, 0, err
		}

		exec.ID = rowInt64(row[0])
		exec.TaskID = rowInt64(row[1])
		exec.ExecutionID = rowString(row[2])
		exec.ExecutorID = rowInt64(row[3])
		exec.Status = rowString(row[4])

		if t, ok := row[5].(time.Time); ok {
			exec.StartTime = rqlite.NullTime{Time: t, Valid: true}
		} else if s, ok := row[5].(string); ok && s != "" {
			parsed, err := parseTimeInLocalTimezone(s)
			if err == nil {
				exec.StartTime = rqlite.NullTime{Time: parsed, Valid: true}
			}
		}

		if t, ok := row[6].(time.Time); ok {
			exec.EndTime = rqlite.NullTime{Time: t, Valid: true}
		} else if s, ok := row[6].(string); ok && s != "" {
			parsed, err := parseTimeInLocalTimezone(s)
			if err == nil {
				exec.EndTime = rqlite.NullTime{Time: parsed, Valid: true}
			}
		}

		exec.Output = rowString(row[7])
		exec.Error = rowString(row[8])
		exec.RetryTimes = int32(rowInt64(row[9]))

		if t, ok := row[10].(time.Time); ok {
			exec.CreatedAt = t
		} else if s, ok := row[10].(string); ok && s != "" {
			parsed, err := parseTimeInLocalTimezone(s)
			if err == nil {
				exec.CreatedAt = parsed
			}
		}

		exec.TaskName = rowString(row[11])
		exec.TaskType = rowString(row[12])
		exec.ExecutorName = rowString(row[13])

		executions = append(executions, exec)
	}

	slog.Debug("GetAllExecutions: completed", "total", total, "returned", len(executions))
	return executions, total, nil
}

func (s *SchedulerService) DeleteExecution(ctx context.Context, id int64) error {
	query := "SELECT execution_id FROM bdopsflow_task_executions WHERE id = ?"
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{id},
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return err
	}
	if qr.Err != nil {
		return qr.Err
	}

	var executionID string
	if qr.Next() {
		row, err := qr.Slice()
		if err == nil {
			executionID = rowString(row[0])
		}
	} else {
		return fmt.Errorf("execution not found")
	}

	deleteLogsQuery := "DELETE FROM bdopsflow_task_logs WHERE execution_id = ?"
	deleteLogsStmt := rqlite.ParameterizedStatement{
		Query:     deleteLogsQuery,
		Arguments: []interface{}{executionID},
	}
	_, err = s.DB.WriteOneParameterized(deleteLogsStmt)
	if err != nil {
		slog.Warn("failed to delete related logs", "error", err)
	}

	deleteExecQuery := "DELETE FROM bdopsflow_task_executions WHERE id = ?"
	deleteExecStmt := rqlite.ParameterizedStatement{
		Query:     deleteExecQuery,
		Arguments: []interface{}{id},
	}
	_, err = s.DB.WriteOneParameterized(deleteExecStmt)
	return err
}

func (s *SchedulerService) BatchDeleteExecutions(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}

	placeholders := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}

	query := "SELECT execution_id FROM bdopsflow_task_executions WHERE id IN (" + strings.Join(placeholders, ",") + ")"
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: args,
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return err
	}
	if qr.Err != nil {
		return qr.Err
	}

	var executionIDs []string
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		eid := rowString(row[0])
		executionIDs = append(executionIDs, eid)
	}

	if len(executionIDs) > 0 {
		logPlaceholders := make([]string, len(executionIDs))
		logArgs := make([]interface{}, len(executionIDs))
		for i, eid := range executionIDs {
			logPlaceholders[i] = "?"
			logArgs[i] = eid
		}

		deleteLogsQuery := "DELETE FROM bdopsflow_task_logs WHERE execution_id IN (" + strings.Join(logPlaceholders, ",") + ")"
		deleteLogsStmt := rqlite.ParameterizedStatement{
			Query:     deleteLogsQuery,
			Arguments: logArgs,
		}
		_, err = s.DB.WriteOneParameterized(deleteLogsStmt)
		if err != nil {
			slog.Warn("failed to delete related logs", "error", err)
		}
	}

	deleteExecQuery := "DELETE FROM bdopsflow_task_executions WHERE id IN (" + strings.Join(placeholders, ",") + ")"
	deleteExecStmt := rqlite.ParameterizedStatement{
		Query:     deleteExecQuery,
		Arguments: args,
	}
	_, err = s.DB.WriteOneParameterized(deleteExecStmt)
	return err
}

func (s *SchedulerService) DeleteExecutionWithDomainCheck(ctx context.Context, id int64, domainID int64, userID int64, role string) error {
	_ = userID
	_ = role
	checkQuery := `
		SELECT te.execution_id
		FROM bdopsflow_task_executions te
		LEFT JOIN bdopsflow_tasks t ON te.task_id = t.id
		WHERE te.id = ?
	`
	// 所有角色（含系统管理员）都只能删除当前领域的任务执行记录
	checkQuery += " AND t.domain_id = ?"
	checkArgs := []interface{}{id, domainID}

	checkStmt := rqlite.ParameterizedStatement{
		Query:     checkQuery,
		Arguments: checkArgs,
	}

	qr, err := s.DB.QueryOneParameterized(checkStmt)
	if err != nil {
		return err
	}
	if qr.Err != nil {
		return qr.Err
	}

	var executionID string
	if qr.Next() {
		row, err := qr.Slice()
		if err == nil {
			executionID = rowString(row[0])
		}
	} else {
		return fmt.Errorf("execution not found or permission denied")
	}

	if executionID != "" {
		deleteLogsQuery := "DELETE FROM bdopsflow_task_logs WHERE execution_id = ?"
		deleteLogsStmt := rqlite.ParameterizedStatement{
			Query:     deleteLogsQuery,
			Arguments: []interface{}{executionID},
		}
		if _, err := s.DB.WriteOneParameterized(deleteLogsStmt); err != nil {
			slog.Warn("failed to delete task logs", "execution_id", executionID, "error", err)
		}
	}

	deleteExecQuery := "DELETE FROM bdopsflow_task_executions WHERE id = ?"
	deleteExecStmt := rqlite.ParameterizedStatement{
		Query:     deleteExecQuery,
		Arguments: []interface{}{id},
	}
	_, err = s.DB.WriteOneParameterized(deleteExecStmt)
	return err
}

func (s *SchedulerService) BatchDeleteExecutionsWithDomainCheck(ctx context.Context, ids []int64, domainID int64, userID int64, role string) error {
	if len(ids) == 0 {
		return nil
	}

	_ = userID
	_ = role

	placeholders := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}

	checkQuery := `
		SELECT te.execution_id
		FROM bdopsflow_task_executions te
		LEFT JOIN bdopsflow_tasks t ON te.task_id = t.id
		WHERE te.id IN (` + strings.Join(placeholders, ",") + `)
	`

	// 所有角色（含系统管理员）都只能删除当前领域的任务执行记录
	checkQuery += " AND t.domain_id = ?"
	args = append(args, domainID)

	checkStmt := rqlite.ParameterizedStatement{
		Query:     checkQuery,
		Arguments: args,
	}

	qr, err := s.DB.QueryOneParameterized(checkStmt)
	if err != nil {
		return err
	}
	if qr.Err != nil {
		return qr.Err
	}

	var executionIDs []string
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		eid := rowString(row[0])
		executionIDs = append(executionIDs, eid)
	}

	if len(executionIDs) > 0 {
		logPlaceholders := make([]string, len(executionIDs))
		logArgs := make([]interface{}, len(executionIDs))
		for i, eid := range executionIDs {
			logPlaceholders[i] = "?"
			logArgs[i] = eid
		}

		deleteLogsQuery := "DELETE FROM bdopsflow_task_logs WHERE execution_id IN (" + strings.Join(logPlaceholders, ",") + ")"
		deleteLogsStmt := rqlite.ParameterizedStatement{
			Query:     deleteLogsQuery,
			Arguments: logArgs,
		}
		if _, err := s.DB.WriteOneParameterized(deleteLogsStmt); err != nil {
			slog.Warn("failed to delete task logs in batch", "count", len(logPlaceholders), "error", err)
		}
	}

	deleteArgs := make([]interface{}, len(ids))
	for i, id := range ids {
		deleteArgs[i] = id
	}

	deleteExecQuery := `
		DELETE FROM bdopsflow_task_executions
		WHERE id IN (` + strings.Join(placeholders, ",") + `)
		AND task_id IN (SELECT id FROM bdopsflow_tasks WHERE domain_id = ?)
	`
	deleteArgs = append(deleteArgs, domainID)

	deleteExecStmt := rqlite.ParameterizedStatement{
		Query:     deleteExecQuery,
		Arguments: deleteArgs,
	}

	_, err = s.DB.WriteOneParameterized(deleteExecStmt)
	return err
}

func (s *SchedulerService) CancelExecution(ctx context.Context, executionID string, cancelledBy string) error {
	query := `
		SELECT task_id, status, executor_id FROM bdopsflow_task_executions WHERE execution_id = ?
	`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{executionID},
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return fmt.Errorf("failed to query execution: %w", err)
	}
	if qr.Err != nil {
		return fmt.Errorf("query error: %w", qr.Err)
	}

	if !qr.Next() {
		return fmt.Errorf("execution not found")
	}

	row, err := qr.Slice()
	if err != nil {
		return fmt.Errorf("failed to get row: %w", err)
	}

	taskID := rowInt64(row[0])
	status := rowString(row[1])
	executorID := rowInt64(row[2])

	if status != "running" && status != "pending" {
		return fmt.Errorf("execution is not running or pending (current status: %s)", status)
	}

	// 如果有执行器ID，通知执行器取消任务
	if executorID > 0 && s.cancelNotifier != nil {
		executor, err := s.GetExecutorByID(ctx, executorID)
		if err == nil && executor != nil {
			s.cancelNotifier.AddCancelExecutionId(executor.Name, executionID)
			slog.Info("sent cancel signal to executor",
				"execution_id", executionID,
				"executor_name", executor.Name,
				"task_id", taskID)
		}
	}

	err = s.UpdateExecutionResult(ctx, executionID, "failed", "", "task cancelled by user")
	if err != nil {
		slog.Error("failed to update execution result", "execution_id", executionID, "error", err)
		return fmt.Errorf("failed to update execution: %w", err)
	}

	s.AddTaskLog(ctx, executionID, taskID, "", "info", fmt.Sprintf("Task cancelled by user: %s", cancelledBy))

	slog.Info("execution cancelled", "execution_id", executionID, "task_id", taskID)
	return nil
}

// GetExecutionByExecutionID 通过 executionID 查询执行记录，用于 SSE 流检测任务终态
func (s *SchedulerService) GetExecutionByExecutionID(ctx context.Context, executionID string) (*model.TaskExecution, error) {
	query := `
		SELECT id, task_id, execution_id, executor_id, status, start_time, end_time,
		       output, error, retry_times, created_at, progress, progress_msg, updated_at
		FROM bdopsflow_task_executions
		WHERE execution_id = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{executionID},
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return nil, fmt.Errorf("failed to query execution by execution_id: %w", err)
	}
	if qr.Err != nil {
		return nil, fmt.Errorf("query error: %w", qr.Err)
	}

	if !qr.Next() {
		return nil, nil
	}

	exec := &model.TaskExecution{}
	if err := scanExecutionResult(&qr, exec); err != nil {
		return nil, err
	}

	return exec, nil
}

func (s *SchedulerService) GetTaskLogs(ctx context.Context, executionID string) ([]*model.TaskLog, error) {
	query := `
		SELECT id, execution_id, task_id, executor_id, node_id, log_level, message, log_time
		FROM bdopsflow_task_logs WHERE execution_id = ?
		ORDER BY log_time ASC
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{executionID},
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var logs []*model.TaskLog
	for qr.Next() {
		tl := &model.TaskLog{}
		if err := scanTaskLogResult(&qr, tl); err != nil {
			return nil, err
		}
		logs = append(logs, tl)
	}

	return logs, nil
}

func (s *SchedulerService) GetTaskLogsByExecutionID(ctx context.Context, executionID string) ([]*model.TaskLog, error) {
	return s.GetTaskLogs(ctx, executionID)
}

func (s *SchedulerService) AddTaskLog(ctx context.Context, executionID string, taskID int64, nodeID string, logLevel string, message string) error {
	var executorID interface{} = nil
	execQuery := `SELECT executor_id FROM bdopsflow_task_executions WHERE execution_id = ? LIMIT 1`
	execStmt := rqlite.ParameterizedStatement{
		Query:     execQuery,
		Arguments: []interface{}{executionID},
	}
	execQr, err := s.DB.QueryOneParameterized(execStmt)
	if err == nil && execQr.Err == nil && execQr.Next() {
		row, _ := execQr.Slice()
		rawID := rowInt64(row[0])
		if rawID > 0 {
			executorID = rawID
		}
	}

	dedupEnabled := true
	if dedupEnabled && s.redis != nil {
		logHash := fmt.Sprintf("%x", []byte(fmt.Sprintf("%s-%s-%s-%s", executionID, nodeID, logLevel, message)))
		dedupKey := fmt.Sprintf("task:log:dedup:%s", logHash)

		exists, _ := s.redis.Exists(ctx, dedupKey).Result()
		if exists > 0 {
			slog.Debug("Skipping duplicate task log",
				"execution_id", executionID,
				"log_level", logLevel)
			return nil
		}

		s.redis.Set(ctx, dedupKey, "1", 30*time.Second)
	}

	query := `
		INSERT INTO bdopsflow_task_logs (execution_id, task_id, executor_id, node_id, log_level, message, log_time)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`

	now := time.Now().Format(DateTimeFormat)
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{executionID, taskID, executorID, nodeID, logLevel, message, now},
	}
	result, err := s.DB.WriteOneParameterized(stmt)

	if err != nil || result.Err != nil {
		slog.Debug("Falling back to old insert format for bdopsflow_task_logs")
		fallbackQuery := `
			INSERT INTO bdopsflow_task_logs (execution_id, task_id, node_id, log_level, message, log_time)
			VALUES (?, ?, ?, ?, ?, ?)
		`
		fallbackStmt := rqlite.ParameterizedStatement{
			Query:     fallbackQuery,
			Arguments: []interface{}{executionID, taskID, nodeID, logLevel, message, now},
		}
		result, err = s.DB.WriteOneParameterized(fallbackStmt)
		if err != nil {
			return err
		}
		if result.Err != nil {
			return result.Err
		}
	}

	if logLevel == "stdout" || logLevel == "stderr" {
		updateQuery := `
			UPDATE bdopsflow_task_executions
			SET `
		if logLevel == "stdout" {
			updateQuery += `output = COALESCE(output, '') || ?`
		} else {
			updateQuery += `error = COALESCE(error, '') || ?`
		}
		updateQuery += ` WHERE execution_id = ?`

		updateStmt := rqlite.ParameterizedStatement{
			Query:     updateQuery,
			Arguments: []interface{}{message, executionID},
		}
		result, err := s.DB.WriteOneParameterized(updateStmt)
		if err != nil {
			slog.Warn("failed to update execution output/error", "error", err, "execution_id", executionID)
		} else if result.Err != nil {
			slog.Warn("failed to update execution output/error", "error", result.Err, "execution_id", executionID)
		}
	}

	return nil
}

func (s *SchedulerService) addRecoveryLogSafe(ctx context.Context, executionID string, taskID int64, logLevel string, message string) error {
	dedupKey := fmt.Sprintf("task:log:dedup:%s:recovery:%d", executionID, time.Now().Unix()/300)
	exists, err := s.redis.Exists(ctx, dedupKey).Result()
	if err == nil && exists > 0 {
		slog.Debug("Skipping duplicate recovery log", "execution_id", executionID)
		return nil
	}

	s.redis.Set(ctx, dedupKey, "1", 10*time.Minute)

	return s.AddTaskLog(ctx, executionID, taskID, "", logLevel, message)
}

func (s *SchedulerService) GetExecutionStats(ctx context.Context, domainID int64, userID int64, role string, filter map[string]string) (map[string]int, error) {
	whereClause := " WHERE 1=1"
	var args []interface{}

	// 所有角色（含系统管理员）都只能查看当前领域的任务执行统计
	_ = userID
	_ = role
	whereClause += " AND t.domain_id = ?"
	args = append(args, domainID)

	if filter["id"] != "" {
		if id, err := strconv.ParseInt(filter["id"], 10, 64); err == nil {
			whereClause += " AND te.id = ?"
			args = append(args, id)
		}
	}
	if filter["execution_id"] != "" {
		whereClause += " AND te.execution_id LIKE ?"
		args = append(args, "%"+filter["execution_id"]+"%")
	}
	if filter["executor_name"] != "" {
		whereClause += " AND e.name LIKE ?"
		args = append(args, "%"+filter["executor_name"]+"%")
	}
	if filter["task_name"] != "" {
		whereClause += " AND t.name LIKE ?"
		args = append(args, "%"+filter["task_name"]+"%")
	}
	if filter["status"] != "" {
		whereClause += " AND te.status = ?"
		args = append(args, filter["status"])
	}
	if filter["start_time_from"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["start_time_from"]); err == nil {
			whereClause += " AND te.start_time >= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["start_time_to"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["start_time_to"]); err == nil {
			whereClause += " AND te.start_time <= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["end_time_from"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["end_time_from"]); err == nil {
			whereClause += " AND te.end_time >= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["end_time_to"] != "" {
		if t, err := parseTimeInLocalTimezone(filter["end_time_to"]); err == nil {
			whereClause += " AND te.end_time <= ?"
			args = append(args, t.Format(DateTimeFormat))
		}
	}
	if filter["duration_min"] != "" || filter["duration_max"] != "" {
		whereClause += " AND te.end_time IS NOT NULL"
		if filter["duration_min"] != "" {
			if duration, err := strconv.ParseFloat(filter["duration_min"], 64); err == nil {
				durationSecs := int64(duration)
				whereClause += " AND (STRFTIME('%s', te.end_time) - STRFTIME('%s', te.start_time)) >= ?"
				args = append(args, durationSecs)
			}
		}
		if filter["duration_max"] != "" {
			if duration, err := strconv.ParseFloat(filter["duration_max"], 64); err == nil {
				durationSecs := int64(duration)
				whereClause += " AND (STRFTIME('%s', te.end_time) - STRFTIME('%s', te.start_time)) <= ?"
				args = append(args, durationSecs)
			}
		}
	}

	joinClause := `
		FROM bdopsflow_task_executions te
		LEFT JOIN bdopsflow_tasks t ON te.task_id = t.id
		LEFT JOIN bdopsflow_executors e ON te.executor_id = e.id
	`

	query := `
		SELECT te.status, COUNT(*) as count
	` + joinClause + whereClause + " GROUP BY te.status"

	var qr rqlite.QueryResult
	var err error

	if len(args) > 0 {
		stmt := rqlite.ParameterizedStatement{
			Query:     query,
			Arguments: args,
		}
		qr, err = s.DB.QueryOneParameterized(stmt)
	} else {
		qr, err = s.DB.QueryOne(query)
	}

	if err != nil {
		slog.Error("GetExecutionStats: query failed", "error", err)
		return nil, err
	}
	if qr.Err != nil {
		slog.Error("GetExecutionStats: query returned error", "error", qr.Err)
		return nil, qr.Err
	}

	stats := make(map[string]int)
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		status := rowString(row[0])
		count := int(rowInt64(row[1]))
		stats[status] = count
	}

	return stats, nil
}

func (s *SchedulerService) RecoverRunningTasksOnBecomeLeader(ctx context.Context) error {
	slog.Info("recovering running tasks on becoming leader")

	cutoffTime := time.Now().Add(-24 * time.Hour).Format(DateTimeFormat)
	query := `
		SELECT execution_id, task_id, executor_id, status, start_time, progress, progress_msg
		FROM bdopsflow_task_executions
		WHERE status = 'running'
		AND created_at > ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{cutoffTime},
	}
	qr, err := s.DB.QueryOneParameterized(stmt)
	if err != nil {
		return err
	}
	if qr.Err != nil {
		return qr.Err
	}

	type recoveryDetail struct {
		ExecutionID string
		TaskID      int64
		ExecutorID  int64
		Action      string
		Reason      string
	}
	var recoveryDetails []recoveryDetail
	recoveredCount := 0
	failedCount := 0
	errorCount := 0

	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		executionID := rowString(row[0])
		taskID := rowInt64(row[1])
		executorID := rowInt64(row[2])
		startTimeStr := rowString(row[4])
		progress := int32(rowInt(row[5]))
		progressMsg := rowString(row[6])

		slog.Debug("recovering running task",
			"execution_id", executionID,
			"task_id", taskID,
			"executor_id", executorID,
			"progress", progress,
		)

		task, taskErr := s.GetTaskByID(ctx, taskID)
		timeoutSeconds := int64(300)
		noTimeout := false
		if taskErr == nil && task.TimeoutSeconds > 0 {
			timeoutSeconds = int64(task.TimeoutSeconds)
		} else if taskErr == nil && task.TimeoutSeconds <= 0 {
			noTimeout = true
		}

		taskTimeout := false
		if !noTimeout && startTimeStr != "" {
			if startTime, parseErr := parseTimeInLocalTimezone(startTimeStr); parseErr == nil {
				if time.Since(startTime) > time.Duration(timeoutSeconds)*time.Second {
					taskTimeout = true
				}
			}
		}

		executor, execErr := s.GetExecutorByID(ctx, executorID)
		executorOnline := execErr == nil && executor.Status == "online"
		executorRecentlyActive := false
		if execErr == nil && executor.LastHeartbeat.Valid {
			executorRecentlyActive = time.Since(executor.LastHeartbeat.Time) < 90*time.Second
		}

		executorReachable := false
		if execErr == nil && executorOnline {
			executorReachable = s.pingExecutor(ctx, executor)
			if !executorReachable {
				slog.Warn("task recovery: executor is online in DB but unreachable via ping",
					"execution_id", executionID,
					"task_id", taskID,
					"executor_id", executorID,
					"executor_name", executor.Name,
					"executor_address", executor.Address,
				)
			}
		}

		if execErr != nil && executorID > 0 {
			slog.Warn("task recovery: failed to get executor info, treating as offline",
				"execution_id", executionID,
				"task_id", taskID,
				"executor_id", executorID,
				"error", execErr,
			)
		}

		renewKey := fmt.Sprintf("task:renew:%s", executionID)
		lastRenewStr, renewErr := s.redis.Get(ctx, renewKey).Result()
		noRenewal := renewErr != nil || lastRenewStr == ""

		var lastRenewSecondsAgo int64 = 9999
		if !noRenewal {
			var lastRenew int64
			fmt.Sscanf(lastRenewStr, "%d", &lastRenew)
			lastRenewSecondsAgo = time.Now().Unix() - lastRenew
		}

		lockKey := fmt.Sprintf("task:lock:%s", executionID)
		lockExists, _ := s.redis.Exists(ctx, lockKey).Result()

		renewalExpired := !noTimeout && lastRenewSecondsAgo > timeoutSeconds
		shouldFail := !executorOnline || !executorRecentlyActive || !executorReachable || noRenewal || renewalExpired || taskTimeout

		if shouldFail {
			slog.Warn("task recovery: marking task as failed",
				"execution_id", executionID,
				"task_id", taskID,
				"executor_id", executorID,
				"executor_online", executorOnline,
				"executor_recently_active", executorRecentlyActive,
				"executor_reachable", executorReachable,
				"lock_exists", lockExists,
				"task_timeout", taskTimeout,
				"no_renewal", noRenewal,
				"last_renew_seconds_ago", lastRenewSecondsAgo,
			)

			var reason string
			if !executorOnline {
				reason = "scheduler failover: executor is offline"
			} else if !executorRecentlyActive {
				reason = "scheduler failover: executor heartbeat expired"
			} else if !executorReachable {
				reason = "scheduler failover: executor is unreachable (ping failed)"
			} else if noRenewal {
				reason = "scheduler failover: no renewal record found"
			} else if renewalExpired {
				reason = fmt.Sprintf("scheduler failover: renewal expired (%d seconds ago, timeout %d)", lastRenewSecondsAgo, timeoutSeconds)
			} else {
				reason = "scheduler failover: task execution timeout"
			}

			executorName := ""
			if execErr == nil && executor != nil {
				executorName = executor.Name
			}

			s.forceFailTask(ctx, executionID, taskID, reason, executorName)
			failedCount++
			recoveryDetails = append(recoveryDetails, recoveryDetail{
				ExecutionID: executionID,
				TaskID:      taskID,
				ExecutorID:  executorID,
				Action:      "failed",
				Reason:      reason,
			})
			continue
		}

		lockTTL := s.calculateLockTTL(taskErr, task)
		if err := s.redis.Set(ctx, lockKey, "leader_recovered", time.Duration(lockTTL)*time.Second).Err(); err != nil {
			slog.Warn("failed to set task lock during recovery", "execution_id", executionID, "error", err)
		}

		if err := s.redis.Set(ctx, renewKey, time.Now().Unix(), time.Duration(lockTTL)*time.Second).Err(); err != nil {
			slog.Warn("failed to set task renew timestamp during recovery", "execution_id", executionID, "error", err)
		}

		failCountKey := fmt.Sprintf("task:renew:fail:count:%s", executionID)
		s.redis.Del(ctx, failCountKey)

		s.addRecoveryLogSafe(ctx, executionID, taskID, "info",
			fmt.Sprintf("Task recovered by new leader on executor: %s, progress: %d%%, message: %s", executor.Name, progress, progressMsg))

		recoveredCount++
		recoveryDetails = append(recoveryDetails, recoveryDetail{
			ExecutionID: executionID,
			TaskID:      taskID,
			ExecutorID:  executorID,
			Action:      "recovered",
			Reason:      fmt.Sprintf("progress: %d%%, message: %s", progress, progressMsg),
		})
	}

	for _, detail := range recoveryDetails {
		slog.Info("task recovery detail",
			"execution_id", detail.ExecutionID,
			"task_id", detail.TaskID,
			"executor_id", detail.ExecutorID,
			"action", detail.Action,
			"reason", detail.Reason,
		)
	}

	slog.Info("finished recovering running tasks",
		"recovered_count", recoveredCount,
		"failed_count", failedCount,
		"error_count", errorCount,
		"total", recoveredCount+failedCount+errorCount,
	)
	return nil
}

func (s *SchedulerService) calculateLockTTL(taskErr error, task *model.Task) int64 {
	lockTTL := int64(300)
	if taskErr == nil && task.TimeoutSeconds > 0 {
		lockTTL = int64(task.TimeoutSeconds) * 2
	} else if taskErr == nil && task.TimeoutSeconds <= 0 {
		lockTTL = 3600
	}
	if lockTTL < 60 {
		lockTTL = 60
	}
	if lockTTL > 7200 {
		lockTTL = 7200
	}
	return lockTTL
}

func (s *SchedulerService) pingExecutor(ctx context.Context, executor *model.Executor) bool {
	if executor == nil {
		return false
	}

	if s.connectivityChecker != nil && s.connectivityChecker.IsExecutorConnected(executor.Name) {
		return true
	}

	if executor.Address == "" {
		return false
	}

	addr := executor.Address
	if !strings.Contains(addr, ":") {
		addr = addr + ":50051"
	}

	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		slog.Debug("ping executor: TCP dial failed",
			"executor_name", executor.Name,
			"address", addr,
			"error", err,
		)
		return false
	}
	conn.Close()
	return true
}

// ============================================================================
// 任务日志清理功能
// ============================================================================

// ExecutionCleanupFilter 执行记录清理筛选条件。
type ExecutionCleanupFilter struct {
	RetentionDays int    // 保留天数（>0 才执行清理；=0 跳过）
	TimeFrom      string // 可选，end_time 下限（YYYY-MM-DD 格式）
	TimeTo        string // 可选，end_time 上限（YYYY-MM-DD 格式）
	TaskName      string // 可选，任务名模糊匹配（JOIN bdopsflow_tasks）
	ExecutorName  string // 可选，执行器名模糊匹配（JOIN bdopsflow_executors）
	DomainID      int64  // 可选，仅清理指定领域的数据
}

// TaskLogCleanupFilter 过程日志清理筛选条件。
type TaskLogCleanupFilter struct {
	RetentionDays int    // 保留天数（>0 才执行清理；=0 跳过）
	TimeFrom      string // 可选，log_time 下限（YYYY-MM-DD 格式）
	TimeTo        string // 可选，log_time 上限（YYYY-MM-DD 格式）
	TaskName      string // 可选，任务名模糊匹配（JOIN bdopsflow_tasks）
	ExecutorName  string // 可选，执行器名模糊匹配（JOIN bdopsflow_executors）
	DomainID      int64  // 可选，仅清理指定领域的数据
}

// GetExecutionRetentionDays 读取执行记录保留天数。
// 返回 0 表示禁用自动清理；配置缺失或异常时回退默认值 30。
func (s *SchedulerService) GetExecutionRetentionDays() int {
	svc := sysconfig.GetGlobalService()
	if svc != nil {
		days := svc.GetInt("task_execution.retention_days")
		if days >= 0 {
			return days
		}
	}
	return 30
}

// GetTaskLogRetentionDays 读取过程日志保留天数。
// 返回 0 表示禁用自动清理；配置缺失或异常时回退默认值 30。
func (s *SchedulerService) GetTaskLogRetentionDays() int {
	svc := sysconfig.GetGlobalService()
	if svc != nil {
		days := svc.GetInt("task_log.retention_days")
		if days >= 0 {
			return days
		}
	}
	return 30
}

// CleanExpiredExecutions 清理过期的执行记录，级联删除关联的过程日志。
//
// 实现策略：分批删除（每批 1000 条），每批先收集 execution_id → 删过程日志 → 删执行记录。
// 每批都用 context + 超时保护，避免长时间独占锁。
// 兼容 rqlite：使用子查询 + LIMIT 的 DELETE 模式。
//
// 返回值：已删除的执行记录条数；如果 context 中途超时或取消，返回已删除数量 + ctx.Err()。
func (s *SchedulerService) CleanExpiredExecutions(ctx context.Context, filters ExecutionCleanupFilter) (int64, error) {
	if filters.RetentionDays <= 0 {
		slog.Info("CleanExpiredExecutions: retention_days <= 0, skip")
		return 0, nil
	}

	cutoffTime := time.Now().AddDate(0, 0, -filters.RetentionDays).Format(DateTimeFormat)
	const batchSize = 1000
	var totalDeleted int64

	// 构建 JOIN 条件和参数
	var joinClauses []string
	var conditions []string
	var args []interface{}

	// 主表条件：过期
	conditions = append(conditions, "te.end_time < ?")
	args = append(args, cutoffTime)

	// 按当前领域隔离：仅清理当前领域的执行记录
	if filters.DomainID > 0 {
		conditions = append(conditions, "te.task_id IN (SELECT id FROM bdopsflow_tasks WHERE domain_id = ?)")
		args = append(args, filters.DomainID)
	}

	if filters.TaskName != "" {
		joinClauses = append(joinClauses, "JOIN bdopsflow_tasks t ON te.task_id = t.id")
		conditions = append(conditions, "t.name LIKE ?")
		args = append(args, "%"+filters.TaskName+"%")
	}
	if filters.ExecutorName != "" {
		joinClauses = append(joinClauses, "LEFT JOIN bdopsflow_executors e ON te.executor_id = e.id")
		conditions = append(conditions, "e.name LIKE ?")
		args = append(args, "%"+filters.ExecutorName+"%")
	}
	if filters.TimeFrom != "" {
		conditions = append(conditions, "te.end_time >= ?")
		args = append(args, filters.TimeFrom+" 00:00:00")
	}
	if filters.TimeTo != "" {
		conditions = append(conditions, "te.end_time <= ?")
		args = append(args, filters.TimeTo+" 23:59:59")
	}

	joinSQL := strings.Join(joinClauses, " ")
	whereSQL := strings.Join(conditions, " AND ")

	slog.Info("CleanExpiredExecutions: start",
		"retention_days", filters.RetentionDays,
		"cutoff_time", cutoffTime,
		"task_name", filters.TaskName,
		"executor_name", filters.ExecutorName,
		"time_from", filters.TimeFrom,
		"time_to", filters.TimeTo,
	)

	for {
		if ctx.Err() != nil {
			slog.Info("CleanExpiredExecutions: interrupted by context",
				"deleted_count", totalDeleted, "retention_days", filters.RetentionDays)
			return totalDeleted, ctx.Err()
		}

		// 收集一批 execution_id
		collectSQL := fmt.Sprintf(`
			SELECT te.execution_id FROM bdopsflow_task_executions te %s
			WHERE %s
			LIMIT %d
		`, joinSQL, whereSQL, batchSize)

		qr, err := s.DB.QueryOneParameterized(rqlite.ParameterizedStatement{
			Query:     collectSQL,
			Arguments: args,
		})
		if err != nil {
			slog.Error("CleanExpiredExecutions: query execution_ids failed",
				"error", err, "deleted_so_far", totalDeleted)
			return totalDeleted, err
		}
		if qr.Err != nil {
			slog.Error("CleanExpiredExecutions: query result error",
				"error", qr.Err, "deleted_so_far", totalDeleted)
			return totalDeleted, qr.Err
		}

		var executionIDs []string
		for qr.Next() {
			row, err := qr.Slice()
			if err != nil {
				continue
			}
			if id, ok := row[0].(string); ok && id != "" {
				executionIDs = append(executionIDs, id)
			}
		}

		if len(executionIDs) == 0 {
			break // 没有过期数据了
		}

		// 拼接 IN 子句参数
		placeholders := make([]string, len(executionIDs))
		delArgs := make([]interface{}, len(executionIDs))
		for i, id := range executionIDs {
			placeholders[i] = "?"
			delArgs[i] = id
		}
		inClause := strings.Join(placeholders, ",")

		// 同事务：先删过程日志，再删执行记录
		batchStmts := []rqlite.ParameterizedStatement{
			{
				Query:     fmt.Sprintf("DELETE FROM bdopsflow_task_logs WHERE execution_id IN (%s)", inClause),
				Arguments: delArgs,
			},
			{
				Query:     fmt.Sprintf("DELETE FROM bdopsflow_task_executions WHERE execution_id IN (%s)", inClause),
				Arguments: delArgs,
			},
		}

		results, err := s.DB.WriteParameterized(batchStmts)
		if err != nil {
			slog.Error("CleanExpiredExecutions: batch delete failed",
				"error", err, "deleted_so_far", totalDeleted)
			return totalDeleted, err
		}

		var batchDeleted int64
		if len(results) > 1 {
			batchDeleted = results[1].RowsAffected
		}
		totalDeleted += batchDeleted

		// 本批删除量小于 batchSize，全部清理完成
		if batchDeleted < batchSize {
			break
		}
	}

	slog.Info("CleanExpiredExecutions: done",
		"deleted_count", totalDeleted, "retention_days", filters.RetentionDays, "cutoff_time", cutoffTime)
	return totalDeleted, nil
}

// CleanExpiredTaskLogs 清理过期的过程日志，不触碰执行记录。
//
// 实现策略：分批删除（每批 1000 条），子查询 + LIMIT 兼容 rqlite。
//
// 返回值：已删除的过程日志条数；如果 context 中途超时或取消，返回已删除数量 + ctx.Err()。
func (s *SchedulerService) CleanExpiredTaskLogs(ctx context.Context, filters TaskLogCleanupFilter) (int64, error) {
	if filters.RetentionDays <= 0 {
		slog.Info("CleanExpiredTaskLogs: retention_days <= 0, skip")
		return 0, nil
	}

	cutoffTime := time.Now().AddDate(0, 0, -filters.RetentionDays).Format(DateTimeFormat)
	const batchSize = 1000
	var totalDeleted int64

	// 构建 JOIN 条件和参数
	var joinClauses []string
	var conditions []string
	var args []interface{}

	// 主表条件：过期
	conditions = append(conditions, "tl.log_time < ?")
	args = append(args, cutoffTime)

	// 按当前领域隔离：仅清理当前领域任务的过程日志
	if filters.DomainID > 0 {
		conditions = append(conditions, "tl.task_id IN (SELECT id FROM bdopsflow_tasks WHERE domain_id = ?)")
		args = append(args, filters.DomainID)
	}

	if filters.TaskName != "" {
		joinClauses = append(joinClauses, "JOIN bdopsflow_tasks t ON tl.task_id = t.id")
		conditions = append(conditions, "t.name LIKE ?")
		args = append(args, "%"+filters.TaskName+"%")
	}
	if filters.ExecutorName != "" {
		joinClauses = append(joinClauses, "LEFT JOIN bdopsflow_executors e ON tl.executor_id = e.id")
		conditions = append(conditions, "e.name LIKE ?")
		args = append(args, "%"+filters.ExecutorName+"%")
	}
	if filters.TimeFrom != "" {
		conditions = append(conditions, "tl.log_time >= ?")
		args = append(args, filters.TimeFrom+" 00:00:00")
	}
	if filters.TimeTo != "" {
		conditions = append(conditions, "tl.log_time <= ?")
		args = append(args, filters.TimeTo+" 23:59:59")
	}

	joinSQL := strings.Join(joinClauses, " ")
	whereSQL := strings.Join(conditions, " AND ")

	slog.Info("CleanExpiredTaskLogs: start",
		"retention_days", filters.RetentionDays,
		"cutoff_time", cutoffTime,
		"task_name", filters.TaskName,
		"executor_name", filters.ExecutorName,
		"time_from", filters.TimeFrom,
		"time_to", filters.TimeTo,
	)

	for {
		if ctx.Err() != nil {
			slog.Info("CleanExpiredTaskLogs: interrupted by context",
				"deleted_count", totalDeleted, "retention_days", filters.RetentionDays)
			return totalDeleted, ctx.Err()
		}

		// 子查询分批删除（兼容 rqlite 不支持 DELETE ... LIMIT 的环境）
		deleteSQL := fmt.Sprintf(`
			DELETE FROM bdopsflow_task_logs WHERE id IN (
				SELECT tl.id FROM bdopsflow_task_logs tl %s
				WHERE %s
				LIMIT %d
			)
		`, joinSQL, whereSQL, batchSize)

		result, err := s.DB.WriteOneParameterized(rqlite.ParameterizedStatement{
			Query:     deleteSQL,
			Arguments: args,
		})
		if err != nil {
			slog.Error("CleanExpiredTaskLogs: batch delete failed",
				"error", err, "deleted_so_far", totalDeleted)
			return totalDeleted, err
		}
		if result.Err != nil {
			slog.Error("CleanExpiredTaskLogs: batch delete result error",
				"error", result.Err, "deleted_so_far", totalDeleted)
			return totalDeleted, result.Err
		}

		deleted := result.RowsAffected
		totalDeleted += deleted

		// 本批删除量小于 batchSize，全部清理完成
		if deleted < batchSize {
			break
		}
	}

	slog.Info("CleanExpiredTaskLogs: done",
		"deleted_count", totalDeleted, "retention_days", filters.RetentionDays, "cutoff_time", cutoffTime)
	return totalDeleted, nil
}
