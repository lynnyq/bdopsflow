-- Grafana 图表与导航快捷链接领域隔离
-- 为两张配置表增加 domain_id 字段，存量数据默认归属领域 1

ALTER TABLE bdopsflow_grafana_dashboards ADD COLUMN domain_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE bdopsflow_navigation_links ADD COLUMN domain_id INTEGER NOT NULL DEFAULT 1;

CREATE INDEX IF NOT EXISTS idx_grafana_dashboards_domain_sort
    ON bdopsflow_grafana_dashboards(domain_id, enabled, sort_order);
CREATE INDEX IF NOT EXISTS idx_nav_links_domain_sort
    ON bdopsflow_navigation_links(domain_id, enabled, sort_order);
