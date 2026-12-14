package handler

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/lynnyq/bdopsflow/scheduler/internal/datasource"
	"github.com/lynnyq/bdopsflow/scheduler/internal/datasource/driver"
	"github.com/lynnyq/bdopsflow/scheduler/internal/metrics"
	"github.com/lynnyq/bdopsflow/scheduler/internal/model"
	"github.com/lynnyq/bdopsflow/scheduler/internal/service"
	sysconfig "github.com/lynnyq/bdopsflow/scheduler/internal/system_config"
	"github.com/redis/go-redis/v9"
)

type QueryHandler struct {
	dsService         *datasource.DatasourceService
	manager           *datasource.Manager
	configService     *sysconfig.Service
	cacheService      *datasource.CacheService
	concurrentService *datasource.ConcurrentService
	instancePermSvc   *service.InstancePermissionService
	registry          queryRegistry

	// 运行时配置缓存（用于热更新）
	runtimeConfig struct {
		defaultLimit         int
		maxExportRows        int
		queryTimeout         int
		maxSQLLength         int
		maxConcurrentPerUser int
		maxConcurrentGlobal  int
		allowWriteSQL        bool
		metadataTimeout      int
		mu                   sync.RWMutex
	}
}

// queryRegistry 查询注册表接口，支持本地内存和 Redis 分布式实现
type queryRegistry interface {
	Register(query *RunningQuery)
	Get(queryID string) (*RunningQuery, bool)
	UpdateResult(queryID string, result *driver.QueryResult, execTime float64)
	UpdateError(queryID string, errMsg string, execTime float64)
	Cancel(queryID string) bool
	SetRunning(queryID string)
	Cleanup(maxAge time.Duration)
	StartCleanupLoop(interval, maxAge time.Duration)
	RegisterObserver(observer QueryObserver)
	UnregisterObserver(observer QueryObserver)
}

func NewQueryHandler(dsService *datasource.DatasourceService, manager *datasource.Manager, configService *sysconfig.Service, cacheService *datasource.CacheService, concurrentService *datasource.ConcurrentService, instancePermSvc *service.InstancePermissionService, redisClient *redis.Client, nodeID string) *QueryHandler {
	var registry queryRegistry
	if redisClient != nil {
		registry = NewDistributedQueryRegistry(redisClient, nodeID)
		slog.Info("using distributed query registry (Redis-backed)", "node_id", nodeID)
	} else {
		registry = NewQueryRegistry()
		slog.Info("using local query registry (in-memory)")
	}
	registry.StartCleanupLoop(5*time.Minute, 30*time.Minute)

	h := &QueryHandler{
		dsService:         dsService,
		manager:           manager,
		configService:     configService,
		cacheService:      cacheService,
		concurrentService: concurrentService,
		instancePermSvc:   instancePermSvc,
		registry:          registry,
	}

	// 初始化运行时配置
	h.refreshRuntimeConfig()

	// 注册为配置观察者，实现热更新
	configService.RegisterObserver(h)

	return h
}

// OnConfigChanged 实现 ConfigObserver 接口，配置变更时自动更新
func (h *QueryHandler) OnConfigChanged(key, value string) {
	h.refreshRuntimeConfig()
	slog.Info("query handler config updated", "key", key, "value", value)
}

// refreshRuntimeConfig 刷新运行时配置缓存
func (h *QueryHandler) refreshRuntimeConfig() {
	h.runtimeConfig.mu.Lock()
	defer h.runtimeConfig.mu.Unlock()

	h.runtimeConfig.defaultLimit = h.configService.GetInt("datasource.default_limit")
	h.runtimeConfig.maxExportRows = h.configService.GetInt("datasource.max_export_rows")
	h.runtimeConfig.queryTimeout = h.configService.GetInt("datasource.query_timeout")
	h.runtimeConfig.maxSQLLength = h.configService.GetInt("datasource.max_sql_length")
	h.runtimeConfig.maxConcurrentPerUser = h.configService.GetInt("datasource.max_concurrent_per_user")
	h.runtimeConfig.maxConcurrentGlobal = h.configService.GetInt("datasource.max_concurrent_global")
	h.runtimeConfig.allowWriteSQL = h.configService.GetBool("datasource.allow_write_sql")
	h.runtimeConfig.metadataTimeout = h.configService.GetInt("datasource.metadata_timeout")
}

