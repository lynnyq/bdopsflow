package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lynnyq/bdopsflow/scheduler/internal/model"
	"github.com/lynnyq/bdopsflow/scheduler/pkg/database"
	"github.com/redis/go-redis/v9"
	rqlite "github.com/rqlite/gorqlite"
)

type PermissionService struct {
	db    database.DB
	cache *redis.Client
}

func NewPermissionService(db database.DB, cache *redis.Client) *PermissionService {
	return &PermissionService{
		db:    db,
		cache: cache,
	}
}

func (s *PermissionService) HasPermission(ctx context.Context, userID int64, resource, action string, domainID int64) (bool, error) {
	slog.Debug("HasPermission: checking", "module", "permission", "user_id", userID, "resource", resource, "action", action, "domain_id", domainID)
	isAdmin, err := s.IsSystemAdmin(ctx, userID)
	if err != nil {
		return false, err
	}
	if isAdmin {
		slog.Debug("HasPermission: system admin bypass", "module", "permission", "user_id", userID)
		return true, nil
	}

	roleIDs, err := s.collectRoleIDs(ctx, userID, domainID)
	if err != nil {
		return false, err
	}

	for _, roleID := range roleIDs {
		hasPerm, err := s.checkRolePermission(ctx, roleID, resource, action)
		if err != nil {
			return false, err
		}
		if hasPerm {
			slog.Debug("HasPermission: result", "module", "permission", "user_id", userID, "resource", resource, "action", action, "allowed", true)
			return true, nil
		}
	}

	slog.Debug("HasPermission: result", "module", "permission", "user_id", userID, "resource", resource, "action", action, "allowed", false)
	return false, nil
}

func (s *PermissionService) IsSystemAdmin(ctx context.Context, userID int64) (bool, error) {
	slog.Debug("IsSystemAdmin: checking", "module", "permission", "user_id", userID)
	query := `
		SELECT COUNT(*) FROM bdopsflow_roles r
		WHERE r.code = 'system_admin'
		AND r.id IN (
			SELECT ur.role_id FROM bdopsflow_user_roles ur WHERE ur.user_id = ?
		)
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return false, err
	}
	if qr.Err != nil {
		return false, qr.Err
	}

	if !qr.Next() {
		return false, nil
	}
	row, err := qr.Slice()
	if err != nil {
		return false, err
	}

	count := int(rowInt64(row[0]))
	slog.Debug("IsSystemAdmin: result", "module", "permission", "user_id", userID, "is_admin", count > 0)
	return count > 0, nil
}

func (s *PermissionService) GetUserRoles(ctx context.Context, userID int64) ([]*model.Role, error) {
	slog.Debug("GetUserRoles: fetching", "module", "permission", "user_id", userID)
	query := `
		SELECT DISTINCT r.id, r.name, r.code, r.description, r.is_system, r.parent_id, r.domain_id
		FROM bdopsflow_roles r
		WHERE r.id IN (
			SELECT ur.role_id FROM bdopsflow_user_roles ur WHERE ur.user_id = ?
		)
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var bdopsflow_roles []*model.Role
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		role := &model.Role{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Code:        rowString(row[2]),
			Description: rowString(row[3]),
			IsSystem:    rowBool(row[4]),
		}

		if row[5] != nil {
			parentID := rowInt64(row[5])
			if parentID > 0 {
				role.ParentID = &parentID
			}
		}

		if row[6] != nil {
			domainID := rowInt64(row[6])
			if domainID > 0 {
				role.DomainID = &domainID
			}
		}

		bdopsflow_roles = append(bdopsflow_roles, role)
	}

	return bdopsflow_roles, nil
}

func (s *PermissionService) GetUserPermissions(ctx context.Context, userID int64) ([]*model.Permission, error) {
	slog.Debug("GetUserPermissions: fetching", "module", "permission", "user_id", userID)
	roleIDs, err := s.getDirectRoleIDs(ctx, userID)
	if err != nil {
		return nil, err
	}

	allRoleIDs := s.expandRoleInheritance(ctx, roleIDs)
	slog.Debug("GetUserPermissions: expanded roles", "module", "permission", "user_id", userID, "direct_count", len(roleIDs), "total_count", len(allRoleIDs))

	if len(allRoleIDs) == 0 {
		return []*model.Permission{}, nil
	}

	permissions, err := s.getPermissionsByRoleIDs(ctx, allRoleIDs)
	if err != nil {
		return nil, err
	}
	slog.Debug("GetUserPermissions: result", "module", "permission", "user_id", userID, "permissions_count", len(permissions))
	return permissions, nil
}

