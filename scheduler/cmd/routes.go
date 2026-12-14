package main

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lynnyq/bdopsflow/scheduler/internal/handler"
	"github.com/lynnyq/bdopsflow/scheduler/internal/metrics"
	"github.com/lynnyq/bdopsflow/scheduler/internal/middleware"
	sysconfig "github.com/lynnyq/bdopsflow/scheduler/internal/system_config"
	"github.com/lynnyq/bdopsflow/scheduler/web"
)

func setupRoutes(router *gin.Engine, app *App) {
	// 注册 Prometheus 指标收集中间件
	router.Use(middleware.MetricsCollector())

	router.GET("/health", func(c *gin.Context) {
		result := app.schedulerService.HealthCheck(c.Request.Context())
		healthData := map[string]interface{}{
			"status":    result.Status,
			"timestamp": result.Timestamp,
			"node_id":   app.nodeID,
			"is_leader": app.leaderElection.IsLeader(),
		}
		if result.Components != nil {
			healthData["components"] = result.Components
		}
		if result.Status == "healthy" {
			c.JSON(http.StatusOK, healthData)
		} else {
			c.JSON(http.StatusServiceUnavailable, healthData)
		}
	})

	// Prometheus metrics 端点，无需认证，使用自定义 Registry（不含 Go runtime 指标）
	router.GET("/metrics", gin.WrapH(metrics.Handler().(http.Handler)))

	authHandler := handler.NewAuthHandler(app.authService, app.permissionService, app.instancePermSvc, app.rsaUtil, app.cfg.SSOEnabled, app.cfg.SSOUrl, app.ssoRsaUtil, app.cfg.SSOTimeout)
	userAdminHandler := handler.NewUserAdminHandler(app.userAdminService)
	router.POST("/api/auth/login", middleware.AuditMiddleware(app.auditLogService), authHandler.Login)
	router.POST("/api/auth/sso-login", middleware.AuditMiddleware(app.auditLogService), authHandler.SSOLogin)
	if app.cfg.AllowRegister {
		router.POST("/api/auth/register", middleware.AuditMiddleware(app.auditLogService), authHandler.Register)
	}
	router.GET("/api/auth/public-key", authHandler.GetPublicKey)
	router.POST("/api/auth/refresh", authHandler.RefreshToken)

	wecomHandler := handler.NewWeComHandler(app.sysConfigService)
	router.POST("/api/wecom/task/:wx_group_id", wecomHandler.SendWeComMessage)
	router.POST("/api/wecom/app-message", wecomHandler.SendAppMsg)
	router.POST("/api/wecom/robot/image", wecomHandler.SendRobotImageMsg)
	router.POST("/api/wecom/robot/text", wecomHandler.SendRobotTextPeopleMsg)
	router.POST("/api/wecom/robot/markdown", wecomHandler.SendRobotMarkdownMsg)
	router.POST("/api/wecom/chat/markdown", wecomHandler.SendChatMarkdownMsg)
	router.POST("/api/wecom/chat/create", wecomHandler.CreateChatGroup)
	router.GET("/api/wecom/chat/:chat_id", wecomHandler.GetChatGroupInfo)
	router.PUT("/api/wecom/chat/update", wecomHandler.UpdateChatGroup)

	protected := router.Group("/api")
	protected.Use(middleware.JWTAuthMiddlewareWithAPIToken(app.apiTokenService))
	protected.Use(middleware.InjectUserRole(app.permissionService, app.permissionService))
	protected.Use(middleware.AuditMiddleware(app.auditLogService))
	{
		protected.GET("/auth/current", authHandler.GetCurrentUser)
		protected.PUT("/auth/profile", userAdminHandler.UpdateCurrentUser)
		protected.POST("/auth/change-password", userAdminHandler.ChangePassword)
		protected.POST("/auth/switch-domain", authHandler.SwitchDomain)
		protected.POST("/auth/set-default-domain", authHandler.SetDefaultDomain)

		apiTokenHandler := handler.NewAPITokenHandler(app.apiTokenService, app.auditLogService)
		protected.POST("/auth/api-token", apiTokenHandler.Generate)
		protected.GET("/auth/api-token", apiTokenHandler.GetInfo)
		protected.GET("/auth/api-token/reveal", apiTokenHandler.Reveal)
		protected.DELETE("/auth/api-token", apiTokenHandler.Revoke)

		taskHandler := handler.NewTaskHandler(app.schedulerService)
		tasks := protected.Group("/tasks")
		{
			tasks.GET("", taskHandler.List)
			tasks.POST("", middleware.RequirePermission(app.permissionService, "task", "create"), taskHandler.Create)
			tasks.GET("/:id", taskHandler.Get)
			tasks.PUT("/:id", middleware.RequirePermission(app.permissionService, "task", "update"), taskHandler.Update)
			tasks.DELETE("/:id", middleware.RequirePermission(app.permissionService, "task", "delete"), taskHandler.Delete)
			tasks.POST("/:id/trigger", middleware.RequirePermission(app.permissionService, "task", "trigger"), taskHandler.Trigger)
			tasks.GET("/:id/executions", taskHandler.Executions)
			tasks.GET("/executions/:execution_id/logs", taskHandler.ExecutionLogs)
			tasks.POST("/executions/:execution_id/cancel", middleware.RequirePermission(app.permissionService, "task", "trigger"), taskHandler.CancelExecution)
		}

		executorHandler := handler.NewExecutorHandler(app.schedulerService)
		executorDomainHandler := handler.NewExecutorDomainHandler(app.executorDomainService, app.permissionService, app.userAdminService)
		executors := protected.Group("/executors")
		{
			executors.GET("", executorDomainHandler.GetExecutorsWithDomains)
			executors.GET("/:name", executorHandler.Get)
			executors.GET("/:name/domains", middleware.RequireSystemAdmin(app.permissionService), executorDomainHandler.GetExecutorDomains)
			executors.POST("/:name/domains", middleware.RequireSystemAdmin(app.permissionService), executorDomainHandler.AssignDomains)
			executors.DELETE("/:name/domains/:domain_id", middleware.RequireSystemAdmin(app.permissionService), executorDomainHandler.RemoveDomain)
			executors.GET("/:name/tasks", middleware.RequirePermission(app.permissionService, "executor", "read"), executorDomainHandler.GetAssignedTasks)
			executors.GET("/:name/can-delete", executorDomainHandler.CanDeleteExecutor)
			executors.POST("/:name/online", middleware.RequirePermission(app.permissionService, "executor", "online"), executorHandler.Online)
			executors.POST("/:name/offline", middleware.RequirePermission(app.permissionService, "executor", "offline"), executorHandler.Offline)
			executors.PUT("/:name/capacity", middleware.RequirePermission(app.permissionService, "executor", "manage"), executorHandler.UpdateCapacity)
			executors.DELETE("/:name", middleware.RequirePermission(app.permissionService, "executor", "delete"), executorHandler.Delete)
		}

		logHandler := handler.NewLogHandler(app.schedulerService)
		logs := protected.Group("/logs")
		{
			logs.GET("", logHandler.List)
			logs.GET("/stats", logHandler.GetStats)
			logs.DELETE("/:id", middleware.RequirePermission(app.permissionService, "log", "delete"), logHandler.Delete)
			logs.POST("/batch-delete", middleware.RequirePermission(app.permissionService, "log", "delete"), logHandler.BatchDelete)
		}

		protected.GET("/logs/stream", taskHandler.StreamLogs)

		dashboardHandler := handler.NewDashboardHandler(app.schedulerService)
		dashboard := protected.Group("/dashboard")
		{
			dashboard.GET("/stats", dashboardHandler.GetStats)
			dashboard.GET("/trends", dashboardHandler.GetTrends)
			dashboard.GET("/scheduler/status", dashboardHandler.GetSchedulerStatus)
			dashboard.POST("/scheduler/pause", middleware.RequireSystemAdmin(app.permissionService), dashboardHandler.PauseScheduler)
			dashboard.POST("/scheduler/resume", middleware.RequireSystemAdmin(app.permissionService), dashboardHandler.ResumeScheduler)
			dashboard.GET("/health", dashboardHandler.HealthCheck)
		}

		admin := protected.Group("/admin")
		{
			permissionHandler := handler.NewPermissionHandler(app.permissionService)
			admin.GET("/permissions", middleware.RequirePermission(app.permissionService, "permission", "read"), permissionHandler.GetAllPermissions)

			admin.GET("/users", middleware.RequirePermission(app.permissionService, "user", "read"), userAdminHandler.ListUsers)
			admin.GET("/users/by-domain", middleware.RequirePermission(app.permissionService, "user", "read"), userAdminHandler.ListUsersByDomain)
			admin.GET("/users/:id", middleware.RequirePermission(app.permissionService, "user", "read"), userAdminHandler.GetUser)
			admin.POST("/users", middleware.RequirePermission(app.permissionService, "user", "manage"), userAdminHandler.CreateUser)
			admin.PUT("/users/:id", middleware.RequirePermission(app.permissionService, "user", "update"), userAdminHandler.UpdateUser)
			admin.DELETE("/users/:id", middleware.RequirePermission(app.permissionService, "user", "manage"), userAdminHandler.DeleteUser)
			admin.POST("/users/:id/roles", middleware.RequirePermission(app.permissionService, "user", "manage"), userAdminHandler.AssignUserRoles)
			admin.GET("/users/:id/roles", middleware.RequirePermission(app.permissionService, "user", "read"), userAdminHandler.GetUserRoles)
			admin.POST("/users/:id/domains", middleware.RequirePermission(app.permissionService, "user", "manage"), userAdminHandler.AssignUserDomains)
			admin.POST("/users/:id/reset-password", middleware.RequirePermission(app.permissionService, "user", "update"), userAdminHandler.ResetUserPassword)

			roleAdminHandler := handler.NewRoleAdminHandler(app.roleAdminService)
			admin.GET("/roles", middleware.RequirePermission(app.permissionService, "role", "read"), roleAdminHandler.ListRoles)
			admin.GET("/roles/:id", middleware.RequirePermission(app.permissionService, "role", "read"), roleAdminHandler.GetRole)
			admin.POST("/roles", middleware.RequirePermission(app.permissionService, "role", "manage"), roleAdminHandler.CreateRole)
			admin.PUT("/roles/:id", middleware.RequirePermission(app.permissionService, "role", "manage"), roleAdminHandler.UpdateRole)
			admin.DELETE("/roles/:id", middleware.RequirePermission(app.permissionService, "role", "manage"), roleAdminHandler.DeleteRole)
			admin.GET("/roles/:id/permissions", middleware.RequirePermission(app.permissionService, "role", "read"), roleAdminHandler.GetRolePermissions)
			admin.POST("/roles/:id/permissions", middleware.RequirePermission(app.permissionService, "role", "manage"), roleAdminHandler.AssignPermissions)

			domainAdminHandler := handler.NewDomainAdminHandler(app.domainAdminService)
			admin.GET("/domains", middleware.RequirePermission(app.permissionService, "domain", "read"), domainAdminHandler.ListDomains)
			admin.GET("/domains/:id", middleware.RequirePermission(app.permissionService, "domain", "read"), domainAdminHandler.GetDomain)
			admin.POST("/domains", middleware.RequireSystemAdmin(app.permissionService), domainAdminHandler.CreateDomain)
			admin.PUT("/domains/:id", middleware.RequirePermission(app.permissionService, "domain", "update"), domainAdminHandler.UpdateDomain)
			admin.DELETE("/domains/:id", middleware.RequireSystemAdmin(app.permissionService), domainAdminHandler.DeleteDomain)

			systemConfigHandler := handler.NewSystemConfigHandler(app.sysConfigService)
			admin.GET("/system-config", middleware.RequireSystemAdmin(app.permissionService), systemConfigHandler.List)
			admin.PUT("/system-config/:key", middleware.RequireSystemAdmin(app.permissionService), systemConfigHandler.Update)
			admin.POST("/system-config/reload", middleware.RequireSystemAdmin(app.permissionService), systemConfigHandler.Reload)

			auditLogHandler := handler.NewAuditLogHandler(app.auditLogService, app.sysConfigService)
			admin.GET("/audit-logs", middleware.RequireSystemAdmin(app.permissionService), auditLogHandler.List)
			admin.GET("/audit-logs/stats", middleware.RequireSystemAdmin(app.permissionService), auditLogHandler.GetStats)
			admin.POST("/audit-logs/clean", middleware.RequireSystemAdmin(app.permissionService), auditLogHandler.CleanExpired)
			admin.GET("/audit-logs/retention", middleware.RequireSystemAdmin(app.permissionService), auditLogHandler.GetRetentionDays)
			admin.PUT("/audit-logs/retention", middleware.RequireSystemAdmin(app.permissionService), auditLogHandler.UpdateRetentionDays)

			// 任务日志清理（system_admin）
			logHandler := handler.NewLogHandler(app.schedulerService)
			admin.POST("/logs/clean-executions", middleware.RequireSystemAdmin(app.permissionService), logHandler.CleanExecutions)
			admin.POST("/logs/clean-task-logs", middleware.RequireSystemAdmin(app.permissionService), logHandler.CleanTaskLogs)
		}

		webhookHandler := handler.NewWebhookHandler(app.webhookSvc)
		webhooks := protected.Group("/webhooks")
		{
			webhooks.GET("", middleware.RequirePermission(app.permissionService, "webhook", "read"), webhookHandler.List)
			webhooks.POST("", middleware.RequirePermission(app.permissionService, "webhook", "create"), webhookHandler.Create)
			webhooks.PUT("/:id", middleware.RequirePermission(app.permissionService, "webhook", "update"), webhookHandler.Update)
			webhooks.DELETE("/:id", middleware.RequirePermission(app.permissionService, "webhook", "delete"), webhookHandler.Delete)
			webhooks.POST("/:id/test", middleware.RequirePermission(app.permissionService, "webhook", "create"), webhookHandler.Test)
		}

		// Grafana 图表嵌入
		grafanaHandler := handler.NewGrafanaDashboardHandler(app.grafanaSvc)
		// 公共查询（所有登录用户可访问，用于 Dashboard 嵌入）
		protected.GET("/grafana-dashboards", grafanaHandler.ListEnabled)
		// 管理接口（仅系统管理员）
		grafanaAdmin := protected.Group("/admin/grafana-dashboards")
		{
			grafanaAdmin.GET("", middleware.RequireSystemAdmin(app.permissionService), grafanaHandler.ListAll)
			grafanaAdmin.POST("", middleware.RequireSystemAdmin(app.permissionService), grafanaHandler.Create)
			// 静态路由 reorder 优先于 :id 注册，避免冲突
			grafanaAdmin.PUT("/reorder", middleware.RequireSystemAdmin(app.permissionService), grafanaHandler.Reorder)
			grafanaAdmin.GET("/:id", middleware.RequireSystemAdmin(app.permissionService), grafanaHandler.GetByID)
			grafanaAdmin.PUT("/:id", middleware.RequireSystemAdmin(app.permissionService), grafanaHandler.Update)
			grafanaAdmin.DELETE("/:id", middleware.RequireSystemAdmin(app.permissionService), grafanaHandler.Delete)
		}

		// 导航快捷链接
		navHandler := handler.NewNavigationLinkHandler(app.navSvc)
		// 公共查询（所有登录用户可访问，用于 Dashboard 首页）
		protected.GET("/navigation-links", navHandler.ListEnabled)
		// 管理接口（仅系统管理员）
		navAdmin := protected.Group("/admin/navigation-links")
		{
			navAdmin.GET("", middleware.RequireSystemAdmin(app.permissionService), navHandler.ListAll)
			navAdmin.POST("", middleware.RequireSystemAdmin(app.permissionService), navHandler.Create)
			navAdmin.PUT("/reorder", middleware.RequireSystemAdmin(app.permissionService), navHandler.Reorder)
			navAdmin.GET("/:id", middleware.RequireSystemAdmin(app.permissionService), navHandler.GetByID)
			navAdmin.PUT("/:id", middleware.RequireSystemAdmin(app.permissionService), navHandler.Update)
			navAdmin.DELETE("/:id", middleware.RequireSystemAdmin(app.permissionService), navHandler.Delete)
			navAdmin.POST("/:id/refresh-icon", middleware.RequireSystemAdmin(app.permissionService), navHandler.RefreshIcon)
		}

		dsHandler := handler.NewDatasourceHandler(app.dsService, app.dsManager, app.instancePermSvc, app.permissionService, app.domainAdminService, app.userAdminService)
		queryHandler := handler.NewQueryHandler(app.dsService, app.dsManager, app.sysConfigService, app.dsCacheService, app.dsConcurrentService, app.instancePermSvc, app.redisClient, app.nodeID)

		datasources := protected.Group("/datasources")
		{
			// 列表权限在 Handler 内判定：当前领域有 datasource:read 时返回领域内数据源，
			// 另外合并显式授权的跨领域数据源，避免跨领域用户被领域权限直接拦截。
			datasources.GET("", dsHandler.List)
			datasources.GET("/types", dsHandler.SupportedTypes)
			datasources.POST("/test", middleware.RequirePermission(app.permissionService, "datasource", "create"), dsHandler.TestConnectionByParams)
			datasources.POST("", middleware.RequirePermission(app.permissionService, "datasource", "create"), dsHandler.Create)
			datasources.GET("/:id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "read"), dsHandler.Get)
			datasources.PUT("/:id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "update"), dsHandler.Update)
			datasources.DELETE("/:id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "delete"), dsHandler.Delete)
			datasources.POST("/:id/test", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "read"), dsHandler.TestConnection)
			datasources.POST("/:id/permissions", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "manage"), dsHandler.GrantPermission)
			datasources.PUT("/:id/permissions/:perm_id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "manage"), dsHandler.UpdatePermission)
			datasources.DELETE("/:id/permissions/:perm_id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "manage"), dsHandler.RevokePermission)
			datasources.GET("/:id/permissions", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "manage"), dsHandler.GetPermissions)
			datasources.GET("/:id/metadata", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "query"), queryHandler.GetMetadata)
		}

		query := protected.Group("/query")
		{
			query.GET("/pool-stats/:id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "query"), queryHandler.GetPoolStats)
			query.POST("/clear-cache/:id", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "query"), queryHandler.ClearCache)
			query.POST("/execute", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "query"), queryHandler.Execute)
			query.GET("/result/:query_id", queryHandler.GetResult)
			query.GET("/stream/:query_id", queryHandler.StreamResult)
			query.POST("/cancel/:query_id", queryHandler.Cancel)
			query.POST("/export", middleware.DatasourcePermissionMiddleware(app.instancePermSvc, "download"), queryHandler.ExportCSV)
			query.GET("/history", queryHandler.GetHistory)
			query.DELETE("/history/:id", queryHandler.DeleteQueryHistory)
			query.POST("/history/batch-delete", queryHandler.BatchDeleteQueryHistory)
			query.GET("/saved-sql", queryHandler.ListSavedSQL)
			query.POST("/saved-sql", queryHandler.SaveSQL)
			query.PUT("/saved-sql/:id", queryHandler.UpdateSavedSQL)
			query.DELETE("/saved-sql/:id", queryHandler.DeleteSavedSQL)
		}

		// 接口测试模块路由
		apiTestHandler := handler.NewApiTestHandler(app.apiTestSvc, app.httpExecutor, app.grpcExecutor, app.protoSvc, app.certSvc)
		protoFileHandler := handler.NewProtoFileHandler(app.protoSvc, app.grpcExecutor, app.certSvc)
		certHandler := handler.NewCertificateHandler(app.certSvc)

		interfaces := protected.Group("/interfaces")
		{
			interfaces.GET("", middleware.RequirePermission(app.permissionService, "api_test", "read"), apiTestHandler.List)
			interfaces.POST("", middleware.RequirePermission(app.permissionService, "api_test", "create"), apiTestHandler.Create)
			interfaces.GET("/results", middleware.RequirePermission(app.permissionService, "api_test", "read"), apiTestHandler.ListResults)
			interfaces.DELETE("/results/:id", middleware.RequirePermission(app.permissionService, "api_test", "delete"), apiTestHandler.DeleteResult)
			interfaces.POST("/execute", middleware.RequirePermission(app.permissionService, "api_test", "execute"), apiTestHandler.Execute)
			interfaces.POST("/generate-curl", middleware.RequirePermission(app.permissionService, "api_test", "execute"), apiTestHandler.GenerateCurl)
			interfaces.GET("/:id", middleware.RequirePermission(app.permissionService, "api_test", "read"), apiTestHandler.Get)
			interfaces.PUT("/:id", middleware.RequirePermission(app.permissionService, "api_test", "update"), apiTestHandler.Update)
			interfaces.DELETE("/:id", middleware.RequirePermission(app.permissionService, "api_test", "delete"), apiTestHandler.Delete)
			interfaces.POST("/:id/execute", middleware.RequirePermission(app.permissionService, "api_test", "execute"), apiTestHandler.ExecuteSaved)
			interfaces.GET("/:id/results", middleware.RequirePermission(app.permissionService, "api_test", "read"), apiTestHandler.GetResults)
		}

		protoFiles := protected.Group("/proto-files")
		{
			protoFiles.GET("", middleware.RequirePermission(app.permissionService, "api_test", "read"), protoFileHandler.List)
			protoFiles.POST("", middleware.RequirePermission(app.permissionService, "api_test", "create"), protoFileHandler.Create)
			protoFiles.GET("/:id", middleware.RequirePermission(app.permissionService, "api_test", "read"), protoFileHandler.Get)
			protoFiles.PUT("/:id", middleware.RequirePermission(app.permissionService, "api_test", "update"), protoFileHandler.Update)
			protoFiles.DELETE("/:id", middleware.RequirePermission(app.permissionService, "api_test", "delete"), protoFileHandler.Delete)
			protoFiles.POST("/parse", middleware.RequirePermission(app.permissionService, "api_test", "execute"), protoFileHandler.Parse)
			protoFiles.POST("/reflect", middleware.RequirePermission(app.permissionService, "api_test", "execute"), protoFileHandler.Reflect)
			protoFiles.POST("/template", middleware.RequirePermission(app.permissionService, "api_test", "execute"), protoFileHandler.Template)
			protoFiles.POST("/fields", middleware.RequirePermission(app.permissionService, "api_test", "execute"), protoFileHandler.Fields)
		}

		certificates := protected.Group("/certificates")
		{
			certificates.GET("", middleware.RequirePermission(app.permissionService, "api_test", "read"), certHandler.List)
			certificates.POST("", middleware.RequirePermission(app.permissionService, "api_test", "create"), certHandler.Create)
			certificates.GET("/:id", middleware.RequirePermission(app.permissionService, "api_test", "read"), certHandler.Get)
			certificates.PUT("/:id", middleware.RequirePermission(app.permissionService, "api_test", "update"), certHandler.Update)
			certificates.DELETE("/:id", middleware.RequirePermission(app.permissionService, "api_test", "delete"), certHandler.Delete)
		}
	}

	setupStaticRoutes(router, app.sysConfigService)
}

