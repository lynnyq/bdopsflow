package handler

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lynnyq/bdopsflow/scheduler/internal/datasource"
	"github.com/lynnyq/bdopsflow/scheduler/internal/datasource/driver"
	"github.com/lynnyq/bdopsflow/scheduler/internal/model"
	"github.com/lynnyq/bdopsflow/scheduler/internal/service"
)

type DatasourceHandler struct {
	dsService       *datasource.DatasourceService
	manager         *datasource.Manager
	instancePermSvc *service.InstancePermissionService
	permSvc         *service.PermissionService
	domainSvc       *service.DomainAdminService
	userAdminSvc    *service.UserAdminService
}

func NewDatasourceHandler(dsService *datasource.DatasourceService, manager *datasource.Manager, instancePermSvc *service.InstancePermissionService, permSvc *service.PermissionService, domainSvc *service.DomainAdminService, userAdminSvc *service.UserAdminService) *DatasourceHandler {
	return &DatasourceHandler{
		dsService:       dsService,
		manager:         manager,
		instancePermSvc: instancePermSvc,
		permSvc:         permSvc,
		domainSvc:       domainSvc,
		userAdminSvc:    userAdminSvc,
	}
}

func (h *DatasourceHandler) List(c *gin.Context) {
	userID, _ := c.Get("user_id")

	var uID int64
	if v, ok := userID.(int64); ok {
		uID = v
	}

	isAdmin := false
	if uID > 0 {
		adminCheck, err := h.permSvc.IsSystemAdmin(c.Request.Context(), uID)
		if err == nil {
			isAdmin = adminCheck
		}
	}

	slog.Debug("Datasource.List: permission check", "module", "datasource", "user_id", uID, "is_admin", isAdmin)

	dsType := c.Query("type")
	search := c.Query("search")
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	if isAdmin {
		// 按当前领域隔离：系统管理员也只查询当前领域的数据源
		queryDomainID := currentDomainID(c)
		datasources, total, err := h.dsService.Get(c.Request.Context(), queryDomainID, dsType, page, pageSize, search)
		if err != nil {
			Fail(c, CodeQueryError, "获取数据源列表失败")
			return
		}

		slog.Debug("Datasource.List: admin result", "module", "datasource", "user_id", uID, "query_domain_id", queryDomainID, "total", total)

		h.fillDomainNames(c.Request.Context(), datasources)
		for _, ds := range datasources {
			ds.UserPermission = "manage"
		}

		items := make([]gin.H, 0, len(datasources))
		for _, ds := range datasources {
			item := h.datasourceToMap(ds)
			item["cross_domain"] = false
			items = append(items, item)
		}

		Success(c, gin.H{
			"items":     items,
			"total":     total,
			"page":      page,
			"page_size": pageSize,
		})
		return
	}

	// 按当前领域隔离：领域内数据源 + 显式授权的跨领域数据源
	domainID := currentDomainID(c)

	// 领域内数据源需要 datasource:read 权限；无该权限时只返回显式授权的数据源
	canReadDomain := false
	if uID > 0 {
		hasPerm, permErr := h.permSvc.HasPermission(c.Request.Context(), uID, "datasource", "read", domainID)
		if permErr != nil {
			slog.Warn("Datasource.List: failed to check datasource read permission", "module", "datasource", "user_id", uID, "domain_id", domainID, "error", permErr)
		} else {
			canReadDomain = hasPerm
		}
	}

	seen := make(map[int64]bool)
	var filtered []*model.Datasource
	if canReadDomain {
		if dsList, _, dsErr := h.dsService.Get(c.Request.Context(), domainID, dsType, 1, 10000, search); dsErr == nil {
			for _, ds := range dsList {
				if !seen[ds.ID] {
					seen[ds.ID] = true
					filtered = append(filtered, ds)
				}
			}
		}
	}

	// 显式授权（用户/角色/领域）是跨领域访问的唯一通道，需要一并返回
	permDatasourceIDs, permIDsErr := h.instancePermSvc.GetUserDatasourceIDs(c.Request.Context(), uID, "read")
	if permIDsErr != nil {
		slog.Warn("Datasource.List: failed to get user datasource ids", "module", "datasource", "user_id", uID, "error", permIDsErr)
	}
	for _, dsID := range permDatasourceIDs {
		if seen[dsID] {
			continue
		}
		seen[dsID] = true
		ds, dsErr := h.dsService.GetByID(c.Request.Context(), dsID)
		if dsErr != nil || ds == nil {
			continue
		}
		if dsType != "" && ds.Type != dsType {
			continue
		}
		// 按 search 关键字过滤（名称匹配，大小写不敏感）
		if search != "" && !strings.Contains(strings.ToLower(ds.Name), strings.ToLower(search)) {
			continue
		}
		filtered = append(filtered, ds)
	}

	h.fillUserPermissions(c.Request.Context(), uID, domainID, filtered)

	// 跨领域数据源对当前用户只读，收敛展示的权限级别，避免出现不可用的写操作入口
	for _, ds := range filtered {
		if domainID > 0 && ds.DomainID != domainID {
			ds.UserPermission = capCrossDomainPermission(ds.UserPermission)
		}
	}

	total := int64(len(filtered))
	start := (page - 1) * pageSize
	end := start + pageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	if end > len(filtered) {
		end = len(filtered)
	}
	paged := filtered[start:end]

	slog.Debug("Datasource.List: filtered result", "module", "datasource", "user_id", uID, "total_filtered", len(filtered), "page_items", len(paged))

	h.fillDomainNames(c.Request.Context(), paged)

	items := make([]gin.H, 0, len(paged))
	for _, ds := range paged {
		item := h.datasourceToMap(ds)
		item["cross_domain"] = domainID > 0 && ds.DomainID != domainID
		items = append(items, item)
	}

	Success(c, gin.H{
		"items":     items,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

// ensureDatasourceInDomain 校验数据源是否属于当前领域。
func (h *DatasourceHandler) ensureDatasourceInDomain(c *gin.Context, id int64) bool {
	ds, err := h.dsService.GetByID(c.Request.Context(), id)
	if err != nil {
		NotFound(c, "数据源不存在")
		return false
	}
	if d := currentDomainID(c); d > 0 && ds.DomainID != d {
		NotFound(c, "数据源不存在")
		return false
	}
	return true
}

func (h *DatasourceHandler) Get(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	ds, err := h.dsService.GetByID(c.Request.Context(), id)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}

	Success(c, gin.H{
		"id": ds.ID, "name": ds.Name, "type": ds.Type,
		"host": ds.Host, "port": ds.Port, "path": ds.Path,
		"database": ds.Database, "username": ds.Username,
		"password": "******", "auth_type": ds.AuthType,
		"config": ds.Config, "description": ds.Description,
		"domain_id": ds.DomainID, "domain_name": ds.DomainName, "is_enabled": ds.IsEnabled,
		"allow_write_sql": ds.AllowWriteSQL,
		"test_status":     ds.TestStatus, "last_test_at": formatTimePtr(ds.LastTestAt),
		"created_by": ds.CreatedBy, "updated_by": ds.UpdatedBy,
		"created_at": ds.CreatedAt, "updated_at": ds.UpdatedAt,
		"connection_mode": ds.ConnectionMode,
		"zk_hosts":        ds.ZkHosts,
		"zk_path":         ds.ZkPath,
		"rqlite_hosts":    ds.RqliteHosts,
	})
}

func (h *DatasourceHandler) Create(c *gin.Context) {
	var req struct {
		Name           string `json:"name" binding:"required"`
		Type           string `json:"type" binding:"required"`
		Host           string `json:"host"`
		Port           int    `json:"port"`
		Path           string `json:"path"`
		Database       string `json:"database"`
		Username       string `json:"username"`
		Password       string `json:"password"`
		AuthType       string `json:"auth_type"`
		ConnectionMode string `json:"connection_mode"`
		ZkHosts        string `json:"zk_hosts"`
		ZkPath         string `json:"zk_path"`
		RqliteHosts    string `json:"rqlite_hosts"`
		Config         string `json:"config"`
		Description    string `json:"description"`
		DomainID       int64  `json:"domain_id" binding:"required"`
		IsEnabled      *bool  `json:"is_enabled"`
		AllowWriteSQL  *bool  `json:"allow_write_sql"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	if !driver.IsSupported(req.Type) {
		BadRequest(c, "不支持的数据源类型")
		return
	}

	if req.AuthType == "" {
		req.AuthType = "simple"
	}

	// 按当前领域隔离：数据源只能创建到当前领域
	domainID := currentDomainID(c)
	if domainID > 0 && req.DomainID > 0 && req.DomainID != domainID {
		Forbidden(c, "cannot create datasource in another domain")
		return
	}
	if domainID <= 0 {
		domainID = req.DomainID
	}
	if domainID <= 0 {
		domainID = 1
	}

	isEnabled := true
	if req.IsEnabled != nil {
		isEnabled = *req.IsEnabled
	}

	allowWriteSQL := false
	if req.AllowWriteSQL != nil {
		allowWriteSQL = *req.AllowWriteSQL
	}

	role, _ := c.Get("role")
	var createRole string
	if v, ok := role.(string); ok {
		createRole = v
	}
	if allowWriteSQL && createRole != "system_admin" && createRole != "admin" {
		Fail(c, CodePermissionDenied, "仅系统管理员可启用DML语句权限")
		return
	}

	userID, _ := c.Get("user_id")
	var uid int64
	if v, ok := userID.(int64); ok {
		uid = v
	}
	ds := &model.Datasource{
		Name: req.Name, Type: req.Type, Host: req.Host, Port: req.Port,
		Path: req.Path, Database: req.Database, Username: req.Username,
		Password: req.Password, AuthType: req.AuthType, Config: req.Config,
		Description: req.Description, DomainID: domainID,
		IsEnabled: isEnabled, AllowWriteSQL: allowWriteSQL,
		ConnectionMode: req.ConnectionMode,
		ZkHosts:        req.ZkHosts,
		ZkPath:         req.ZkPath,
		RqliteHosts:    req.RqliteHosts,
		CreatedBy:      int64Ptr(uid),
		UpdatedBy:      int64Ptr(uid),
	}

	testErr := h.manager.TestConnection(c.Request.Context(), ds)
	if testErr != nil {
		slog.Error("datasource test connection failed during create", "type", ds.Type, "host", ds.Host, "port", ds.Port, "error", testErr)
		FailWithData(c, CodeDatasourceConnectFailed, "连接测试失败，无法创建数据源", gin.H{
			"error": testErr.Error(),
		})
		return
	}

	ds.TestStatus = "success"
	now := time.Now()
	ds.LastTestAt = &now

	if err := h.dsService.Create(c.Request.Context(), ds); err != nil {
		if err == datasource.ErrDatasourceNameExists {
			Fail(c, CodeDatasourceNameExists, "该领域下已存在同名数据源")
			return
		}
		slog.Error("failed to create datasource", "name", ds.Name, "type", ds.Type, "error", err)
		Fail(c, CodeQueryError, "创建数据源失败")
		return
	}

	slog.Info("datasource created", "id", ds.ID, "name", ds.Name, "type", ds.Type)
	c.Set("audit_resource_id", strconv.FormatInt(ds.ID, 10))
	c.Set("audit_resource_name", ds.Name)
	Created(c, gin.H{"id": ds.ID})
}

func (h *DatasourceHandler) Update(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	var req struct {
		Name           *string `json:"name"`
		Host           *string `json:"host"`
		Port           *int    `json:"port"`
		Path           *string `json:"path"`
		Database       *string `json:"database"`
		Username       *string `json:"username"`
		Password       *string `json:"password"`
		AuthType       *string `json:"auth_type"`
		ConnectionMode *string `json:"connection_mode"`
		ZkHosts        *string `json:"zk_hosts"`
		ZkPath         *string `json:"zk_path"`
		RqliteHosts    *string `json:"rqlite_hosts"`
		Config         *string `json:"config"`
		Description    *string `json:"description"`
		IsEnabled      *bool   `json:"is_enabled"`
		AllowWriteSQL  *bool   `json:"allow_write_sql"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	ds, err := h.dsService.GetByID(c.Request.Context(), id)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}
	// 按当前领域隔离：不能更新其他领域的数据源
	if d := currentDomainID(c); d > 0 && ds.DomainID != d {
		NotFound(c, "数据源不存在")
		return
	}

	if req.Name != nil {
		ds.Name = *req.Name
	}
	if req.Host != nil {
		ds.Host = *req.Host
	}
	if req.Port != nil {
		ds.Port = *req.Port
	}
	if req.Path != nil {
		ds.Path = *req.Path
	}
	if req.Database != nil {
		ds.Database = *req.Database
	}
	if req.Username != nil {
		ds.Username = *req.Username
	}
	if req.Password != nil {
		ds.Password = *req.Password
	}
	if req.AuthType != nil {
		ds.AuthType = *req.AuthType
	}
	if req.ConnectionMode != nil {
		ds.ConnectionMode = *req.ConnectionMode
	}
	if req.ZkHosts != nil {
		ds.ZkHosts = *req.ZkHosts
	}
	if req.ZkPath != nil {
		ds.ZkPath = *req.ZkPath
	}
	if req.RqliteHosts != nil {
		ds.RqliteHosts = *req.RqliteHosts
	}
	if req.Config != nil {
		ds.Config = *req.Config
	}
	if req.Description != nil {
		ds.Description = *req.Description
	}
	if req.IsEnabled != nil {
		ds.IsEnabled = *req.IsEnabled
	}
	if req.AllowWriteSQL != nil {
		role, _ := c.Get("role")
		var updateRole string
		if v, ok := role.(string); ok {
			updateRole = v
		}
		if *req.AllowWriteSQL && updateRole != "system_admin" && updateRole != "admin" {
			Fail(c, CodePermissionDenied, "仅系统管理员可启用DML语句权限")
			return
		}
		ds.AllowWriteSQL = *req.AllowWriteSQL
	}

	userID, _ := c.Get("user_id")
	var updateUID int64
	if v, ok := userID.(int64); ok {
		updateUID = v
	}
	ds.UpdatedBy = int64Ptr(updateUID)

	if err := h.dsService.Update(c.Request.Context(), ds); err != nil {
		slog.Error("failed to update datasource", "id", id, "error", err)
		Fail(c, CodeQueryError, "更新数据源失败")
		return
	}

	h.manager.RemoveDatasource(id)
	slog.Info("datasource updated", "id", id, "name", ds.Name)
	c.Set("audit_resource_id", strconv.FormatInt(id, 10))
	c.Set("audit_resource_name", ds.Name)
	Success(c, nil)
}

func (h *DatasourceHandler) Delete(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	// 先获取数据源名称用于审计日志，同时校验领域
	ds, dsErr := h.dsService.GetByID(c.Request.Context(), id)
	if dsErr != nil {
		NotFound(c, "数据源不存在")
		return
	}
	if d := currentDomainID(c); d > 0 && ds.DomainID != d {
		NotFound(c, "数据源不存在")
		return
	}

	if err := h.dsService.Delete(c.Request.Context(), id); err != nil {
		slog.Error("failed to delete datasource", "id", id, "error", err)
		Fail(c, CodeQueryError, "删除数据源失败")
		return
	}

	h.manager.RemoveDatasource(id)
	slog.Info("datasource deleted", "id", id)
	c.Set("audit_resource_id", strconv.FormatInt(id, 10))
	if ds != nil {
		c.Set("audit_resource_name", ds.Name)
	}
	Success(c, nil)
}

func (h *DatasourceHandler) TestConnection(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}

	// 先查询数据源用于审计日志（记录测试了哪个数据源）。
	// 不复用 TestDatasource 内部的 GetByID，因为我们需要在请求前就设置审计上下文，
	// 确保测试失败时审计日志仍能记录数据源名称。
	ds, err := h.dsService.GetByID(c.Request.Context(), id)
	if err != nil {
		NotFound(c, "数据源不存在")
		return
	}

	c.Set("audit_resource_id", strconv.FormatInt(id, 10))
	c.Set("audit_resource_name", ds.Name)
	c.Set("audit_detail", fmt.Sprintf("数据源: %s (ID: %d, 类型: %s)", ds.Name, id, ds.Type))

	if err := h.dsService.TestDatasource(c.Request.Context(), id); err != nil {
		slog.Error("datasource test connection failed", "id", id, "error", err)
		FailWithData(c, CodeDatasourceConnectFailed, "连接测试失败", gin.H{
			"error": err.Error(),
		})
		return
	}

	slog.Info("datasource test connection succeeded", "id", id)
	Success(c, gin.H{"status": "ok"})
}

func (h *DatasourceHandler) TestConnectionByParams(c *gin.Context) {
	var req struct {
		Type           string `json:"type" binding:"required"`
		Host           string `json:"host"`
		Port           int    `json:"port"`
		Path           string `json:"path"`
		Database       string `json:"database"`
		Username       string `json:"username"`
		Password       string `json:"password"`
		AuthType       string `json:"auth_type"`
		ConnectionMode string `json:"connection_mode"`
		ZkHosts        string `json:"zk_hosts"`
		ZkPath         string `json:"zk_path"`
		RqliteHosts    string `json:"rqlite_hosts"`
		Config         string `json:"config"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	if !driver.IsSupported(req.Type) {
		BadRequest(c, "不支持的数据源类型")
		return
	}

	// 审计日志：按参数测试连接时记录数据源类型和连接信息（不含密码）
	hostPort := req.Host
	if req.Port > 0 {
		hostPort = fmt.Sprintf("%s:%d", req.Host, req.Port)
	}
	c.Set("audit_detail", fmt.Sprintf("类型: %s\n主机: %s\n数据库: %s", req.Type, hostPort, defaultDBName(req.Database)))

	ds := &model.Datasource{
		Type:           req.Type,
		Host:           req.Host,
		Port:           req.Port,
		Path:           req.Path,
		Database:       req.Database,
		Username:       req.Username,
		Password:       req.Password,
		AuthType:       req.AuthType,
		ConnectionMode: req.ConnectionMode,
		ZkHosts:        req.ZkHosts,
		ZkPath:         req.ZkPath,
		RqliteHosts:    req.RqliteHosts,
		Config:         req.Config,
		IsEnabled:      true,
	}

	if err := h.manager.TestConnection(c.Request.Context(), ds); err != nil {
		slog.Error("datasource test connection by params failed", "type", req.Type, "host", req.Host, "port", req.Port, "error", err)
		FailWithData(c, CodeDatasourceConnectFailed, "连接测试失败", gin.H{
			"error": err.Error(),
		})
		return
	}

	slog.Debug("datasource test connection by params succeeded", "type", req.Type, "host", req.Host)
	Success(c, gin.H{"status": "ok"})
}

func (h *DatasourceHandler) GrantPermission(c *gin.Context) {
	var req struct {
		RoleID         *int64 `json:"role_id"`
		UserID         *int64 `json:"user_id"`
		DomainID       *int64 `json:"domain_id"`
		PermissionType string `json:"permission_type" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	if req.RoleID == nil && req.UserID == nil && req.DomainID == nil {
		BadRequest(c, "请选择授权对象（用户、角色或领域）")
		return
	}

	if !datasource.IsValidPermissionType(req.PermissionType) {
		BadRequest(c, "无效的权限类型")
		return
	}

	dsID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}
	ds, dsErr := h.dsService.GetByID(c.Request.Context(), dsID)
	if dsErr != nil {
		NotFound(c, "数据源不存在")
		return
	}
	if d := currentDomainID(c); d > 0 && ds.DomainID != d {
		NotFound(c, "数据源不存在")
		return
	}

	// 仅系统管理员可执行跨领域授权：其他管理员只能授权给数据源所属领域的用户或全局角色
	role, _ := c.Get("role")
	if operatorRole, _ := role.(string); operatorRole != "system_admin" {
		if req.UserID != nil {
			inDomain, checkErr := h.userAdminSvc.IsUserInDomain(c.Request.Context(), *req.UserID, ds.DomainID)
			if checkErr != nil {
				slog.Error("failed to check user domain for datasource grant", "module", "datasource", "datasource_id", dsID, "user_id", *req.UserID, "error", checkErr)
				Fail(c, CodeQueryError, "校验授权对象失败")
				return
			}
			if !inDomain {
				Forbidden(c, "非系统管理员只能授权给数据源所属领域的用户")
				return
			}
		}
		if req.RoleID != nil {
			inDomain, checkErr := h.userAdminSvc.AreRolesInDomain(c.Request.Context(), []int64{*req.RoleID}, ds.DomainID)
			if checkErr != nil {
				slog.Error("failed to check role domain for datasource grant", "module", "datasource", "datasource_id", dsID, "role_id", *req.RoleID, "error", checkErr)
				Fail(c, CodeQueryError, "校验授权角色失败")
				return
			}
			if !inDomain {
				Forbidden(c, "非系统管理员只能授权给数据源所属领域或全局角色")
				return
			}
		}
		if req.DomainID != nil && *req.DomainID != ds.DomainID {
			Forbidden(c, "非系统管理员只能授权给数据源所属领域")
			return
		}
	}

	userID, _ := c.Get("user_id")
	var grantUID int64
	if v, ok := userID.(int64); ok {
		grantUID = v
	}
	perm := &model.DatasourcePermission{
		DatasourceID:   dsID,
		RoleID:         req.RoleID,
		UserID:         req.UserID,
		DomainID:       req.DomainID,
		PermissionType: req.PermissionType,
		GrantedBy:      int64Ptr(grantUID),
		GrantedAt:      "",
	}

	if err := h.dsService.GrantPermission(c.Request.Context(), perm); err != nil {
		if err == datasource.ErrPermissionExists {
			Fail(c, CodePermissionExists, "该权限已存在，请勿重复添加")
			return
		}
		if err == datasource.ErrInvalidPermissionType {
			BadRequest(c, "无效的权限类型")
			return
		}
		Fail(c, CodeQueryError, "添加权限失败")
		return
	}

	// 审计日志：记录授权的数据源 ID、权限类型和授权对象
	c.Set("audit_resource_id", strconv.FormatInt(dsID, 10))
	target := "未知"
	if req.DomainID != nil {
		target = fmt.Sprintf("领域ID: %d", *req.DomainID)
	} else if req.RoleID != nil {
		target = fmt.Sprintf("角色ID: %d", *req.RoleID)
	} else if req.UserID != nil {
		target = fmt.Sprintf("用户ID: %d", *req.UserID)
	}
	c.Set("audit_detail", fmt.Sprintf("数据源ID: %d\n权限类型: %s\n授权对象: %s", dsID, req.PermissionType, target))

	Created(c, nil)
}

func (h *DatasourceHandler) RevokePermission(c *gin.Context) {
	permID, err := strconv.ParseInt(c.Param("perm_id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的权限ID")
		return
	}

	// 提取数据源 ID 用于审计（从路径参数获取，路径为 /api/datasources/:id/permissions/:perm_id）
	dsID, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	if dsID <= 0 || !h.ensureDatasourceInDomain(c, dsID) {
		return
	}

	if err := h.dsService.RevokePermission(c.Request.Context(), permID); err != nil {
		Fail(c, CodeQueryError, "撤销权限失败")
		return
	}

	// 审计日志：记录撤销的权限 ID 和所属数据源
	if dsID > 0 {
		c.Set("audit_resource_id", strconv.FormatInt(dsID, 10))
	}
	c.Set("audit_detail", fmt.Sprintf("权限ID: %d", permID))

	Success(c, nil)
}

func (h *DatasourceHandler) UpdatePermission(c *gin.Context) {
	permID, err := strconv.ParseInt(c.Param("perm_id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的权限ID")
		return
	}

	var req struct {
		PermissionType string `json:"permission_type" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		BadRequest(c, err.Error())
		return
	}

	if !datasource.IsValidPermissionType(req.PermissionType) {
		BadRequest(c, "无效的权限类型")
		return
	}

	// 提取数据源 ID 用于审计
	dsID, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	if dsID <= 0 || !h.ensureDatasourceInDomain(c, dsID) {
		return
	}

	if err := h.dsService.UpdatePermission(c.Request.Context(), permID, req.PermissionType); err != nil {
		if err == datasource.ErrPermissionNotFound {
			NotFound(c, "权限记录不存在")
			return
		}
		Fail(c, CodeQueryError, "修改权限失败")
		return
	}

	// 审计日志：记录修改的权限 ID、新权限类型和所属数据源
	if dsID > 0 {
		c.Set("audit_resource_id", strconv.FormatInt(dsID, 10))
	}
	c.Set("audit_detail", fmt.Sprintf("权限ID: %d\n新权限类型: %s", permID, req.PermissionType))

	Success(c, nil)
}

func (h *DatasourceHandler) GetPermissions(c *gin.Context) {
	dsID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		BadRequest(c, "无效的数据源ID")
		return
	}
	if !h.ensureDatasourceInDomain(c, dsID) {
		return
	}

	perms, err := h.dsService.GetPermissions(c.Request.Context(), dsID)
	if err != nil {
		Fail(c, CodeQueryError, "获取权限列表失败")
		return
	}

	if perms == nil {
		perms = []*model.DatasourcePermission{}
	}
	Success(c, perms)
}

func (h *DatasourceHandler) SupportedTypes(c *gin.Context) {
	types := driver.SupportedTypes()
	Success(c, types)
}

func (h *DatasourceHandler) fillDomainNames(ctx context.Context, datasources []*model.Datasource) {
	domainIDSet := make(map[int64]bool)
	for _, ds := range datasources {
		if ds.DomainID > 0 {
			domainIDSet[ds.DomainID] = true
		}
	}
	if len(domainIDSet) == 0 {
		return
	}

	domains, err := h.domainSvc.ListDomains(ctx)
	if err != nil {
		slog.Warn("fillDomainNames: failed to list domains", "error", err)
		return
	}

	domainMap := make(map[int64]string)
	for _, d := range domains {
		domainMap[d.ID] = d.Name
	}

	slog.Debug("fillDomainNames: domain map built", "domain_count", len(domainMap), "datasource_count", len(datasources))

	for _, ds := range datasources {
		if ds.DomainID > 0 {
			ds.DomainName = domainMap[ds.DomainID]
		}
	}
}

func (h *DatasourceHandler) fillUserPermissions(ctx context.Context, userID, domainID int64, datasources []*model.Datasource) {
	if len(datasources) == 0 {
		return
	}

	dsIDs := make([]int64, 0, len(datasources))
	for _, ds := range datasources {
		dsIDs = append(dsIDs, ds.ID)
	}

	permLevels, err := h.instancePermSvc.GetUserDatasourcePermissionLevels(ctx, userID, dsIDs)
	if err != nil {
		slog.Warn("fillUserPermissions: failed to get permission levels", "error", err)
	}

	userDomainIDs, _ := h.permSvc.GetUserDomainIDs(ctx, userID)
	domainAdminMap := make(map[int64]bool)
	for _, dID := range userDomainIDs {
		isDA, daErr := h.permSvc.IsDomainAdmin(ctx, userID, dID)
		if daErr == nil && isDA {
			domainAdminMap[dID] = true
		}
	}

	for _, ds := range datasources {
		if perm, ok := permLevels[ds.ID]; ok {
			ds.UserPermission = perm
		}

		// 跨领域数据源只认显式授权，创建者/领域管理员身份不提升权限，
		// 避免前端展示出后端会拒绝的写操作入口。
		if domainID <= 0 || ds.DomainID == domainID {
			if ds.CreatedBy != nil && *ds.CreatedBy == userID {
				ds.UserPermission = "manage"
			}

			if domainAdminMap[ds.DomainID] {
				ds.UserPermission = pickHigherPermission(ds.UserPermission, "query")
			}
		}

		if ds.UserPermission == "" {
			ds.UserPermission = "read"
		}
	}
}

var dsPermWeight = map[string]int{
	"manage": 100, "update": 50, "download": 40,
	"query": 30, "read": 20, "delete": 10,
}

func pickHigherPermission(a, b string) string {
	wa, okA := dsPermWeight[a]
	wb, okB := dsPermWeight[b]
	if !okA {
		return b
	}
	if !okB {
		return a
	}
	if wa >= wb {
		return a
	}
	return b
}

// capCrossDomainPermission 将跨领域数据源的权限级别收敛为只读（最多 download），
// 与后端「跨领域仅允许 read/query/download」的规则保持一致。
func capCrossDomainPermission(perm string) string {
	switch perm {
	case "update", "delete", "manage":
		return "download"
	}
	return perm
}

func (h *DatasourceHandler) datasourceToMap(ds *model.Datasource) gin.H {
	m := gin.H{
		"id": ds.ID, "name": ds.Name, "type": ds.Type,
		"host": ds.Host, "port": ds.Port, "path": ds.Path,
		"database": ds.Database, "username": ds.Username,
		"auth_type": ds.AuthType, "description": ds.Description,
		"domain_id": ds.DomainID, "domain_name": ds.DomainName, "is_enabled": ds.IsEnabled,
		"allow_write_sql": ds.AllowWriteSQL,
		"test_status":     ds.TestStatus, "last_test_at": formatTimePtr(ds.LastTestAt),
		"created_by": ds.CreatedBy, "updated_by": ds.UpdatedBy,
		"created_at": ds.CreatedAt, "updated_at": ds.UpdatedAt,
		"connection_mode": ds.ConnectionMode,
		"zk_hosts":        ds.ZkHosts,
		"zk_path":         ds.ZkPath,
		"rqlite_hosts":    ds.RqliteHosts,
		"config":          ds.Config,
		"user_permission": ds.UserPermission,
		"created_by_name": "", "updated_by_name": "",
	}

	// 查询创建者和更新者的 real_name
	if h.userAdminSvc != nil {
		if ds.CreatedBy != nil && *ds.CreatedBy > 0 {
			if user, err := h.userAdminSvc.GetUserByID(context.Background(), *ds.CreatedBy); err == nil && user != nil {
				m["created_by_name"] = user.RealName
			}
		}
		if ds.UpdatedBy != nil && *ds.UpdatedBy > 0 {
			if user, err := h.userAdminSvc.GetUserByID(context.Background(), *ds.UpdatedBy); err == nil && user != nil {
				m["updated_by_name"] = user.RealName
			}
		}
	}

	return m
}

func int64Ptr(v int64) *int64 {
	return &v
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(TimeResponseFormat)
}