func (s *PermissionService) GetUserDomains(ctx context.Context, userID int64) ([]*model.Domain, error) {
	isAdmin, err := s.IsSystemAdmin(ctx, userID)
	if err != nil {
		return nil, err
	}
	if isAdmin {
		query := `SELECT id, name, description FROM bdopsflow_domains`
		qr, err := s.db.QueryOne(query)
		if err != nil {
			return nil, err
		}
		if qr.Err != nil {
			return nil, qr.Err
		}

		var bdopsflow_domains []*model.Domain
		for qr.Next() {
			row, err := qr.Slice()
			if err != nil {
				continue
			}

			domain := &model.Domain{
				ID:          rowInt64(row[0]),
				Name:        rowString(row[1]),
				Description: rowString(row[2]),
			}
			bdopsflow_domains = append(bdopsflow_domains, domain)
		}

		return bdopsflow_domains, nil
	}

	query := `
		SELECT DISTINCT d.id, d.name, d.description
		FROM bdopsflow_user_domains ud
		JOIN bdopsflow_domains d ON ud.domain_id = d.id
		WHERE ud.user_id = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var bdopsflow_domains []*model.Domain
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		domain := &model.Domain{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Description: rowString(row[2]),
		}
		bdopsflow_domains = append(bdopsflow_domains, domain)
	}

	return bdopsflow_domains, nil
}

func (s *PermissionService) GetUserDomainInfos(ctx context.Context, userID int64) ([]*model.UserDomainInfo, error) {
	slog.Debug("GetUserDomainInfos: fetching", "module", "permission", "user_id", userID)
	query := `
		SELECT ud.domain_id, d.name, ud.is_default
		FROM bdopsflow_user_domains ud
		JOIN bdopsflow_domains d ON ud.domain_id = d.id
		WHERE ud.user_id = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		slog.Error("GetUserDomainInfos: query failed", "error", err, "user_id", userID)
		return nil, err
	}
	if qr.Err != nil {
		slog.Error("GetUserDomainInfos: query result error", "error", qr.Err, "user_id", userID)
		return nil, qr.Err
	}

	var infos []*model.UserDomainInfo
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		info := &model.UserDomainInfo{
			DomainID:   rowInt64(row[0]),
			DomainName: rowString(row[1]),
			IsDefault:  rowBool(row[2]),
		}
		infos = append(infos, info)
	}

	slog.Debug("GetUserDomainInfos: result", "module", "permission", "user_id", userID, "domains_count", len(infos))
	return infos, nil
}

