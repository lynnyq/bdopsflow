-- 角色管理领域隔离：角色代码在领域内唯一，系统角色代码全局唯一
-- 原表 code 列为全局 UNIQUE，导致不同领域无法创建相同角色代码
-- SQLite 无法直接删除列级 UNIQUE 约束，需重建角色表并恢复关联数据

-- 1. 备份角色关联数据（重建角色表时外键级联可能清理子表）
CREATE TABLE bdopsflow_role_permissions_bak AS SELECT * FROM bdopsflow_role_permissions;
CREATE TABLE bdopsflow_user_roles_bak AS SELECT * FROM bdopsflow_user_roles;

-- 2. 重建角色表：移除 code 全局 UNIQUE
CREATE TABLE bdopsflow_roles_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    code TEXT NOT NULL,
    description TEXT,
    is_system BOOLEAN DEFAULT 0,
    parent_id INTEGER,
    domain_id INTEGER,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (parent_id) REFERENCES bdopsflow_roles_new(id) ON DELETE SET NULL,
    FOREIGN KEY (domain_id) REFERENCES bdopsflow_domains(id) ON DELETE SET NULL
);

INSERT INTO bdopsflow_roles_new (id, name, code, description, is_system, parent_id, domain_id, created_at, updated_at)
SELECT id, name, code, description, is_system, parent_id, domain_id, created_at, updated_at
FROM bdopsflow_roles;

DROP TABLE bdopsflow_roles;
ALTER TABLE bdopsflow_roles_new RENAME TO bdopsflow_roles;

-- 3. 恢复角色关联数据
DELETE FROM bdopsflow_role_permissions;
INSERT INTO bdopsflow_role_permissions SELECT * FROM bdopsflow_role_permissions_bak;
DELETE FROM bdopsflow_user_roles;
INSERT INTO bdopsflow_user_roles SELECT * FROM bdopsflow_user_roles_bak;
DROP TABLE bdopsflow_role_permissions_bak;
DROP TABLE bdopsflow_user_roles_bak;

-- 4. 领域角色：同领域内 code 唯一；系统角色（domain_id IS NULL）：code 全局唯一
CREATE UNIQUE INDEX IF NOT EXISTS idx_bdopsflow_roles_domain_code
    ON bdopsflow_roles(domain_id, code) WHERE domain_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_bdopsflow_roles_system_code
    ON bdopsflow_roles(code) WHERE domain_id IS NULL;
CREATE INDEX IF NOT EXISTS idx_bdopsflow_roles_domain_id ON bdopsflow_roles(domain_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_roles_is_system ON bdopsflow_roles(is_system);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_roles_parent_id ON bdopsflow_roles(parent_id);