func (h *QueryHandler) Execute(c *gin.Context) {
	var req struct {
		DatasourceID int64  `json:"datasource_id" binding:"required"`
		SQL          string `json:"sql" binding:"required"`
		Database     string `json:"database"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	sqlPreview := truncateSQLPreview(req.SQL)
	slog.Debug("query execute request", "datasource_id", req.DatasourceID, "database", req.Database, "sql_preview", sqlPreview)

	// 直接从 configService 读取，确保配置修改后立即生效
	maxSQLLength := h.configService.GetInt("datasource.max_sql_length")

	if maxSQLLength > 0 && len(req.SQL) > maxSQLLength {
		slog.Warn("sql exceeds max length", "datasource_id", req.DatasourceID, "sql_length", len(req.SQL), "max_length", maxSQLLength)
		Fail(c, CodeQueryNoDatasource, "SQL语句超过最大长度限制")
		return
	}

	ds, err := h.dsService.GetByID(c.Request.Context(), req.DatasourceID)
	if err != nil {
		slog.Error("datasource not found", "datasource_id", req.DatasourceID, "error", err)
		NotFound(c, "数据源不存在")
		return
	}

	// 设置审计日志上下文：记录查询的目标数据源、数据库和 SQL 预览，
	// 便于审计时追踪“谁在哪个数据源上执行了什么 SQL”。
	// 放在 ds 查询之后，确保数据源存在再记录，且能拿到数据源名称。
	c.Set("audit_resource_id", strconv.FormatInt(req.DatasourceID, 10))
	c.Set("audit_resource_name", ds.Name)
	c.Set("audit_detail", crossDomainAuditPrefix(c)+fmt.Sprintf("数据源: %s (ID: %d)\n数据库: %s\nSQL预览: %s", ds.Name, req.DatasourceID, defaultDBName(req.Database), sqlPreview))
	if !ds.IsEnabled {
		slog.Warn("datasource is disabled", "datasource_id", req.DatasourceID, "name", ds.Name)
		Fail(c, CodeQueryDisabled, "数据源已被禁用，无法执行查询")
		return
	}

	if !h.isSelectOnly(req.SQL, ds.AllowWriteSQL, ds.Type) {
		slog.Warn("sql type not allowed", "datasource_id", req.DatasourceID, "sql_preview", sqlPreview)
		Fail(c, CodeQueryConnectFailed, "仅允许执行SELECT查询，DML/DDL操作需要数据源管理员启用写入权限")
		return
	}

	// 直接从 configService 读取最新值，避免 runtimeConfig 异步更新延迟导致读到旧值。
	// runtimeConfig 通过观察者模式异步刷新，配置刚修改后短时间内可能还是旧值。
	defaultLimit := h.configService.GetInt("datasource.default_limit")
	if defaultLimit <= 0 {
		defaultLimit = 1000
	}

	if h.cacheService != nil {
		cached, hit, err := h.cacheService.Get(c.Request.Context(), req.DatasourceID, req.Database, req.SQL, defaultLimit)
		if err == nil && hit {
			slog.Debug("query cache hit", "datasource_id", req.DatasourceID, "row_count", cached.RowCount)
			queryID := "q_" + time.Now().Format("20060102") + "_" + uuid.New().String()[:8]
			Success(c, gin.H{
				"query_id":       queryID,
				"status":         string(QueryStatusCompleted),
				"columns":        cached.Columns,
				"rows":           cached.Rows,
				"row_count":      cached.RowCount,
				"from_cache":     true,
				"execution_time": 0,
			})
			return
		}
		if err != nil {
			slog.Debug("query cache miss", "datasource_id", req.DatasourceID, "error", err)
		}
	}

	userID, _ := c.Get("user_id")
	var uid int64
	if v, ok := userID.(int64); ok {
		uid = v
	}

	if h.concurrentService != nil {
		release, err := h.concurrentService.AcquireForDatasource(c.Request.Context(), uid, req.DatasourceID)
		if err != nil {
			if err == datasource.ErrDatasourceConcurrentLimit {
				slog.Warn("datasource concurrent query limit reached", "user_id", userID, "datasource_id", req.DatasourceID)
				Fail(c, CodeConcurrentLimit, "该数据源并发查询数已达上限，请稍后重试")
				return
			}
			if err == datasource.ErrConcurrentLimit {
				slog.Warn("concurrent query limit reached", "user_id", userID, "datasource_id", req.DatasourceID)
				Fail(c, CodeConcurrentLimit, "并发查询数量已达上限，请稍后重试")
				return
			}
			if err == datasource.ErrPoolExhausted {
				slog.Warn("datasource connection pool exhausted", "user_id", userID, "datasource_id", req.DatasourceID)
				Fail(c, CodeConcurrentLimit, "数据源连接池已满，请稍后重试")
				return
			}
			slog.Error("concurrent check failed", "user_id", userID, "datasource_id", req.DatasourceID, "error", err)
			Fail(c, CodeQueryError, "并发检查失败，请稍后重试")
			return
		}
		defer release()
	}

	queryID := "q_" + time.Now().Format("20060102") + "_" + uuid.New().String()[:8]

	// 直接从 configService 读取，确保配置修改后立即生效
	queryTimeout := h.configService.GetInt("datasource.query_timeout")
	if queryTimeout <= 0 {
		queryTimeout = 60
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(queryTimeout)*time.Second)

	domainID, _ := c.Get("current_domain_id")
	var dID int64
	if v, ok := domainID.(int64); ok {
		dID = v
	}

	runningQuery := &RunningQuery{
		QueryID:      queryID,
		DatasourceID: req.DatasourceID,
		Database:     req.Database,
		SQL:          req.SQL,
		UserID:       uid,
		Status:       QueryStatusPending,
		CancelFunc:   cancel,
	}
	h.registry.Register(runningQuery)

	go h.executeQuerySafe(ctx, cancel, queryID, ds, req, uid, dID, defaultLimit)

	Success(c, gin.H{
		"query_id": queryID,
		"status":   string(QueryStatusPending),
	})
}

func (h *QueryHandler) executeQuerySafe(ctx context.Context, cancel context.CancelFunc, queryID string, ds *model.Datasource, req struct {
	DatasourceID int64  `json:"datasource_id" binding:"required"`
	SQL          string `json:"sql" binding:"required"`
	Database     string `json:"database"`
}, uid int64, domainID int64, defaultLimit int) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("query execution panic recovered", "query_id", queryID, "datasource_id", req.DatasourceID, "panic", r)
			h.registry.UpdateError(queryID, fmt.Sprintf("查询执行异常: %v", r), 0)
		}
	}()
	h.executeQuery(ctx, cancel, queryID, ds, req, uid, domainID, defaultLimit)
}

func (h *QueryHandler) executeQuery(ctx context.Context, cancel context.CancelFunc, queryID string, ds *model.Datasource, req struct {
	DatasourceID int64  `json:"datasource_id" binding:"required"`
	SQL          string `json:"sql" binding:"required"`
	Database     string `json:"database"`
}, uid int64, domainID int64, defaultLimit int) {
	h.registry.SetRunning(queryID)

	drv, err := h.manager.GetDriver(ctx, ds)
	if err != nil {
		slog.Error("failed to get datasource driver", "query_id", queryID, "datasource_id", req.DatasourceID, "type", ds.Type, "error", err)
		h.registry.UpdateError(queryID, "连接数据源失败，请检查数据源配置", 0)
		return
	}

	startTime := time.Now()
	// defaultLimit 由 Execute 传入，确保整个请求生命周期（cache Get/ApplyLimitToSQL/cache Set）使用同一个值。
	// 避免异步执行期间配置变更导致 cache key 与实际查询限制不一致。
	if defaultLimit <= 0 {
		defaultLimit = 1000
	}
	querySQL := driver.ApplyLimitToSQL(req.SQL, defaultLimit, ds.Type)

	// 使用统一重试机制执行查询
	var result *driver.QueryResult
	retryCfg := driver.DefaultRetryConfig
	result, err = driver.WithRetry(ctx, retryCfg, func(queryCtx context.Context) (*driver.QueryResult, error) {
		return drv.QueryWithDB(queryCtx, querySQL, req.Database)
	}, ds.Type)

	execTime := time.Since(startTime).Seconds()

	metrics.DatasourceQueryDurationSeconds.Observe(execTime)

	history := &model.QueryHistory{
		QueryID:        queryID,
		DatasourceID:   &ds.ID,
		DatasourceName: ds.Name,
		SQLText:        req.SQL,
		Database:       req.Database,
		ExecutionTime:  execTime,
		ExecutedBy:     int64Ptr(uid),
		DomainID:       domainID,
	}

	if ctx.Err() == context.Canceled {
		history.Status = "cancelled"
		history.ErrorMessage = "查询已被用户取消"
		h.dsService.RecordQueryHistory(context.Background(), history)
		h.registry.UpdateError(queryID, "查询已被用户取消", execTime)
		metrics.DatasourceQueries.WithLabelValues(ds.Type, "cancelled").Inc()
		slog.Info("query cancelled by user", "query_id", queryID, "datasource_id", req.DatasourceID, "execution_time", execTime)
		return
	}

	if err != nil {
		history.Status = "failed"
		history.ErrorMessage = err.Error()
		h.dsService.RecordQueryHistory(context.Background(), history)
		slog.Error("query execution failed", "query_id", queryID, "datasource_id", req.DatasourceID, "datasource_name", ds.Name, "database", req.Database, "execution_time", execTime, "error", err)
		h.registry.UpdateError(queryID, err.Error(), execTime)
		metrics.DatasourceQueries.WithLabelValues(ds.Type, "failed").Inc()
		return
	}

	if result == nil {
		history.Status = "failed"
		history.ErrorMessage = "查询返回空结果"
		h.dsService.RecordQueryHistory(context.Background(), history)
		slog.Error("query returned nil result", "query_id", queryID, "datasource_id", req.DatasourceID, "datasource_name", ds.Name, "database", req.Database, "execution_time", execTime)
		h.registry.UpdateError(queryID, "查询返回空结果，请检查SQL语句或数据源连接", execTime)
		metrics.DatasourceQueries.WithLabelValues(ds.Type, "failed").Inc()
		return
	}

	history.Status = "success"
	history.RowCount = int(result.RowCount)
	h.dsService.RecordQueryHistory(context.Background(), history)
	slog.Info("query executed successfully", "query_id", queryID, "datasource_id", req.DatasourceID, "datasource_name", ds.Name, "database", req.Database, "row_count", result.RowCount, "execution_time", execTime)
	metrics.DatasourceQueries.WithLabelValues(ds.Type, "success").Inc()

	if h.cacheService != nil {
		if err := h.cacheService.Set(context.Background(), req.DatasourceID, req.Database, req.SQL, defaultLimit, result); err != nil {
			slog.Warn("failed to cache query result", "query_id", queryID, "datasource_id", req.DatasourceID, "error", err)
		}
	}

	h.registry.UpdateResult(queryID, result, execTime)
}

func (h *QueryHandler) GetMetadata(c *gin.Context) {
	startTime := time.Now()
	dsID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	level := c.Query("level")
	database := c.Query("database")
	table := c.Query("table")

	slog.Debug("GetMetadata: request received", "module", "query", "datasource_id", dsID, "level", level, "database", database, "table", table)

	ds, err := h.dsService.GetByID(c.Request.Context(), dsID)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}

	// 直接从 configService 读取，确保配置修改后立即生效
	metadataTimeout := h.configService.GetInt("datasource.metadata_timeout")
	if metadataTimeout <= 0 {
		metadataTimeout = 60
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Duration(metadataTimeout)*time.Second)
	defer cancel()

	// GetDriver 使用独立的短超时，避免慢 Hive 源的 Ping/connect 阻塞整个 metadata 请求
	// metadata 请求是同步的，如果 GetDriver 阻塞会占用 HTTP 连接，导致浏览器连接池耗尽
	getDriverCtx, getDriverCancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	drv, err := h.manager.GetDriver(getDriverCtx, ds)
	getDriverCancel()
	if err != nil {
		slog.Warn("GetMetadata: failed to get driver", "module", "query", "datasource_id", dsID, "type", ds.Type, "error", err, "elapsed", time.Since(startTime))
		Fail(c, CodeDatasourceNotFound, "连接数据源失败，请检查数据源配置")
		return
	}

	// 检查连接池是否已满，满了直接返回错误，避免 acquire 阻塞占用浏览器连接
	// 浏览器每个域名最多 6 个并发连接，metadata 请求阻塞 30s 会导致连接池耗尽
	if pu, ok := drv.(driver.PoolConfigUpdater); ok {
		_, _, inUse, maxOpen := pu.GetPoolStats()
		if inUse >= maxOpen {
			slog.Warn("GetMetadata: connection pool fully occupied", "module", "query", "datasource_id", dsID, "type", ds.Type, "in_use", inUse, "max_open", maxOpen)
			Fail(c, CodeConcurrentLimit, "数据源连接池已满，请稍后重试")
			return
		}
	}

	switch level {
	case "databases":
		// 尝试从服务端缓存获取
		if h.cacheService != nil {
			cachedData, hit, cacheErr := h.cacheService.GetMetadata(ctx, dsID, "databases", "")
			if cacheErr != nil {
				slog.Debug("GetMetadata: databases cache lookup failed", "datasource_id", dsID, "error", cacheErr)
			}
			if hit && cachedData != nil {
				var dbs []string
				if err := json.Unmarshal(cachedData, &dbs); err == nil {
					slog.Debug("GetMetadata: databases cache hit", "datasource_id", dsID, "count", len(dbs), "elapsed", time.Since(startTime))
					Success(c, dbs)
					return
				}
			}
		}

		dbs, err := drv.GetDatabases(ctx)
		if err != nil {
			elapsed := time.Since(startTime)
			if isPoolBusyError(err) {
				slog.Warn("GetMetadata: databases pool busy", "module", "query", "datasource_id", dsID, "type", ds.Type, "elapsed", elapsed)
				Fail(c, CodeConcurrentLimit, "数据源连接池已满，请稍后重试")
			} else if ctx.Err() == context.DeadlineExceeded {
				slog.Warn("GetMetadata: databases timeout", "module", "query", "datasource_id", dsID, "type", ds.Type, "elapsed", elapsed)
				Fail(c, CodeQueryError, "获取数据库列表超时，请稍后重试")
			} else {
				slog.Error("GetMetadata: databases failed", "module", "query", "datasource_id", dsID, "type", ds.Type, "error", err, "elapsed", elapsed)
				Fail(c, CodeQueryError, "获取数据库列表失败: "+err.Error())
			}
			return
		}
		slog.Debug("GetMetadata: databases success", "module", "query", "datasource_id", dsID, "count", len(dbs), "elapsed", time.Since(startTime))

		// 写入服务端缓存
		if h.cacheService != nil {
			if data, marshalErr := json.Marshal(dbs); marshalErr == nil {
				if cacheErr := h.cacheService.SetMetadata(ctx, dsID, "databases", "", data); cacheErr != nil {
					slog.Debug("GetMetadata: failed to cache databases", "datasource_id", dsID, "error", cacheErr)
				}
			}
		}

		Success(c, dbs)
	case "tables":
		// 尝试从服务端缓存获取
		if h.cacheService != nil && database != "" {
			cachedData, hit, cacheErr := h.cacheService.GetMetadata(ctx, dsID, "tables", database)
			if cacheErr != nil {
				slog.Debug("GetMetadata: tables cache lookup failed", "datasource_id", dsID, "database", database, "error", cacheErr)
			}
			if hit && cachedData != nil {
				var tables []driver.TableInfo
				if err := json.Unmarshal(cachedData, &tables); err == nil {
					slog.Debug("GetMetadata: tables cache hit", "datasource_id", dsID, "database", database, "count", len(tables), "elapsed", time.Since(startTime))
					Success(c, tables)
					return
				}
			}
		}

		tables, err := drv.GetTables(ctx, database)
		if err != nil {
			elapsed := time.Since(startTime)
			if isPoolBusyError(err) {
				slog.Warn("GetMetadata: tables pool busy", "module", "query", "datasource_id", dsID, "database", database, "elapsed", elapsed)
				Fail(c, CodeConcurrentLimit, "数据源连接池已满，请稍后重试")
			} else if ctx.Err() == context.DeadlineExceeded {
				slog.Warn("GetMetadata: tables timeout", "module", "query", "datasource_id", dsID, "database", database, "elapsed", elapsed)
				Fail(c, CodeQueryError, "获取数据表列表超时，请稍后重试")
			} else {
				slog.Error("GetMetadata: tables failed", "module", "query", "datasource_id", dsID, "database", database, "error", err, "elapsed", elapsed)
				Fail(c, CodeQueryError, "获取数据表列表失败: "+err.Error())
			}
			return
		}
		slog.Debug("GetMetadata: tables success", "module", "query", "datasource_id", dsID, "database", database, "count", len(tables), "elapsed", time.Since(startTime))

		// 写入服务端缓存
		if h.cacheService != nil && database != "" {
			if data, marshalErr := json.Marshal(tables); marshalErr == nil {
				if cacheErr := h.cacheService.SetMetadata(ctx, dsID, "tables", database, data); cacheErr != nil {
					slog.Debug("GetMetadata: failed to cache tables", "datasource_id", dsID, "database", database, "error", cacheErr)
				}
			}
		}

		Success(c, tables)
	case "columns":
		// 尝试从服务端缓存获取
		if h.cacheService != nil && database != "" && table != "" {
			cachedData, hit, cacheErr := h.cacheService.GetMetadata(ctx, dsID, "columns", database+"."+table)
			if cacheErr != nil {
				slog.Debug("GetMetadata: columns cache lookup failed", "datasource_id", dsID, "database", database, "table", table, "error", cacheErr)
			}
			if hit && cachedData != nil {
				var columns []driver.ColumnInfo
				if err := json.Unmarshal(cachedData, &columns); err == nil {
					slog.Debug("GetMetadata: columns cache hit", "datasource_id", dsID, "database", database, "table", table, "count", len(columns), "elapsed", time.Since(startTime))
					Success(c, columns)
					return
				}
			}
		}

		columns, err := drv.GetColumns(ctx, database, table)
		if err != nil {
			elapsed := time.Since(startTime)
			if isPoolBusyError(err) {
				slog.Warn("GetMetadata: columns pool busy", "module", "query", "datasource_id", dsID, "database", database, "table", table, "elapsed", elapsed)
				Fail(c, CodeConcurrentLimit, "数据源连接池已满，请稍后重试")
			} else if ctx.Err() == context.DeadlineExceeded {
				slog.Warn("GetMetadata: columns timeout", "module", "query", "datasource_id", dsID, "database", database, "table", table, "elapsed", elapsed)
				Fail(c, CodeQueryError, "获取字段列表超时，请稍后重试")
			} else {
				slog.Error("GetMetadata: columns failed", "module", "query", "datasource_id", dsID, "database", database, "table", table, "error", err, "elapsed", elapsed)
				Fail(c, CodeQueryError, "获取字段列表失败: "+err.Error())
			}
			return
		}
		slog.Debug("GetMetadata: columns success", "module", "query", "datasource_id", dsID, "database", database, "table", table, "count", len(columns), "elapsed", time.Since(startTime))

		// 写入服务端缓存
		if h.cacheService != nil && database != "" && table != "" {
			if data, marshalErr := json.Marshal(columns); marshalErr == nil {
				if cacheErr := h.cacheService.SetMetadata(ctx, dsID, "columns", database+"."+table, data); cacheErr != nil {
					slog.Debug("GetMetadata: failed to cache columns", "datasource_id", dsID, "database", database, "table", table, "error", cacheErr)
				}
			}
		}

		Success(c, columns)
	default:
		BadRequest(c, "无效的元数据层级，必须是 databases/tables/columns")
	}
}

func (h *QueryHandler) ExportCSV(c *gin.Context) {
	var req struct {
		DatasourceID int64  `json:"datasource_id" binding:"required"`
		SQL          string `json:"sql" binding:"required"`
		Database     string `json:"database"`
		MaxRows      int    `json:"max_rows"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	// 直接从 configService 读取最新值，避免 runtimeConfig 异步更新延迟导致读到旧值。
	maxExportRows := h.configService.GetInt("datasource.max_export_rows")

	// 安全兜底：配置未加载或为非正值时使用默认值，避免 ApplyLimitToSQL 不应用 LIMIT 导致全表导出
	if maxExportRows <= 0 {
		maxExportRows = 1000
	}

	if req.MaxRows > 0 && req.MaxRows < maxExportRows {
		maxExportRows = req.MaxRows
	}

	ds, err := h.dsService.GetByID(c.Request.Context(), req.DatasourceID)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}

	if !h.isSelectOnly(req.SQL, ds.AllowWriteSQL, ds.Type) {
		Fail(c, CodeQueryConnectFailed, "仅允许执行SELECT查询，DML/DDL操作需要数据源管理员启用写入权限")
		return
	}

	// 设置审计日志上下文：导出操作需要记录数据源、SQL 和导出行数限制，
	// 便于审计追踪“谁导出了哪个数据源的什么数据、导出规模多大”。
	c.Set("audit_resource_id", strconv.FormatInt(req.DatasourceID, 10))
	c.Set("audit_resource_name", ds.Name)
	c.Set("audit_detail", crossDomainAuditPrefix(c)+fmt.Sprintf("数据源: %s (ID: %d)\n数据库: %s\nSQL预览: %s\n最大导出行数: %d", ds.Name, req.DatasourceID, defaultDBName(req.Database), truncateSQLPreview(req.SQL), maxExportRows))

	// 注意：导出不复用普通查询的缓存。
	// 普通查询使用 datasource.default_limit 限制结果集，导出使用 datasource.max_export_rows，
	// 两者限制不同。缓存 key 包含 limit，虽已隔离，但导出结果不应污染查询缓存，
	// 且导出本身无需缓存（用户导出通常是一次性操作）。
	// 因此导出始终使用 maxExportRows 重新执行查询，保证系统设置动态生效。
	queryTimeout := h.configService.GetInt("datasource.query_timeout")
	if queryTimeout <= 0 {
		queryTimeout = 60
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Duration(queryTimeout)*time.Second)
	defer cancel()

	drv, err := h.manager.GetDriver(ctx, ds)
	if err != nil {
		Fail(c, CodeDatasourceNotFound, "连接数据源失败，请检查数据源配置")
		return
	}

	// 应用导出行数限制到SQL层面
	querySQL := driver.ApplyLimitToSQL(req.SQL, maxExportRows, ds.Type)
	result, err := drv.QueryWithDB(ctx, querySQL, req.Database)
	if err != nil {
		Fail(c, CodeQueryError, fmt.Sprintf("查询执行失败: %v", err))
		return
	}

	if result == nil {
		Fail(c, CodeQueryError, "查询返回空结果，请检查SQL语句或数据源连接")
		return
	}

	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=query_result.csv")
	c.Header("Transfer-Encoding", "chunked")

	// 写入 BOM 头
	_, _ = c.Writer.Write([]byte{0xEF, 0xBB, 0xBF})
	c.Writer.Flush()

	writer := csv.NewWriter(c.Writer)
	_ = writer.Write(result.Columns)
	writer.Flush()
	c.Writer.Flush()

	// 分批写入数据行，每 1000 行刷新一次，避免大内存分配
	const batchSize = 1000
	for i, row := range result.Rows {
		record := make([]string, len(row))
		for j, v := range row {
			if v == nil {
				record[j] = ""
			} else {
				record[j] = fmt.Sprintf("%v", v)
			}
		}
		_ = writer.Write(record)
		if (i+1)%batchSize == 0 {
			writer.Flush()
			c.Writer.Flush()
		}
	}
	writer.Flush()
	c.Writer.Flush()
}