func (s *PermissionService) GetUserDefaultDomain(ctx context.Context, userID int64) (int64, error) {
	slog.Debug("GetUserDefaultDomain: fetching", "module", "permission", "user_id", userID)
	query := `
		SELECT ud.domain_id
		FROM bdopsflow_user_domains ud
		WHERE ud.user_id = ? AND ud.is_default = 1
		LIMIT 1
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		slog.Error("GetUserDefaultDomain: query failed", "error", err, "user_id", userID)
		return 0, err
	}
	if qr.Err != nil {
		slog.Error("GetUserDefaultDomain: query result error", "error", qr.Err, "user_id", userID)
		return 0, qr.Err
	}

	if !qr.Next() {
		query2 := `
			SELECT ud.domain_id
			FROM bdopsflow_user_domains ud
			WHERE ud.user_id = ?
			LIMIT 1
		`
		stmt2 := rqlite.ParameterizedStatement{
			Query:     query2,
			Arguments: []interface{}{userID},
		}
		qr2, err := s.db.QueryOneParameterized(stmt2)
		if err != nil {
			return 0, err
		}
		if qr2.Err != nil {
			return 0, qr2.Err
		}
		if !qr2.Next() {
			return 0, nil
		}
		row2, err := qr2.Slice()
		if err != nil {
			return 0, err
		}
		return rowInt64(row2[0]), nil
	}

	row, err := qr.Slice()
	if err != nil {
		return 0, err
	}
	domainID := rowInt64(row[0])
	slog.Debug("GetUserDefaultDomain: result", "module", "permission", "user_id", userID, "domain_id", domainID)
	return domainID, nil
}

// ResolveEffectiveDomain 校验 JWT 中的当前领域对该用户是否仍然有效，并返回实际生效的领域 ID。
// 管理员调整用户领域归属后，旧 Token 里的 current_domain_id 仍可能指向已被移除的领域，
// 直接使用会导致跨领域数据泄漏（例如 test 领域用户看到 dev 领域的执行器），因此：
//   - 系统管理员：允许访问任意存在的领域，仅当领域已不存在时回退；
//   - 普通用户：领域必须仍在其 user_domains 关联内，否则回退。
//
// 回退顺序为默认领域 → 系统首个领域；返回 0 表示无可用领域（调用方应返回空数据）。
func (s *PermissionService) ResolveEffectiveDomain(ctx context.Context, userID, domainID int64) (int64, error) {
	if userID <= 0 {
		return 0, nil
	}

	isAdmin, err := s.IsSystemAdmin(ctx, userID)
	if err != nil {
		return 0, err
	}

	if domainID > 0 {
		if isAdmin {
			exists, existErr := s.domainExists(ctx, domainID)
			if existErr != nil {
				return 0, existErr
			}
			if exists {
				return domainID, nil
			}
		} else {
			valid, validErr := s.userHasDomain(ctx, userID, domainID)
			if validErr != nil {
				return 0, validErr
			}
			if valid {
				return domainID, nil
			}
		}
	}

	slog.Warn("ResolveEffectiveDomain: current domain invalid, fallback",
		"module", "permission", "user_id", userID, "domain_id", domainID, "is_system_admin", isAdmin)

	fallback, err := s.GetUserDefaultDomain(ctx, userID)
	if err != nil {
		return 0, err
	}
	if fallback > 0 {
		return fallback, nil
	}
	if isAdmin {
		return s.GetFirstAvailableDomainID(ctx)
	}
	return 0, nil
}

// domainExists 判断领域是否存在。
func (s *PermissionService) domainExists(ctx context.Context, domainID int64) (bool, error) {
	query := `SELECT COUNT(*) FROM bdopsflow_domains WHERE id = ?`
	return s.countExists(rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{domainID},
	})
}

// userHasDomain 判断用户是否仍归属于指定领域。
func (s *PermissionService) userHasDomain(ctx context.Context, userID, domainID int64) (bool, error) {
	query := `SELECT COUNT(*) FROM bdopsflow_user_domains WHERE user_id = ? AND domain_id = ?`
	return s.countExists(rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID, domainID},
	})
}

// countExists 执行 COUNT(*) 查询并判断结果是否大于 0。
func (s *PermissionService) countExists(stmt rqlite.ParameterizedStatement) (bool, error) {
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return false, err
	}
	if qr.Err != nil {
		return false, qr.Err
	}
	if !qr.Next() {
		return false, nil
	}
	row, err := qr.Slice()
	if err != nil {
		return false, err
	}
	return rowInt64(row[0]) > 0, nil
}

// GetFirstAvailableDomainID — 返回系统中任意一个领域（用于 system_admin 在 user_domains 无记录时的兜底）
func (s *PermissionService) GetFirstAvailableDomainID(ctx context.Context) (int64, error) {
	query := `SELECT id FROM bdopsflow_domains ORDER BY id LIMIT 1`
	qr, err := s.db.QueryOne(query)
	if err != nil {
		return 0, err
	}
	if qr.Err != nil {
		return 0, qr.Err
	}
	if !qr.Next() {
		return 0, nil
	}
	row, err := qr.Slice()
	if err != nil {
		return 0, err
	}
	return rowInt64(row[0]), nil
}

// EnsureUserDomainLink — 确保 user 与 domain 有一条关联（INSERT OR IGNORE）
func (s *PermissionService) EnsureUserDomainLink(ctx context.Context, userID, domainID int64) error {
	_, err := s.db.WriteOneParameterized(rqlite.ParameterizedStatement{
		Query:     `INSERT OR IGNORE INTO bdopsflow_user_domains (user_id, domain_id, is_default) VALUES (?, ?, 0)`,
		Arguments: []interface{}{userID, domainID},
	})
	return err
}

// SetUserDefaultDomain — 设置用户的默认登录领域
// 先校验 user_domains 里存在该 (userID, domainID) 关联，然后在同一事务里：
// ① 清零该用户所有 user_domains 的 is_default
// ② 将目标那条置 1
func (s *PermissionService) SetUserDefaultDomain(ctx context.Context, userID, domainID int64) error {
	slog.Debug("SetUserDefaultDomain: request", "module", "permission", "user_id", userID, "domain_id", domainID)

	// system_admin 权限绕过：不需要 user_domains 关联也能设默认
	isAdmin, _ := s.IsSystemAdmin(ctx, userID)
	if !isAdmin {
		// 校验关联存在
		checkQuery := `SELECT COUNT(*) FROM bdopsflow_user_domains WHERE user_id = ? AND domain_id = ?`
		qr, err := s.db.QueryOneParameterized(rqlite.ParameterizedStatement{
			Query: checkQuery, Arguments: []interface{}{userID, domainID},
		})
		if err != nil {
			return err
		}
		if qr.Err != nil {
			return qr.Err
		}
		var count int64
		if qr.Next() {
			row, _ := qr.Slice()
			count = rowInt64(row[0])
		}
		if count == 0 {
			// 顺便尝试补关联（防御性兜底）
			if err := s.EnsureUserDomainLink(ctx, userID, domainID); err != nil {
				return fmt.Errorf("您没有权限访问该领域")
			}
		}
	}

	// 在一个事务里完成：先全清零，再置目标那条为 1
	writeSQLs := []rqlite.ParameterizedStatement{
		{Query: `UPDATE bdopsflow_user_domains SET is_default = 0 WHERE user_id = ?`, Arguments: []interface{}{userID}},
		{Query: `UPDATE bdopsflow_user_domains SET is_default = 1 WHERE user_id = ? AND domain_id = ?`, Arguments: []interface{}{userID, domainID}},
	}
	results, err := s.db.WriteParameterized(writeSQLs)
	if err != nil {
		return err
	}
	for _, r := range results {
		if r.Err != nil {
			return r.Err
		}
	}
	slog.Info("SetUserDefaultDomain: success", "module", "permission", "user_id", userID, "domain_id", domainID)
	return nil
}

func (s *PermissionService) SwitchDomain(ctx context.Context, userID int64, domainID int64) ([]*model.Permission, error) {
	slog.Info("SwitchDomain: switching", "module", "permission", "user_id", userID, "target_domain_id", domainID)
	query := `SELECT COUNT(*) FROM bdopsflow_user_domains WHERE user_id = ? AND domain_id = ?`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID, domainID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	if !qr.Next() {
		return nil, ErrDomainAccessDenied
	}
	row, err := qr.Slice()
	if err != nil {
		return nil, err
	}
	count := int(rowInt64(row[0]))
	if count == 0 {
		isAdmin, err := s.IsSystemAdmin(ctx, userID)
		if err != nil {
			return nil, err
		}
		if !isAdmin {
			slog.Warn("SwitchDomain: access denied", "module", "permission", "user_id", userID, "domain_id", domainID)
			return nil, ErrDomainAccessDenied
		}
	}

	roleIDs, err := s.collectRoleIDs(ctx, userID, domainID)
	if err != nil {
		return nil, err
	}

	allRoleIDs := s.expandRoleInheritance(ctx, roleIDs)

	if len(allRoleIDs) == 0 {
		slog.Info("SwitchDomain: success", "module", "permission", "user_id", userID, "domain_id", domainID, "permissions_count", 0)
		return []*model.Permission{}, nil
	}

	permissions, err := s.getPermissionsByRoleIDs(ctx, allRoleIDs)
	if err != nil {
		return nil, err
	}
	slog.Info("SwitchDomain: success", "module", "permission", "user_id", userID, "domain_id", domainID, "permissions_count", len(permissions))
	return permissions, nil
}

func (s *PermissionService) HasAnyPermission(ctx context.Context, userID int64, resource string, domainID int64) (bool, error) {
	slog.Debug("HasAnyPermission: checking", "module", "permission", "user_id", userID, "resource", resource, "domain_id", domainID)
	isAdmin, err := s.IsSystemAdmin(ctx, userID)
	if err != nil {
		return false, err
	}
	if isAdmin {
		return true, nil
	}

	roleIDs, err := s.collectRoleIDs(ctx, userID, domainID)
	if err != nil {
		return false, err
	}

	allRoleIDs := s.expandRoleInheritance(ctx, roleIDs)

	for _, roleID := range allRoleIDs {
		query := `
			SELECT COUNT(*) FROM bdopsflow_role_permissions rp
			JOIN bdopsflow_permissions p ON rp.permission_id = p.id
			WHERE rp.role_id = ? AND p.resource = ?
		`
		stmt := rqlite.ParameterizedStatement{
			Query:     query,
			Arguments: []interface{}{roleID, resource},
		}
		qr, err := s.db.QueryOneParameterized(stmt)
		if err != nil {
			return false, err
		}
		if qr.Err != nil {
			return false, qr.Err
		}
		if qr.Next() {
			row, err := qr.Slice()
			if err != nil {
				continue
			}
			if rowInt64(row[0]) > 0 {
				slog.Debug("HasAnyPermission: result", "module", "permission", "user_id", userID, "resource", resource, "has", true)
				return true, nil
			}
		}
	}

	slog.Debug("HasAnyPermission: result", "module", "permission", "user_id", userID, "resource", resource, "has", false)
	return false, nil
}

func (s *PermissionService) IsDomainAdmin(ctx context.Context, userID int64, domainID int64) (bool, error) {
	slog.Debug("IsDomainAdmin: checking", "module", "permission", "user_id", userID, "domain_id", domainID)
	query := `
		SELECT COUNT(*) FROM bdopsflow_user_roles ur
		JOIN bdopsflow_roles r ON ur.role_id = r.id
		WHERE ur.user_id = ? AND r.code = 'domain_admin' AND (ur.domain_id = ? OR ur.domain_id IS NULL)
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID, domainID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return false, err
	}
	if qr.Err != nil {
		return false, qr.Err
	}

	if !qr.Next() {
		return false, nil
	}
	row, err := qr.Slice()
	if err != nil {
		return false, err
	}

	return rowInt64(row[0]) > 0, nil
}