func setupStaticRoutes(router *gin.Engine, sysConfigService *sysconfig.Service) {
	webEnabled := func() bool {
		return sysConfigService.GetBool("web.enabled")
	}

	hasWebAssets := func() bool {
		staticFS, _ := web.GetStaticFS()
		if staticFS == nil {
			return false
		}
		_, err := staticFS.Open("index.html")
		return err == nil
	}

	router.GET("/", func(c *gin.Context) {
		if !webEnabled() {
			c.JSON(http.StatusNotFound, gin.H{
				"code":    404,
				"status":  "error",
				"message": "Not found. Built-in web service is disabled.",
			})
			return
		}
		if !hasWebAssets() {
			c.HTML(http.StatusOK, "", `
<!DOCTYPE html>
<html>
<head>
    <title>BDopsFlow</title>
    <style>
        body { font-family: system-ui, -apple-system, sans-serif; max-width: 600px; margin: 100px auto; padding: 0 20px; }
        h1 { color: #333; }
        .info { background: #f5f5f5; padding: 20px; border-radius: 8px; margin-top: 20px; }
    </style>
</head>
<body>
    <h1>BDopsFlow</h1>
    <div class="info">
        <p>Built-in web UI is not available.</p>
        <p>Please run <code>make build-frontend</code> to build the frontend first.</p>
        <p>Or use <code>make run-dev</code> for development mode.</p>
    </div>
</body>
</html>`)
			return
		}
		staticFS, err := web.GetStaticFS()
		if err != nil {
			c.String(http.StatusInternalServerError, "Failed to load static files")
			return
		}
		http.FileServer(staticFS).ServeHTTP(c.Writer, c.Request)
	})

	router.GET("/assets/*filepath", func(c *gin.Context) {
		if !webEnabled() {
			c.JSON(http.StatusNotFound, gin.H{
				"code":    404,
				"status":  "error",
				"message": "Not found. Built-in web service is disabled.",
			})
			return
		}
		if !hasWebAssets() {
			c.String(http.StatusNotFound, "Not found")
			return
		}
		staticFS, err := web.GetStaticFS()
		if err != nil {
			c.String(http.StatusInternalServerError, "Failed to load static files")
			return
		}
		http.FileServer(staticFS).ServeHTTP(c.Writer, c.Request)
	})

	router.GET("/favicon.ico", func(c *gin.Context) {
		if !webEnabled() {
			c.JSON(http.StatusNotFound, gin.H{
				"code":    404,
				"status":  "error",
				"message": "Not found. Built-in web service is disabled.",
			})
			return
		}
		if !hasWebAssets() {
			c.String(http.StatusNotFound, "Not found")
			return
		}
		staticFS, err := web.GetStaticFS()
		if err != nil {
			c.String(http.StatusInternalServerError, "Failed to load static files")
			return
		}
		http.FileServer(staticFS).ServeHTTP(c.Writer, c.Request)
	})

	router.NoRoute(func(c *gin.Context) {
		path := c.Request.URL.Path
		// 精确匹配 /api/ 前缀（避免 /interface 等路径被误判为 API 路由）
		if len(path) >= 5 && path[:5] == "/api/" {
			c.JSON(http.StatusNotFound, gin.H{
				"code":    404,
				"status":  "error",
				"message": "API endpoint not found",
			})
			return
		}
		if c.Request.URL.Path == "/health" {
			c.JSON(http.StatusNotFound, gin.H{
				"code":    404,
				"status":  "error",
				"message": "Not found",
			})
			return
		}

		if !webEnabled() {
			c.JSON(http.StatusNotFound, gin.H{
				"code":    404,
				"status":  "error",
				"message": "Not found. Built-in web service is disabled.",
			})
			return
		}

		if !hasWebAssets() {
			c.HTML(http.StatusOK, "", `
<!DOCTYPE html>
<html>
<head>
    <title>BDopsFlow</title>
    <style>
        body { font-family: system-ui, -apple-system, sans-serif; max-width: 600px; margin: 100px auto; padding: 0 20px; }
        h1 { color: #333; }
        .info { background: #f5f5f5; padding: 20px; border-radius: 8px; margin-top: 20px; }
    </style>
</head>
<body>
    <h1>BDopsFlow</h1>
    <div class="info">
        <p>Built-in web UI is not available.</p>
        <p>Please run <code>make build-frontend</code> to build the frontend first.</p>
        <p>Or use <code>make run-dev</code> for development mode.</p>
    </div>
</body>
</html>`)
			return
		}

		staticFS, _ := web.GetStaticFS()
		file, err := staticFS.Open("index.html")
		if err != nil {
			c.String(http.StatusNotFound, "Page not found")
			return
		}
		defer file.Close()

		http.ServeContent(c.Writer, c.Request, "index.html", time.Now(), file)
	})
}