func (h *QueryHandler) GetHistory(c *gin.Context) {
	// 按当前领域隔离：所有角色（含系统管理员）只查询当前领域的查询历史
	queryDomainID := currentDomainID(c)

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	var datasourceID int64
	if dsID := c.Query("datasource_id"); dsID != "" {
		if parsed, err := strconv.ParseInt(dsID, 10, 64); err != nil {
			slog.Warn("invalid datasource_id parameter", "value", dsID, "error", err)
		} else {
			datasourceID = parsed
		}
	}
	var executedBy int64
	if uid := c.Query("executed_by"); uid != "" {
		if parsed, err := strconv.ParseInt(uid, 10, 64); err != nil {
			slog.Warn("invalid executed_by parameter", "value", uid, "error", err)
		} else {
			executedBy = parsed
		}
	}
	filterStatus := c.Query("status")
	startTime := c.Query("start_time")
	endTime := c.Query("end_time")
	search := c.Query("search")

	histories, total, err := h.dsService.GetQueryHistory(c.Request.Context(), queryDomainID, page, pageSize, datasourceID, filterStatus, startTime, endTime, executedBy, search)
	if err != nil {
		Fail(c, CodeQueryError, "获取查询历史失败")
		return
	}

	Success(c, gin.H{
		"items":     histories,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

// DeleteQueryHistory deletes a single query history record
func (h *QueryHandler) DeleteQueryHistory(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的历史记录ID")
		return
	}

	if err := h.dsService.DeleteQueryHistory(c.Request.Context(), id, currentDomainID(c)); err != nil {
		Fail(c, CodeQueryHistoryNotFound, "删除查询历史失败")
		return
	}

	// 审计日志：记录删除的查询历史 ID
	c.Set("audit_resource_id", strconv.FormatInt(id, 10))

	Success(c, nil)
}

// BatchDeleteQueryHistory batch deletes query history records
func (h *QueryHandler) BatchDeleteQueryHistory(c *gin.Context) {
	var req struct {
		IDs []int64 `json:"ids" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	if len(req.IDs) == 0 {
		BadRequest(c, "请选择要删除的记录")
		return
	}

	if err := h.dsService.BatchDeleteQueryHistory(c.Request.Context(), req.IDs, currentDomainID(c)); err != nil {
		Fail(c, CodeSavedSQLNotFound, "批量删除查询历史失败")
		return
	}

	// 审计日志：记录批量删除的查询历史 IDs（最多展示前 20 个，避免日志过长）
	idStrs := make([]string, 0, len(req.IDs))
	maxShow := 20
	for i, id := range req.IDs {
		if i >= maxShow {
			idStrs = append(idStrs, fmt.Sprintf("... 共 %d 条", len(req.IDs)))
			break
		}
		idStrs = append(idStrs, strconv.FormatInt(id, 10))
	}
	c.Set("audit_detail", fmt.Sprintf("删除数量: %d\nIDs: %s", len(req.IDs), strings.Join(idStrs, ", ")))

	Success(c, nil)
}

func (h *QueryHandler) SaveSQL(c *gin.Context) {
	var req struct {
		Name         string `json:"name" binding:"required"`
		DatasourceID int64  `json:"datasource_id" binding:"required"`
		Database     string `json:"database"`
		SQLText      string `json:"sql_text" binding:"required"`
		Description  string `json:"description"`
		IsPublic     *bool  `json:"is_public"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	userID, _ := c.Get("user_id")
	domainID, _ := c.Get("current_domain_id")
	isPublic := false
	if req.IsPublic != nil {
		isPublic = *req.IsPublic
	}

	var saveUID int64
	if v, ok := userID.(int64); ok {
		saveUID = v
	}
	var saveDomainID int64
	if v, ok := domainID.(int64); ok {
		saveDomainID = v
	}

	// 已保存 SQL 只能关联当前领域数据源，跨领域数据源需要显式只读授权
	if !h.datasourceReferenceAllowed(c, req.DatasourceID, saveDomainID) {
		NotFound(c, "数据源不存在")
		return
	}

	saved := &model.SavedSQL{
		Name: req.Name, DatasourceID: req.DatasourceID,
		Database: req.Database,
		SQLText:  req.SQLText, Description: req.Description,
		CreatedBy: int64Ptr(saveUID), UpdatedBy: int64Ptr(saveUID),
		DomainID: saveDomainID, IsPublic: isPublic,
	}

	if err := h.dsService.CreateSavedSQL(c.Request.Context(), saved); err != nil {
		Fail(c, CodeQueryError, "保存SQL失败")
		return
	}

	// 审计日志：记录保存的 SQL 名称、数据源 ID、数据库和 SQL 预览
	c.Set("audit_resource_id", strconv.FormatInt(saved.ID, 10))
	c.Set("audit_resource_name", req.Name)
	c.Set("audit_detail", fmt.Sprintf("名称: %s\n数据源ID: %d\n数据库: %s\nSQL预览: %s", req.Name, req.DatasourceID, defaultDBName(req.Database), truncateSQLPreview(req.SQLText)))

	Created(c, gin.H{"id": saved.ID})
}

func (h *QueryHandler) ListSavedSQL(c *gin.Context) {
	// 按当前领域隔离：所有角色（含系统管理员）只查询当前领域的已保存 SQL
	queryDomainID := currentDomainID(c)

	userID, _ := c.Get("user_id")
	var listUID int64
	if v, ok := userID.(int64); ok {
		listUID = v
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	search := c.Query("search")
	savedList, total, err := h.dsService.GetSavedSQL(c.Request.Context(), queryDomainID, listUID, page, pageSize, search)
	if err != nil {
		Fail(c, CodeQueryError, "获取已保存SQL列表失败")
		return
	}

	Success(c, gin.H{
		"items":     savedList,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func (h *QueryHandler) UpdateSavedSQL(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的SQL记录ID")
		return
	}

	var req struct {
		Name         string `json:"name" binding:"required"`
		DatasourceID int64  `json:"datasource_id" binding:"required"`
		Database     string `json:"database"`
		SQLText      string `json:"sql_text" binding:"required"`
		Description  string `json:"description"`
		IsPublic     *bool  `json:"is_public"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	userID, _ := c.Get("user_id")
	isPublic := false
	if req.IsPublic != nil {
		isPublic = *req.IsPublic
	}

	var updateUID int64
	if v, ok := userID.(int64); ok {
		updateUID = v
	}

	// 已保存 SQL 只能关联当前领域数据源，跨领域数据源需要显式只读授权
	if !h.datasourceReferenceAllowed(c, req.DatasourceID, currentDomainID(c)) {
		NotFound(c, "数据源不存在")
		return
	}

	saved := &model.SavedSQL{
		Name:         req.Name,
		DatasourceID: req.DatasourceID,
		Database:     req.Database,
		SQLText:      req.SQLText,
		Description:  req.Description,
		UpdatedBy:    int64Ptr(updateUID),
		IsPublic:     isPublic,
	}

	if err := h.dsService.UpdateSavedSQL(c.Request.Context(), id, saved, currentDomainID(c)); err != nil {
		Fail(c, CodeSavedSQLNotFound, "更新SQL记录失败")
		return
	}

	// 审计日志：记录更新的 SQL 记录 ID、名称、数据源 ID 和数据库
	c.Set("audit_resource_id", strconv.FormatInt(id, 10))
	c.Set("audit_resource_name", req.Name)
	c.Set("audit_detail", fmt.Sprintf("名称: %s\n数据源ID: %d\n数据库: %s\nSQL预览: %s", req.Name, req.DatasourceID, defaultDBName(req.Database), truncateSQLPreview(req.SQLText)))

	Success(c, nil)
}

func (h *QueryHandler) DeleteSavedSQL(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的SQL记录ID")
		return
	}

	if err := h.dsService.DeleteSavedSQL(c.Request.Context(), id, currentDomainID(c)); err != nil {
		Fail(c, CodeQueryError, "删除SQL记录失败")
		return
	}

	// 审计日志：记录删除的 SQL 记录 ID
	c.Set("audit_resource_id", strconv.FormatInt(id, 10))

	Success(c, nil)
}

// queryInCurrentDomain 校验查询所用数据源是否属于当前领域，或已对当前用户开放跨领域只读访问。
func (h *QueryHandler) queryInCurrentDomain(c *gin.Context, q *RunningQuery) bool {
	domainID := currentDomainID(c)
	if domainID <= 0 {
		return true
	}
	ds, err := h.dsService.GetByID(c.Request.Context(), q.DatasourceID)
	if err != nil {
		return false
	}
	if ds.DomainID == domainID {
		return true
	}
	// 跨领域：查询结果跟随数据源的跨领域只读授权，避免执行成功后取不到结果
	return h.crossDomainDatasourceAllowed(c, q.DatasourceID)
}

// datasourceReferenceAllowed 校验当前用户能否引用指定数据源（如保存 SQL）。
// 数据源属于当前领域时直接通过；跨领域时需要用户持有显式只读授权。
func (h *QueryHandler) datasourceReferenceAllowed(c *gin.Context, dsID, domainID int64) bool {
	ds, err := h.dsService.GetByID(c.Request.Context(), dsID)
	if err != nil {
		return false
	}
	if domainID <= 0 || ds.DomainID == domainID {
		return true
	}
	return h.crossDomainDatasourceAllowed(c, dsID)
}

// crossDomainDatasourceAllowed 判定跨领域数据源是否对当前用户开放（显式授权或系统管理员）。
func (h *QueryHandler) crossDomainDatasourceAllowed(c *gin.Context, dsID int64) bool {
	if h.instancePermSvc == nil {
		return false
	}
	userID, _ := c.Get("user_id")
	uid, _ := userID.(int64)
	if uid <= 0 {
		return false
	}
	allowed, _, permErr := h.instancePermSvc.CheckDatasourceAccess(c.Request.Context(), uid, currentDomainID(c), dsID, "query")
	if permErr != nil {
		slog.Warn("failed to check cross-domain datasource access", "module", "query", "datasource_id", dsID, "user_id", uid, "error", permErr)
		return false
	}
	return allowed
}

func (h *QueryHandler) GetResult(c *gin.Context) {
	queryID := c.Param("query_id")
	if queryID == "" {
		BadRequest(c, "query_id不能为空")
		return
	}

	q, ok := h.registry.Get(queryID)
	if !ok {
		NotFound(c, "查询不存在或已过期")
		return
	}
	// 按当前领域隔离：不能查看其他领域数据源的查询结果
	if !h.queryInCurrentDomain(c, q) {
		NotFound(c, "查询不存在或已过期")
		return
	}

	resp := gin.H{
		"query_id": q.QueryID,
		"status":   string(q.Status),
	}

	switch q.Status {
	case QueryStatusCompleted:
		if q.Result != nil {
			resp["columns"] = q.Result.Columns
			resp["rows"] = q.Result.Rows
			resp["row_count"] = q.Result.RowCount
		} else {
			resp["columns"] = []string{}
			resp["rows"] = [][]interface{}{}
			resp["row_count"] = 0
		}
		resp["execution_time"] = q.ExecutionTime
		resp["from_cache"] = q.FromCache
	case QueryStatusFailed:
		resp["error"] = q.Error
		resp["execution_time"] = q.ExecutionTime
	case QueryStatusCancelled:
		resp["error"] = q.Error
		resp["execution_time"] = q.ExecutionTime
	}

	Success(c, resp)
}

// StreamResult SSE 推送查询结果，替代轮询
func (h *QueryHandler) StreamResult(c *gin.Context) {
	queryID := c.Param("query_id")
	if queryID == "" {
		BadRequest(c, "query_id不能为空")
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")

	// 先检查查询是否已经完成
	q, ok := h.registry.Get(queryID)
	if !ok || !h.queryInCurrentDomain(c, q) {
		c.SSEvent("error", gin.H{"query_id": queryID, "error": "查询不存在或已过期"})
		c.Writer.Flush()
		return
	}

	// 如果查询已经终态，直接推送结果
	if q.Status == QueryStatusCompleted || q.Status == QueryStatusFailed || q.Status == QueryStatusCancelled {
		h.sendSSEEvent(c, q)
		c.Writer.Flush()
		return
	}

	// 注册观察者等待状态变更
	ctx := c.Request.Context()
	eventCh := make(chan *RunningQuery, 10)

	observer := &sseQueryObserver{queryID: queryID, ch: eventCh}
	h.registry.RegisterObserver(observer)
	defer h.registry.UnregisterObserver(observer)

	for {
		select {
		case <-ctx.Done():
			return
		case q := <-eventCh:
			h.sendSSEEvent(c, q)
			c.Writer.Flush()
			// 终态后关闭连接
			if q.Status == QueryStatusCompleted || q.Status == QueryStatusFailed || q.Status == QueryStatusCancelled {
				return
			}
		}
	}
}

// sendSSEEvent 发送 SSE 事件
func (h *QueryHandler) sendSSEEvent(c *gin.Context, q *RunningQuery) {
	data := gin.H{
		"query_id": q.QueryID,
		"status":   string(q.Status),
	}

	switch q.Status {
	case QueryStatusCompleted:
		if q.Result != nil {
			data["columns"] = q.Result.Columns
			data["rows"] = q.Result.Rows
			data["row_count"] = q.Result.RowCount
		} else {
			data["columns"] = []string{}
			data["rows"] = [][]interface{}{}
			data["row_count"] = 0
		}
		data["execution_time"] = q.ExecutionTime
		data["from_cache"] = q.FromCache
	case QueryStatusFailed:
		data["error"] = q.Error
		data["execution_time"] = q.ExecutionTime
	case QueryStatusCancelled:
		data["error"] = q.Error
		data["execution_time"] = q.ExecutionTime
	}

	c.SSEvent("query_update", data)
}

// sseQueryObserver 实现 QueryObserver 接口，通过 channel 传递事件
type sseQueryObserver struct {
	queryID string
	ch      chan *RunningQuery
}

func (o *sseQueryObserver) OnQueryUpdate(queryID string, query *RunningQuery) {
	if queryID == o.queryID {
		select {
		case o.ch <- query:
		default:
			// channel 满则丢弃（SSE 客户端可能已断开）
		}
	}
}

func (h *QueryHandler) Cancel(c *gin.Context) {
	queryID := c.Param("query_id")
	if queryID == "" {
		BadRequest(c, "query_id不能为空")
		return
	}

	q, ok := h.registry.Get(queryID)
	if !ok {
		Fail(c, CodeQueryError, "查询不存在或已过期")
		return
	}
	// 按当前领域隔离：不能取消其他领域数据源的查询
	if !h.queryInCurrentDomain(c, q) {
		Fail(c, CodeQueryError, "查询不存在或已过期")
		return
	}
	cancelled := h.registry.Cancel(queryID)
	if !cancelled {
		if q.Status == QueryStatusCompleted {
			Fail(c, CodeQueryError, "查询已完成，无法取消")
			return
		}
		if q.Status == QueryStatusFailed {
			Fail(c, CodeQueryError, "查询已失败，无需取消")
			return
		}
		if q.Status == QueryStatusCancelled {
			Fail(c, CodeQueryError, "查询已取消")
			return
		}
		Fail(c, CodeQueryError, "取消查询失败")
		return
	}

	slog.Info("query cancel signal sent", "query_id", queryID)

	// 审计日志：记录取消的查询 ID
	c.Set("audit_detail", fmt.Sprintf("查询ID: %s", queryID))

	Success(c, nil)
}

// GetPoolStats 获取数据源连接池统计信息
func (h *QueryHandler) GetPoolStats(c *gin.Context) {
	dsID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	ds, err := h.dsService.GetByID(c.Request.Context(), dsID)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}

	drv, err := h.manager.GetDriver(c.Request.Context(), ds)
	if err != nil {
		slog.Error("failed to get datasource driver for pool stats", "datasource_id", dsID, "error", err)
		Fail(c, CodeDatasourceConnectFailed, "连接数据源失败，无法获取连接池信息")
		return
	}

	poolUpdater, ok := drv.(driver.PoolConfigUpdater)
	if !ok {
		Success(c, gin.H{
			"datasource_id": dsID,
			"has_pool":      false,
			"message":       "该数据源类型不支持连接池统计",
		})
		return
	}

	openCount, idleCount, inUse, maxOpen := poolUpdater.GetPoolStats()
	poolCfg := poolUpdater.GetPoolConfig()

	// max_idle: database/sql 驱动 MaxIdleConns=MaxOpen（最大化复用），
	// Hive/Kyuubi/Spark 自定义池 MinIdle 为常驻连接数
	maxIdle := poolCfg.MaxOpen // database/sql 默认
	if poolCfg.MinIdle > 0 && poolCfg.MinIdle < poolCfg.MaxOpen {
		maxIdle = poolCfg.MinIdle // Hive/Kyuubi/Spark 自定义池
	}

	Success(c, gin.H{
		"datasource_id": dsID,
		"has_pool":      true,
		"pool_stats": gin.H{
			"open_count": openCount,
			"idle_count": idleCount,
			"in_use":     inUse,
			"max_open":   maxOpen,
		},
		"pool_config": gin.H{
			"max_open":     poolCfg.MaxOpen,
			"max_idle":     maxIdle,
			"max_lifetime": int(poolCfg.MaxLifetime.Seconds()),
		},
	})
}

// ClearCache 清除指定数据源的查询缓存和元数据缓存
func (h *QueryHandler) ClearCache(c *gin.Context) {
	dsID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	ds, err := h.dsService.GetByID(c.Request.Context(), dsID)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}

	if h.cacheService == nil {
		Success(c, gin.H{"datasource_id": dsID, "message": "缓存服务未启用"})
		return
	}

	// 清除查询结果缓存
	if err := h.cacheService.Invalidate(c.Request.Context(), dsID); err != nil {
		slog.Error("failed to invalidate query cache", "datasource_id", dsID, "datasource_name", ds.Name, "error", err)
		Fail(c, CodeQueryError, "清除查询缓存失败")
		return
	}

	// 清除元数据缓存
	if err := h.cacheService.InvalidateMetadata(c.Request.Context(), dsID); err != nil {
		slog.Error("failed to invalidate metadata cache", "datasource_id", dsID, "datasource_name", ds.Name, "error", err)
		Fail(c, CodeQueryError, "清除元数据缓存失败")
		return
	}

	slog.Info("cache cleared for datasource", "datasource_id", dsID, "datasource_name", ds.Name)

	// 审计日志：记录清理缓存的数据源 ID 和名称
	c.Set("audit_resource_id", strconv.FormatInt(dsID, 10))
	c.Set("audit_resource_name", ds.Name)
	c.Set("audit_detail", fmt.Sprintf("数据源: %s (ID: %d)", ds.Name, dsID))

	Success(c, gin.H{"datasource_id": dsID, "message": "缓存已清除"})
}

// isPoolBusyError 判断错误是否为连接池暂时繁忙（非连接断开）
func isPoolBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "pool fully occupied")
}

func (h *QueryHandler) isSelectOnly(sql string, allowWriteSQL bool, dsType string) bool {
	if allowWriteSQL {
		return true
	}
	// Redis 数据源：检查命令是否为只读命令
	if dsType == "redis" {
		return isRedisReadOnlyCommand(sql)
	}
	trimmed := strings.ToUpper(strings.TrimSpace(sql))
	trimmed = joinSpaces(trimmed)
	return strings.HasPrefix(trimmed, "SELECT ") || strings.HasPrefix(trimmed, "WITH ") || strings.HasPrefix(trimmed, "EXPLAIN ") || strings.HasPrefix(trimmed, "SHOW ") || strings.HasPrefix(trimmed, "DESCRIBE ") || strings.HasPrefix(trimmed, "DESC ") || trimmed == "SELECT" || trimmed == "DESC" || trimmed == "SHOW" || strings.HasPrefix(trimmed, "PRAGMA")
}

// isRedisReadOnlyCommand 判断 Redis 命令是否为只读命令。
// 仅允许 GET、KEYS、SCAN、TTL 等只读操作，禁止 SET、DEL、INCR 等写操作。
func isRedisReadOnlyCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	// 提取命令名（第一个空格前的部分，转大写）
	cmdName := trimmed
	if idx := strings.IndexAny(trimmed, " \t\n\r"); idx > 0 {
		cmdName = trimmed[:idx]
	}
	cmdName = strings.ToUpper(cmdName)
	return driver.IsRedisReadOnlyCommand(cmdName)
}

func joinSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return b.String()
}

// truncateSQLPreview 将 SQL 截断为预览字符串，避免审计日志或调试日志中记录完整 SQL（可能很长）。
// 截断时按 rune 处理，避免破坏多字节字符；超长时追加 "..." 表示已截断。
func truncateSQLPreview(sql string) string {
	const maxPreviewRunes = 200
	r := []rune(strings.TrimSpace(sql))
	if len(r) <= maxPreviewRunes {
		return string(r)
	}
	return string(r[:maxPreviewRunes]) + "..."
}

// defaultDBName 返回请求中指定的数据库，未指定时返回 "(默认)" 便于审计日志可读。
func defaultDBName(db string) string {
	if db == "" {
		return "(默认)"
	}
	return db
}

// crossDomainAuditPrefix 返回跨领域访问的审计前缀，由数据源权限中间件打标。
func crossDomainAuditPrefix(c *gin.Context) string {
	if v, ok := c.Get("cross_domain_access"); ok {
		if crossDomain, ok := v.(bool); ok && crossDomain {
			return "[跨领域访问] "
		}
	}
	return ""
}
