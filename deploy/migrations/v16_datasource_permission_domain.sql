-- 数据源权限支持按领域授权：系统管理员可将数据源授权给其他领域
-- SQLite 无法直接修改 CHECK 约束，需要重建表
-- 注意：本脚本仅执行一次，重复执行会丢失已产生的领域授权数据
-- 回滚：执行 v15 时代的表结构重建脚本即可移除 domain_id（需先删除 domain_id 非空的授权记录）

CREATE TABLE bdopsflow_datasource_permissions_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    datasource_id INTEGER NOT NULL,
    role_id INTEGER,
    user_id INTEGER,
    domain_id INTEGER,
    permission_type TEXT NOT NULL CHECK(permission_type IN ('query', 'read', 'update', 'delete', 'download', 'manage')),
    granted_by INTEGER,
    granted_at TEXT NOT NULL,
    FOREIGN KEY (datasource_id) REFERENCES bdopsflow_datasources(id) ON DELETE CASCADE,
    FOREIGN KEY (role_id) REFERENCES bdopsflow_roles(id) ON DELETE CASCADE,
    FOREIGN KEY (user_id) REFERENCES bdopsflow_users(id) ON DELETE CASCADE,
    FOREIGN KEY (domain_id) REFERENCES bdopsflow_domains(id) ON DELETE CASCADE,
    CHECK(role_id IS NOT NULL OR user_id IS NOT NULL OR domain_id IS NOT NULL),
    UNIQUE(datasource_id, role_id, permission_type),
    UNIQUE(datasource_id, user_id, permission_type),
    UNIQUE(datasource_id, domain_id, permission_type)
);

INSERT INTO bdopsflow_datasource_permissions_new
    (id, datasource_id, role_id, user_id, permission_type, granted_by, granted_at)
SELECT id, datasource_id, role_id, user_id, permission_type, granted_by, granted_at
FROM bdopsflow_datasource_permissions;

DROP TABLE bdopsflow_datasource_permissions;

ALTER TABLE bdopsflow_datasource_permissions_new RENAME TO bdopsflow_datasource_permissions;

CREATE INDEX IF NOT EXISTS idx_bdopsflow_ds_perms_datasource_id ON bdopsflow_datasource_permissions(datasource_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_ds_perms_role_id ON bdopsflow_datasource_permissions(role_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_ds_perms_user_id ON bdopsflow_datasource_permissions(user_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_ds_perms_domain_id ON bdopsflow_datasource_permissions(domain_id);