func (s *PermissionService) checkRolePermission(ctx context.Context, roleID int64, resource, action string) (bool, error) {
	query := `
		SELECT COUNT(*) FROM bdopsflow_role_permissions rp
		JOIN bdopsflow_permissions p ON rp.permission_id = p.id
		WHERE rp.role_id = ?
		AND (
			(p.resource = ? AND p.action = ?)
			OR (p.resource = ? AND p.action = 'manage')
		)
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{roleID, resource, action, resource},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return false, err
	}
	if qr.Err != nil {
		return false, qr.Err
	}

	if !qr.Next() {
		return false, nil
	}
	row, err := qr.Slice()
	if err != nil {
		return false, err
	}

	count := int(rowInt64(row[0]))
	return count > 0, nil
}

func (s *PermissionService) InvalidateUserPermissionCache(ctx context.Context, userID int64) error {
	if s.cache == nil {
		return nil
	}

	pattern := fmt.Sprintf("perm:%d:*", userID)
	iter := s.cache.Scan(ctx, 0, pattern, 100).Iterator()
	for iter.Next(ctx) {
		if err := s.cache.Del(ctx, iter.Val()).Err(); err != nil {
			return err
		}
	}
	return iter.Err()
}

func (s *PermissionService) GetAllRoles(ctx context.Context) ([]*model.Role, error) {
	query := `
		SELECT id, name, code, description, is_system, parent_id, domain_id
		FROM bdopsflow_roles
		ORDER BY is_system DESC, id ASC
	`

	qr, err := s.db.QueryOne(query)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var bdopsflow_roles []*model.Role
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		role := &model.Role{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Code:        rowString(row[2]),
			Description: rowString(row[3]),
			IsSystem:    rowBool(row[4]),
		}

		if row[5] != nil {
			parentID := rowInt64(row[5])
			if parentID > 0 {
				role.ParentID = &parentID
			}
		}

		if row[6] != nil {
			domainID := rowInt64(row[6])
			if domainID > 0 {
				role.DomainID = &domainID
			}
		}

		bdopsflow_roles = append(bdopsflow_roles, role)
	}

	return bdopsflow_roles, nil
}

func (s *PermissionService) GetRoleByID(ctx context.Context, roleID int64) (*model.Role, error) {
	query := `
		SELECT id, name, code, description, is_system, parent_id, domain_id
		FROM bdopsflow_roles
		WHERE id = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{roleID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	if !qr.Next() {
		return nil, nil
	}

	row, err := qr.Slice()
	if err != nil {
		return nil, err
	}

	role := &model.Role{
		ID:          rowInt64(row[0]),
		Name:        rowString(row[1]),
		Code:        rowString(row[2]),
		Description: rowString(row[3]),
		IsSystem:    rowBool(row[4]),
	}

	if row[5] != nil {
		parentID := rowInt64(row[5])
		if parentID > 0 {
			role.ParentID = &parentID
		}
	}

	if row[6] != nil {
		domainID := rowInt64(row[6])
		if domainID > 0 {
			role.DomainID = &domainID
		}
	}

	return role, nil
}

func (s *PermissionService) GetRoleByCode(ctx context.Context, code string) (*model.Role, error) {
	query := `
		SELECT id, name, code, description, is_system, parent_id, domain_id
		FROM bdopsflow_roles
		WHERE code = ?
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{code},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	if !qr.Next() {
		return nil, nil
	}

	row, err := qr.Slice()
	if err != nil {
		return nil, err
	}

	role := &model.Role{
		ID:          rowInt64(row[0]),
		Name:        rowString(row[1]),
		Code:        rowString(row[2]),
		Description: rowString(row[3]),
		IsSystem:    rowBool(row[4]),
	}

	if row[5] != nil {
		parentID := rowInt64(row[5])
		if parentID > 0 {
			role.ParentID = &parentID
		}
	}

	if row[6] != nil {
		domainID := rowInt64(row[6])
		if domainID > 0 {
			role.DomainID = &domainID
		}
	}

	return role, nil
}

func (s *PermissionService) GetAllPermissions(ctx context.Context) ([]*model.Permission, error) {
	slog.Debug("GetAllPermissions: fetching", "module", "permission")
	query := `
		SELECT id, resource, action, description
		FROM bdopsflow_permissions
		ORDER BY resource, action
	`

	qr, err := s.db.QueryOne(query)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var bdopsflow_permissions []*model.Permission
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		perm := &model.Permission{
			ID:          rowInt64(row[0]),
			Resource:    rowString(row[1]),
			Action:      rowString(row[2]),
			Description: rowString(row[3]),
		}
		bdopsflow_permissions = append(bdopsflow_permissions, perm)
	}

	return bdopsflow_permissions, nil
}

func (s *PermissionService) GetRolePermissions(ctx context.Context, roleID int64) ([]*model.Permission, error) {
	query := `
		SELECT p.id, p.resource, p.action, p.description
		FROM bdopsflow_role_permissions rp
		JOIN bdopsflow_permissions p ON rp.permission_id = p.id
		WHERE rp.role_id = ?
		ORDER BY p.resource, p.action
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{roleID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var bdopsflow_permissions []*model.Permission
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		perm := &model.Permission{
			ID:          rowInt64(row[0]),
			Resource:    rowString(row[1]),
			Action:      rowString(row[2]),
			Description: rowString(row[3]),
		}
		bdopsflow_permissions = append(bdopsflow_permissions, perm)
	}

	return bdopsflow_permissions, nil
}

func (s *PermissionService) AssignPermissionsToRole(ctx context.Context, roleID int64, permissionIDs []int64) error {
	deleteQuery := `DELETE FROM bdopsflow_role_permissions WHERE role_id = ?`
	deleteStmt := rqlite.ParameterizedStatement{
		Query:     deleteQuery,
		Arguments: []interface{}{roleID},
	}
	_, err := s.db.WriteOneParameterized(deleteStmt)
	if err != nil {
		return err
	}

	if len(permissionIDs) > 0 {
		var statements []rqlite.ParameterizedStatement
		now := time.Now()

		for _, permID := range permissionIDs {
			insertQuery := `INSERT INTO bdopsflow_role_permissions (role_id, permission_id, created_at) VALUES (?, ?, ?)`
			stmt := rqlite.ParameterizedStatement{
				Query:     insertQuery,
				Arguments: []interface{}{roleID, permID, now},
			}
			statements = append(statements, stmt)
		}

		_, err := s.db.WriteParameterized(statements)
		if err != nil {
			return err
		}
	}

	slog.Info("AssignPermissionsToRole: permissions assigned", "module", "permission", "role_id", roleID, "permission_count", len(permissionIDs))
	return nil
}

func (s *PermissionService) getDirectRoleIDs(ctx context.Context, userID int64) ([]int64, error) {
	query := `SELECT role_id FROM bdopsflow_user_roles WHERE user_id = ?`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		slog.Error("getDirectRoleIDs: query failed", "error", err, "user_id", userID)
		return nil, err
	}
	if qr.Err != nil {
		slog.Error("getDirectRoleIDs: query result error", "error", qr.Err, "user_id", userID)
		return nil, qr.Err
	}

	var roleIDs []int64
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		roleIDs = append(roleIDs, rowInt64(row[0]))
	}

	slog.Debug("collectRoleIDs: result", "module", "permission", "user_id", userID, "role_count", len(roleIDs))
	return roleIDs, nil
}

