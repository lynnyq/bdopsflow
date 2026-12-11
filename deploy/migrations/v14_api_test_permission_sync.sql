-- 接口测试权限对齐任务管理（领域级权限）
-- 1. 确保 api_test 权限定义存在
-- 2. 确保领域管理员拥有当前领域的接口测试权限
-- 3. 权限本身按 bdopsflow_role_permissions 的 domain_id 生效，
--    接口测试资源查询/操作统一以 JWT 当前领域为准

INSERT OR IGNORE INTO bdopsflow_permissions (resource, action, description) VALUES
('api_test', 'create', '创建接口测试'),
('api_test', 'read', '查看接口测试'),
('api_test', 'update', '更新接口测试'),
('api_test', 'delete', '删除接口测试'),
('api_test', 'execute', '执行接口测试'),
('api_test', 'manage', '完整管理接口测试');

INSERT OR IGNORE INTO bdopsflow_role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM bdopsflow_roles r, bdopsflow_permissions p
WHERE r.code = 'domain_admin'
AND p.resource = 'api_test';
