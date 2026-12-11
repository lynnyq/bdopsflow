-- v11 · 领域表新增 color 字段
-- 日期：2026-12-02
-- 用途：每个领域分配一个稳定的彩色圆点用于前端领域切换器显示

PRAGMA foreign_keys = ON;

ALTER TABLE bdopsflow_domains ADD COLUMN color TEXT DEFAULT '#3b82f6';

-- 颜色分配由后端服务启动时在 domain_admin service 里扫 NULL 行写入，
-- 避免 migration 里硬编码调色板并处理并发/边界情况。