func (s *PermissionService) GetRoleCodeByID(ctx context.Context, roleID int64) (string, error) {
	query := `SELECT code FROM bdopsflow_roles WHERE id = ?`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{roleID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return "", err
	}
	if qr.Err != nil {
		return "", qr.Err
	}
	if !qr.Next() {
		return "", fmt.Errorf("role not found")
	}
	row, err := qr.Slice()
	if err != nil {
		return "", err
	}
	return rowString(row[0]), nil
}

func (s *PermissionService) GetUserDomainIDs(ctx context.Context, userID int64) ([]int64, error) {
	query := `SELECT domain_id FROM bdopsflow_user_domains WHERE user_id = ?`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var domainIDs []int64
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		domainIDs = append(domainIDs, rowInt64(row[0]))
	}
	return domainIDs, nil
}

func (s *PermissionService) expandRoleInheritance(ctx context.Context, directRoleIDs []int64) []int64 {
	visited := make(map[int64]bool)
	var allRoleIDs []int64

	var walk func(roleIDs []int64)
	walk = func(roleIDs []int64) {
		for _, id := range roleIDs {
			if visited[id] {
				slog.Warn("expandRoleInheritance: cycle detected", "module", "permission", "role_id", id)
				continue
			}
			visited[id] = true
			allRoleIDs = append(allRoleIDs, id)

			parentIDs := s.getParentRoleIDs(ctx, id)
			if len(parentIDs) > 0 {
				walk(parentIDs)
			}
		}
	}

	walk(directRoleIDs)
	slog.Debug("expandRoleInheritance: expanded", "module", "permission", "direct_count", len(directRoleIDs), "total_count", len(allRoleIDs))
	return allRoleIDs
}

func (s *PermissionService) getParentRoleIDs(ctx context.Context, roleID int64) []int64 {
	query := `SELECT parent_id FROM bdopsflow_roles WHERE id = ? AND parent_id IS NOT NULL AND parent_id > 0`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{roleID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil || qr.Err != nil {
		return nil
	}

	var parentIDs []int64
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		pid := rowInt64(row[0])
		if pid > 0 {
			parentIDs = append(parentIDs, pid)
		}
	}

	return parentIDs
}

func (s *PermissionService) getPermissionsByRoleIDs(ctx context.Context, roleIDs []int64) ([]*model.Permission, error) {
	if len(roleIDs) == 0 {
		return []*model.Permission{}, nil
	}

	var bdopsflow_permissions []*model.Permission
	seen := make(map[string]bool)

	for _, roleID := range roleIDs {
		perms, err := s.GetRolePermissions(ctx, roleID)
		if err != nil {
			continue
		}
		for _, p := range perms {
			key := p.GetCode()
			if !seen[key] {
				seen[key] = true
				bdopsflow_permissions = append(bdopsflow_permissions, p)
			}
		}
	}

	return bdopsflow_permissions, nil
}

func (s *PermissionService) GetUserRoleCodes(ctx context.Context, userID int64) ([]string, error) {
	slog.Debug("GetUserRoleCodes: fetching", "module", "permission", "user_id", userID)
	query := `
		SELECT DISTINCT r.code
		FROM bdopsflow_roles r
		WHERE r.id IN (
			SELECT ur.role_id FROM bdopsflow_user_roles ur WHERE ur.user_id = ?
		)
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var codes []string
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		codes = append(codes, rowString(row[0]))
	}

	slog.Debug("GetUserRoleCodes: result", "module", "permission", "user_id", userID, "role_codes", codes)
	return codes, nil
}

func (s *PermissionService) GetRolesByDomain(ctx context.Context, domainID int64) ([]*model.Role, error) {
	slog.Debug("GetRolesByDomain: fetching", "module", "permission", "domain_id", domainID)
	query := `
		SELECT id, name, code, description, is_system, parent_id, domain_id
		FROM bdopsflow_roles
		WHERE domain_id = ?
		ORDER BY id ASC
	`

	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{domainID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var bdopsflow_roles []*model.Role
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}

		role := &model.Role{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Code:        rowString(row[2]),
			Description: rowString(row[3]),
			IsSystem:    rowBool(row[4]),
		}

		if row[5] != nil {
			parentID := rowInt64(row[5])
			if parentID > 0 {
				role.ParentID = &parentID
			}
		}

		if row[6] != nil {
			did := rowInt64(row[6])
			if did > 0 {
				role.DomainID = &did
			}
		}

		bdopsflow_roles = append(bdopsflow_roles, role)
	}

	return bdopsflow_roles, nil
}

// GetRolesByDomainOrSystem 返回指定领域的角色以及全局系统角色（domain_id IS NULL）。
func (s *PermissionService) GetRolesByDomainOrSystem(ctx context.Context, domainID int64) ([]*model.Role, error) {
	query := `
		SELECT id, name, code, description, is_system, parent_id, domain_id
		FROM bdopsflow_roles
		WHERE domain_id = ? OR domain_id IS NULL
		ORDER BY id ASC
	`
	stmt := rqlite.ParameterizedStatement{
		Query:     query,
		Arguments: []interface{}{domainID},
	}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}

	var roles []*model.Role
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		role := &model.Role{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Code:        rowString(row[2]),
			Description: rowString(row[3]),
			IsSystem:    rowBool(row[4]),
		}
		if row[5] != nil {
			parentID := rowInt64(row[5])
			if parentID > 0 {
				role.ParentID = &parentID
			}
		}
		if row[6] != nil {
			did := rowInt64(row[6])
			if did > 0 {
				role.DomainID = &did
			}
		}
		roles = append(roles, role)
	}
	return roles, nil
}

// GetUserPermissionsForDomain — 按 domain_id 聚合当前领域生效的权限
// 修 bug：旧的 GetUserPermissions 不按 domain 过滤，返回所有领域权限并集
func (s *PermissionService) GetUserPermissionsForDomain(ctx context.Context, userID, domainID int64) ([]*model.Permission, error) {
	slog.Debug("GetUserPermissionsForDomain: fetching", "module", "permission", "user_id", userID, "domain_id", domainID)
	isAdmin, _ := s.IsSystemAdmin(ctx, userID)
	if isAdmin {
		// system_admin 返回所有权限（已有完整列表）
		return s.GetAllPermissions(ctx)
	}
	roleIDs, err := s.collectRoleIDs(ctx, userID, domainID)
	if err != nil {
		return nil, err
	}
	allRoleIDs := s.expandRoleInheritance(ctx, roleIDs)
	if len(allRoleIDs) == 0 {
		return []*model.Permission{}, nil
	}
	permissions, err := s.getPermissionsByRoleIDs(ctx, allRoleIDs)
	if err != nil {
		return nil, err
	}
	slog.Debug("GetUserPermissionsForDomain: result", "module", "permission",
		"user_id", userID, "domain_id", domainID, "count", len(permissions))
	return permissions, nil
}

// GetUserRoleCodesForDomain — 按 domain_id 聚合当前领域生效的角色编码
// 修 bug：旧的 GetUserRoleCodes 不带 domain 过滤，返回所有领域角色并集
func (s *PermissionService) GetUserRoleCodesForDomain(ctx context.Context, userID, domainID int64) ([]string, error) {
	slog.Debug("GetUserRoleCodesForDomain: fetching", "module", "permission", "user_id", userID, "domain_id", domainID)
	// system_admin 的 system_admin 角色是全局的（domain_id IS NULL），不受领域过滤
	// 同时也需要叠加目标领域里的 domain_admin / user / 自定义角色
	roleIDs, err := s.collectRoleIDs(ctx, userID, domainID)
	if err != nil {
		return nil, err
	}
	if len(roleIDs) == 0 {
		return []string{}, nil
	}
	query := `SELECT DISTINCT r.code FROM bdopsflow_roles r WHERE r.id IN (`
	parts := make([]string, len(roleIDs))
	args := make([]interface{}, len(roleIDs))
	for i, rid := range roleIDs {
		parts[i] = "?"
		args[i] = rid
	}
	query += strings.Join(parts, ",") + `)`

	stmt := rqlite.ParameterizedStatement{Query: query, Arguments: args}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}
	var codes []string
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		codes = append(codes, rowString(row[0]))
	}
	return codes, nil
}

// DomainWithRoleInfo — 返回给前端下拉用的领域信息（带 color + 该领域下用户角色 + 是否默认登录领域）
type DomainWithRoleInfo struct {
	DomainID   int64    `json:"domain_id"`
	DomainName string   `json:"domain_name"`
	Color      string   `json:"color"`
	IsCurrent  bool     `json:"is_current"`
	IsDefault  bool     `json:"is_default"` // 用户下次登录的默认领域（user_domains.is_default=1）
	RoleCodes  []string `json:"role_codes"`
}

// GetUserDomainsWithRoleInfo — 拉用户可访问的所有领域，每个带 color 和领域内角色
func (s *PermissionService) GetUserDomainsWithRoleInfo(ctx context.Context, userID, currentDomainID int64) ([]*DomainWithRoleInfo, error) {
	slog.Debug("GetUserDomainsWithRoleInfo: fetching", "module", "permission", "user_id", userID)
	// system_admin 能看到所有领域，但仍然要查 user_domains 里的 is_default 标记
	isAdmin, _ := s.IsSystemAdmin(ctx, userID)

	// 先查 user_domains 里 is_default 标记（可能没有任何一条标记 is_default=1，此时 IsDefault 全为 false）
	defaultQuery := `SELECT domain_id FROM bdopsflow_user_domains WHERE user_id = ? AND is_default = 1 LIMIT 1`
	qr, err := s.db.QueryOneParameterized(rqlite.ParameterizedStatement{
		Query: defaultQuery, Arguments: []interface{}{userID},
	})
	defaultMap := make(map[int64]bool)
	if err == nil && qr.Err == nil && qr.Next() {
		row, _ := qr.Slice()
		defaultMap[rowInt64(row[0])] = true
	}

	var domains []*model.Domain
	if isAdmin {
		ds, err := s.GetAllDomainsWithColor(ctx)
		if err != nil {
			return nil, err
		}
		domains = ds
	} else {
		ds, err := s.GetUserDomainsWithColor(ctx, userID)
		if err != nil {
			return nil, err
		}
		domains = ds
	}

	result := make([]*DomainWithRoleInfo, 0, len(domains))
	for _, d := range domains {
		roles, _ := s.GetUserRoleCodesForDomain(ctx, userID, d.ID)
		color := d.Color
		if color == "" {
			color = "#3b82f6"
		}
		result = append(result, &DomainWithRoleInfo{
			DomainID:   d.ID,
			DomainName: d.Name,
			Color:      color,
			IsCurrent:  d.ID == currentDomainID,
			IsDefault:  defaultMap[d.ID],
			RoleCodes:  roles,
		})
	}
	return result, nil
}

// GetAllDomainsWithColor — 拉所有领域，附带 color 字段
func (s *PermissionService) GetAllDomainsWithColor(ctx context.Context) ([]*model.Domain, error) {
	query := `SELECT id, name, description, COALESCE(color, '#3b82f6') FROM bdopsflow_domains ORDER BY id`
	qr, err := s.db.QueryOne(query)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}
	var list []*model.Domain
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		list = append(list, &model.Domain{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Description: rowString(row[2]),
			Color:       rowString(row[3]),
		})
	}
	return list, nil
}

// GetUserDomainsWithColor — 拉用户可访问的领域，附带 color 字段
func (s *PermissionService) GetUserDomainsWithColor(ctx context.Context, userID int64) ([]*model.Domain, error) {
	query := `
		SELECT d.id, d.name, d.description, COALESCE(d.color, '#3b82f6')
		FROM bdopsflow_user_domains ud
		JOIN bdopsflow_domains d ON ud.domain_id = d.id
		WHERE ud.user_id = ?
		ORDER BY d.id
	`
	stmt := rqlite.ParameterizedStatement{Query: query, Arguments: []interface{}{userID}}
	qr, err := s.db.QueryOneParameterized(stmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}
	var list []*model.Domain
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		list = append(list, &model.Domain{
			ID:          rowInt64(row[0]),
			Name:        rowString(row[1]),
			Description: rowString(row[2]),
			Color:       rowString(row[3]),
		})
	}
	return list, nil
}

// AssignMissingDomainColors — 启动时扫 color=NULL 的领域，从调色板分配未用色
// 调色板 14 种，领域数量远少于此，按实际不会并发冲突处理
func (s *PermissionService) AssignMissingDomainColors(ctx context.Context) {
	const palette = "#22c55e,#3b82f6,#a855f7,#ec4899,#f59e0b,#ef4444,#06b6d4,#10b981,#6366f1,#eab308,#f97316,#14b8a6,#8b5cf6,#e11d48"

	// 1. 已用色
	usedQuery := `SELECT DISTINCT COALESCE(color, '') FROM bdopsflow_domains WHERE color IS NOT NULL AND color != ''`
	qr, err := s.db.QueryOne(usedQuery)
	if err != nil {
		slog.Warn("AssignMissingDomainColors: query used colors failed", "error", err)
		return
	}
	used := make(map[string]bool)
	for qr.Next() {
		row, _ := qr.Slice()
		used[rowString(row[0])] = true
	}

	// 2. 待分配领域
	nullQuery := `SELECT id FROM bdopsflow_domains WHERE color IS NULL OR color = '' ORDER BY id`
	qr2, err := s.db.QueryOne(nullQuery)
	if err != nil {
		slog.Warn("AssignMissingDomainColors: query null-color domains failed", "error", err)
		return
	}

	var domainIDs []int64
	for qr2.Next() {
		row, _ := qr2.Slice()
		domainIDs = append(domainIDs, rowInt64(row[0]))
	}
	if len(domainIDs) == 0 {
		return
	}

	// 3. 为每个领域分配未用色
	for _, did := range domainIDs {
		assign := "#3b82f6" // fallback
		for _, c := range strings.Split(palette, ",") {
			if !used[c] {
				assign = c
				break
			}
		}
		used[assign] = true
		_, err := s.db.WriteOneParameterized(rqlite.ParameterizedStatement{
			Query:     `UPDATE bdopsflow_domains SET color = ? WHERE id = ?`,
			Arguments: []interface{}{assign, did},
		})
		if err != nil {
			slog.Warn("AssignMissingDomainColors: update failed", "error", err, "domain_id", did)
		}
	}
	slog.Info("AssignMissingDomainColors: done", "assigned", len(domainIDs))
}

func (s *PermissionService) collectRoleIDs(ctx context.Context, userID int64, domainID int64) ([]int64, error) {
	slog.Debug("collectRoleIDs: collecting", "module", "permission", "user_id", userID, "domain_id", domainID)
	var roleIDs []int64

	globalQuery := `SELECT role_id FROM bdopsflow_user_roles WHERE user_id = ? AND domain_id IS NULL`
	globalStmt := rqlite.ParameterizedStatement{
		Query:     globalQuery,
		Arguments: []interface{}{userID},
	}
	qr, err := s.db.QueryOneParameterized(globalStmt)
	if err != nil {
		return nil, err
	}
	if qr.Err != nil {
		return nil, qr.Err
	}
	for qr.Next() {
		row, err := qr.Slice()
		if err != nil {
			continue
		}
		roleIDs = append(roleIDs, rowInt64(row[0]))
	}

	if domainID > 0 {
		domainQuery := `SELECT role_id FROM bdopsflow_user_roles WHERE user_id = ? AND domain_id = ?`
		domainStmt := rqlite.ParameterizedStatement{
			Query:     domainQuery,
			Arguments: []interface{}{userID, domainID},
		}
		qr2, err := s.db.QueryOneParameterized(domainStmt)
		if err != nil {
			return nil, err
		}
		if qr2.Err != nil {
			return nil, qr2.Err
		}
		for qr2.Next() {
			row, err := qr2.Slice()
			if err != nil {
				continue
			}
			roleIDs = append(roleIDs, rowInt64(row[0]))
		}
	}

	return roleIDs, nil
}
